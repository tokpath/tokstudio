package portal

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

func TestPostgresSupplierModelBatchUsesRowProtocolsAndReusesConnection(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	ctx, cat, operator := t.Context(), f.a.Catalog, f.a.Installation.OperatorID
	path := "/v1/operators/" + operator
	const key = "synthetic-batch-key"
	var supplierCalls atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		supplierCalls.Add(1)
		if req.URL.Path != "/gateway/v1/messages" || req.Header.Get("X-Api-Key") != key || req.Header.Get("Authorization") != "" {
			t.Error("line verification did not use the chosen Anthropic protocol and gateway path")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"content":[{"type":"text","text":"OK"}]}`)
	}))
	t.Cleanup(gateway.Close)
	for _, sql := range []string{
		`INSERT INTO model_directory_rows(provider,model_id,definition,search_text) VALUES('google','gemini-synthetic','{"provider":"google","id":"gemini-synthetic","name":"Fixture"}'::jsonb,'gemini-synthetic')`,
		`INSERT INTO model_pricing_rows(id,provider,model,mode,definition) VALUES('fixture-cost','gemini','gemini-synthetic','embedding','{}'::jsonb)`,
	} {
		if err := f.a.DB.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	command := func(in supplierModelBatchInput) (int, map[string]any) {
		t.Helper()
		status, out, _ := f.call(t, http.MethodPost, path+"/supplier-model-batches", in, "")
		return status, out
	}
	in := supplierModelBatchInput{Name: "Synthetic gateway", BaseURL: gateway.URL + "/gateway", APIKey: key,
		Models: []supplierModelBatchRow{
			{Model: "same-id", Adapter: "openai", Operations: []string{"chat"}, Streaming: []string{"chat"}},
			{Model: "same-id", Adapter: "anthropic", Operations: []string{"chat"}},
			{Model: "models/proxy-embedding", Adapter: "gemini", Operations: []string{"embedding"}, ReferenceProvider: "google", ReferenceModel: "gemini-synthetic"},
			{Model: "unlisted-voice", Adapter: "elevenlabs", Operations: []string{"speech"}},
			{Model: "openrouter-text", Adapter: "openrouter", Operations: []string{"chat"}},
		}}
	status, out := command(in)
	mustOK(t, status, out)
	result := decodeOnboardingResult[catalog.SupplierModelBatchResult](t, out)
	if len(result.Items) != len(in.Models) || result.Items[0].ID == result.Items[1].ID || supplierCalls.Load() != 0 {
		t.Fatalf("batch reused the wrong identity or called the supplier: %+v", result)
	}
	for i, expected := range []string{"/v1", "/v1", "/v1beta", "/v1", "/api/v1"} {
		model, err := cat.SupplierModel(ctx, result.Items[i].ID)
		if err != nil || model.BaseURL != gateway.URL+"/gateway"+expected || model.Provider != in.Models[i].Adapter || result.Items[i].Status != "created" {
			t.Fatal("supplier model saved with the wrong effective configuration", model, err)
		}
		if i == 0 && (len(model.Capabilities) != 2 || model.Capabilities[0].Streaming || !model.Capabilities[1].Streaming) {
			t.Fatal("streaming selection did not keep both ordinary and streaming modes", model.Capabilities)
		}
		if i == 2 && (model.Model != "proxy-embedding" || model.SourceModel != "models/proxy-embedding" ||
			model.ReferenceProvider != "google" || model.ReferenceModel != "gemini-synthetic" ||
			model.CostProvider != "gemini" || model.CostModel != "gemini-synthetic" || model.PricingReference != "fixture-cost") {
			t.Fatal("official alias changed the upstream name or missed its Bifrost reference", model)
		}
	}
	conn, err := cat.SupplierConnection(ctx, operator, result.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	in.ConnectionID, in.APIKey, in.BaseURL, in.ExpectedVersion = conn.ID, "", conn.BaseURL, &conn.Version
	status, out = command(in)
	mustOK(t, status, out)
	repeat := decodeOnboardingResult[catalog.SupplierModelBatchResult](t, out)
	after, err := cat.SupplierConnection(ctx, operator, conn.ID)
	if err != nil || after.Version != conn.Version || after.Revision != conn.Revision ||
		len(repeat.Items) != len(result.Items) || !slices.EqualFunc(repeat.Items, result.Items, func(a, b catalog.SupplierModelBatchItem) bool {
		return a.ID == b.ID && a.Status == "existing"
	}) {
		t.Fatal("saving configured duplicates changed the connection", after, repeat, err)
	}
	if _, err := cat.PublicModel(ctx, "same-id"); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("supplier batch modified public models", err)
	}
	status, out, _ = f.call(t, http.MethodPost, path+"/supplier-connections/"+conn.ID+"/verify",
		map[string]any{"model_id": result.Items[1].ID, "operation": "chat"}, "")
	mustOK(t, status, out)
	if out["verification_status"] != "verified" || supplierCalls.Load() != 1 {
		t.Fatal("the chosen row protocol did not verify on its own endpoint", out)
	}
	if err := cat.SavePublicModel(ctx, operator, catalog.PublicModel{
		ID: "batch-route-test", Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}},
	}, 0); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveRouteConfiguration(ctx, operator, catalog.RouteConfiguration{PublicModelID: "batch-route-test", Bindings: []catalog.RouteBinding{
		{SupplierModelID: result.Items[0].ID, Enabled: true},
		{SupplierModelID: result.Items[1].ID, Enabled: true},
	}}, 0); err != nil {
		t.Fatal(err)
	}
	upstreams, err := cat.AdminUpstreams(ctx, operator, "batch-route-test")
	if err != nil || len(upstreams) != 2 {
		t.Fatal(upstreams, err)
	}
	for _, upstream := range upstreams {
		want := gateway.URL + "/gateway/v1/chat/completions"
		if upstream.Provider == "anthropic" {
			want = gateway.URL + "/gateway/v1/messages"
		}
		credential, err := cat.ResolveCredential(ctx, upstream.ID, conn.ID)
		if err != nil || credential.Secret != key || credential.BoundBaseURL != conn.BaseURL || upstream.Endpoints[modelruntime.Chat] != want {
			t.Fatal("route did not retain its protocol and bound credential", err)
		}
	}
	bad, err := cat.SupplierModel(ctx, result.Items[1].ID)
	if err != nil {
		t.Fatal(err)
	}
	bad.BaseURL = "http://127.0.0.1:12345/elsewhere"
	if err := cat.SaveSupplierModel(ctx, operator, bad, bad.Version); !errors.Is(err, catalog.ErrSupplierConnectionEndpoint) {
		t.Fatal("supplier edit unexpectedly crossed credential origins", err)
	}

	if _, err := cat.SaveCredential(ctx, operator, "legacy-unbound", "legacy-provider", "Legacy unbound", "old-synthetic-key", true, 0); err != nil {
		t.Fatal(err)
	}
	status, out = command(supplierModelBatchInput{ConnectionID: "legacy-unbound", BaseURL: gateway.URL, Models: []supplierModelBatchRow{
		{Model: "same-id", Adapter: "gemini", Operations: []string{"chat"}},
	}})
	mustOK(t, status, out)
	legacy := decodeOnboardingResult[catalog.SupplierModelBatchResult](t, out)
	old, err := cat.SupplierConnection(ctx, operator, legacy.ConnectionID)
	if err != nil || old.Legacy || old.CredentialVersion != 1 || old.BaseURL != gateway.URL+"/v1beta" || legacy.Items[0].ID == result.Items[0].ID {
		t.Fatal("inline legacy completion changed the key or reused another connection's model", old, err)
	}
	originalAddress := gateway.URL + "/old-anthropic-prefix"
	if err := f.a.DB.Exec(`UPDATE tokenhub_supplier_models SET definition=jsonb_set(definition,'{base_url}',to_jsonb(?::text))
		WHERE id=?`, originalAddress, bad.ID).Error; err != nil {
		t.Fatal(err)
	}
	edited, err := cat.SupplierModel(ctx, bad.ID)
	if err != nil {
		t.Fatal(err)
	}
	saveModel := func(model catalog.SupplierModel, want string) {
		t.Helper()
		status, out, _ := f.call(t, http.MethodPost, path+"/providers", map[string]any{
			"action": "model", "supplier_model": model, "expected_version": model.Version,
		}, "")
		mustOK(t, status, out)
		edited, err = cat.SupplierModel(ctx, model.ID)
		if err != nil || edited.BaseURL != want {
			t.Fatal("single-model editor saved the wrong endpoint", edited.BaseURL, err)
		}
	}
	saveModel(edited, originalAddress)
	edited.BaseURL = gateway.URL
	saveModel(edited, gateway.URL+"/v1")
}
