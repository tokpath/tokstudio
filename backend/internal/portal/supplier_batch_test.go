package portal

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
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
	result := decodeSupplierBatchResult(t, out)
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
	repeat := decodeSupplierBatchResult(t, out)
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
	legacy := decodeSupplierBatchResult(t, out)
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

func TestPostgresSupplierModelBatchAdvancesCatalogRevisionOnlyForChanges(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	ctx, cat, operator := t.Context(), f.a.Catalog, f.a.Installation.OperatorID
	path := "/v1/operators/" + operator + "/supplier-model-batches"
	revision := func() uint64 {
		t.Helper()
		version, err := cat.Revision(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return version
	}
	save := func(in supplierModelBatchInput, key string) catalog.SupplierModelBatchResult {
		t.Helper()
		status, out, _ := f.call(t, http.MethodPost, path, in, key)
		mustOK(t, status, out)
		result := decodeSupplierBatchResult(t, out)
		if len(result.Items) != 1 {
			t.Fatal("expected one batch result item", result)
		}
		return result
	}
	in := supplierModelBatchInput{Name: "Revision fixture", BaseURL: "http://127.0.0.1:12345/gateway", APIKey: "synthetic-revision-test-key",
		Models: []supplierModelBatchRow{{Model: "revision-chat", Adapter: "openai", Operations: []string{"chat"}}}}
	before := revision()
	idempotencyKey := uuid.NewString()
	created := save(in, idempotencyKey)
	if after := revision(); created.Items[0].Status != "created" || after != before+1 {
		t.Fatal("creating a connection and model must advance the revision once", created, before, after)
	}
	replay := save(in, idempotencyKey)
	if after := revision(); replay.ConnectionID != created.ConnectionID || !slices.Equal(replay.Items, created.Items) || after != before+1 {
		t.Fatal("idempotency replay changed the batch result or revision", replay, after)
	}
	conn, err := cat.SupplierConnection(ctx, operator, created.ConnectionID)
	if err != nil {
		t.Fatal(err)
	}
	in.ConnectionID, in.BaseURL, in.APIKey, in.ExpectedVersion = conn.ID, conn.BaseURL, "", &conn.Version
	unchanged := save(in, "")
	if after := revision(); unchanged.Items[0].Status != "existing" || unchanged.Items[0].ID != created.Items[0].ID || after != before+1 {
		t.Fatal("an unchanged batch advanced the catalog revision", unchanged, after)
	}
	in.Name = "Renamed revision fixture"
	renamed := save(in, "")
	if after := revision(); renamed.Items[0].Status != "existing" || after != before+2 {
		t.Fatal("changing only the connection must advance the revision", renamed, after)
	}
	current, err := cat.SupplierConnection(ctx, operator, conn.ID)
	if err != nil || current.Version != conn.Version+1 || current.Name != in.Name {
		t.Fatal("the update did not persist the renamed connection", current, err)
	}
	in.Name, in.BaseURL, in.ExpectedVersion = "", "", &current.Version
	in.Models[0].Model = "concurrent-revision-chat"
	var results [2]catalog.SupplierModelBatchResult
	var commands sync.WaitGroup
	for i := range results {
		commands.Go(func() { results[i] = save(in, "") })
	}
	commands.Wait()
	if len(results[0].Items) != 1 || len(results[1].Items) != 1 {
		t.Fatal("concurrent batches did not both finish", results)
	}
	first, second := results[0].Items[0], results[1].Items[0]
	if after := revision(); first.ID != second.ID || first.Status == second.Status || after != before+3 {
		t.Fatal("concurrent batches must create the model and advance the revision once", first, second, after)
	}
}

func decodeSupplierBatchResult(t *testing.T, data map[string]any) catalog.SupplierModelBatchResult {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var result catalog.SupplierModelBatchResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}
