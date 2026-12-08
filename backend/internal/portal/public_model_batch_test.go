package portal

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPostgresPublicModelBatchPreservesExistingAndInheritsFirstRouteCapabilities(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	ctx := context.Background()
	operator := f.a.Installation.OperatorID
	base := "/v1/operators/" + operator
	post := func(ids []string, key string) (int, map[string]any) {
		t.Helper()
		code, out, _ := f.call(t, "POST", base+"/public-model-batches", map[string]any{"model_ids": ids}, key)
		return code, out
	}
	batch := []string{"batch-embedding", "  batch-other ", "batch-embedding"}
	key := uuid.NewString()
	for _, action := range []struct{ key, status string }{{key, "created"}, {key, "created"}, {uuid.NewString(), "existing"}} {
		status, out := post(batch, action.key)
		mustOK(t, status, out)
		items := out["items"].([]any)
		if len(items) != 2 || items[0].(map[string]any)["id"] != "batch-embedding" || items[1].(map[string]any)["id"] != "batch-other" || items[0].(map[string]any)["status"] != action.status {
			t.Fatal("unexpected batch or retry result", items)
		}
	}
	status, out := post([]string{"batch-not-saved", "*"}, uuid.NewString())
	if status != http.StatusBadRequest {
		t.Fatal("invalid ID accepted", status, out)
	}
	var count int64
	if err := f.a.DB.Table("tokenhub_public_models").Where("id=?", "batch-not-saved").Count(&count).Error; err != nil || count != 0 {
		t.Fatal("invalid batch left a partial model", err, count)
	}
	before, err := f.a.Catalog.PublicModel(ctx, "batch-embedding")
	if err != nil || !before.AwaitingCapabilities() || before.Version != 1 {
		t.Fatal(before, err)
	}
	if _, err = f.a.Catalog.SaveCredential(ctx, operator, "embedding-supplier", "embedding-supplier", "Embedding", "test-key", true, 0); err != nil {
		t.Fatal(err)
	}
	supplier := catalog.SupplierModel{ID: "embed-upstream", CredentialID: "embedding-supplier", Provider: "openai", Model: "embedding-upstream-id", Enabled: true, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Embedding}}}
	if err = f.a.Catalog.SaveSupplierModel(ctx, operator, supplier, 0); err != nil {
		t.Fatal(err)
	}
	status, out, _ = f.call(t, "GET", base+"/references/supplier-models?public_model_id=batch-embedding&q=embedding-upstream-id", nil, "")
	mustOK(t, status, out)
	refs := out["items"].([]any)
	if len(refs) != 1 || refs[0].(map[string]any)["value"] != supplier.ID {
		t.Fatal("new model has no matching route options", refs)
	}
	configuration := catalog.RouteConfiguration{PublicModelID: before.ID, Strategy: "priority", Bindings: []catalog.RouteBinding{
		{SupplierModelID: supplier.ID},
	}}
	saveRoute := func(expected uint64) (int, map[string]any) {
		t.Helper()
		status, out, _ := f.call(t, "POST", base+"/routes", map[string]any{"route": configuration, "expected_version": expected}, uuid.NewString())
		return status, out
	}
	status, out = saveRoute(0)
	mustOK(t, status, out)
	draft, err := f.a.Catalog.PublicModel(ctx, before.ID)
	if err != nil || !draft.AwaitingCapabilities() || draft.Version != before.Version {
		t.Fatal("a disabled route changed the public model draft", draft, err)
	}
	upstreams, err := f.a.Catalog.AdminUpstreams(ctx, operator, before.ID)
	if err != nil || len(upstreams) != 1 || upstreams[0].Enabled || upstreams[0].Healthy || upstreams[0].Detached || upstreams[0].SupplierModelID != supplier.ID {
		t.Fatal("the draft route was not persisted as a disabled binding", upstreams, err)
	}
	configuration.Bindings[0].ID = upstreams[0].ID
	configuration.Bindings[0].Enabled = true
	if status, out = saveRoute(0); status != http.StatusConflict {
		t.Fatal("a stale activation did not conflict", status, out)
	}
	draft, err = f.a.Catalog.PublicModel(ctx, before.ID)
	if err != nil || !draft.AwaitingCapabilities() || draft.Version != before.Version {
		t.Fatal("a stale activation left public capabilities behind", draft, err)
	}
	status, out = saveRoute(1)
	mustOK(t, status, out)
	after, err := f.a.Catalog.PublicModel(ctx, before.ID)
	if err != nil || after.Enabled || after.Version != before.Version+1 || len(after.Capabilities) != 1 || after.Capabilities[0].Operation != modelruntime.Embedding || !after.Billing[modelruntime.Embedding].Valid(modelruntime.Embedding) {
		t.Fatal("initial route must use real supplier capabilities and billing defaults", after, err)
	}
	upstreams, err = f.a.Catalog.AdminUpstreams(ctx, operator, before.ID)
	if err != nil || len(upstreams) != 1 || upstreams[0].ID != configuration.Bindings[0].ID || !upstreams[0].Enabled || !upstreams[0].Healthy {
		t.Fatal("activation did not reuse the draft route", upstreams, err)
	}
	chatSupplier := catalog.SupplierModel{ID: "chat-upstream", CredentialID: supplier.CredentialID, Provider: "openai", Model: "chat-upstream-id", Enabled: true, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
	if err = f.a.Catalog.SaveSupplierModel(ctx, operator, chatSupplier, 0); err != nil {
		t.Fatal(err)
	}
	configuration.Bindings = append(configuration.Bindings, catalog.RouteBinding{SupplierModelID: chatSupplier.ID})
	status, out = saveRoute(2)
	mustOK(t, status, out)
	status, out = post(batch, uuid.NewString())
	mustOK(t, status, out)
	preserved, err := f.a.Catalog.PublicModel(ctx, before.ID)
	if err != nil || preserved.Version != after.Version || len(preserved.Capabilities) != 1 || preserved.Capabilities[0].Operation != modelruntime.Embedding {
		t.Fatal("a dormant binding or duplicate changed a configured model", preserved, err)
	}
	configuration.Bindings[1].Enabled = true
	status, out = saveRoute(3)
	mustOK(t, status, out)
	updated, err := f.a.Catalog.PublicModel(ctx, before.ID)
	if err != nil || updated.CapabilityMode != catalog.PublicCapabilitiesFromRoute || updated.Version != after.Version || len(updated.Capabilities) != 2 {
		t.Fatal("enabling a second route did not update the derived scope", updated, err)
	}
	saveModel := func(model map[string]any, expected uint64) (int, map[string]any) {
		t.Helper()
		model["id"] = before.ID
		status, out, _ := f.call(t, "POST", base+"/catalog", map[string]any{"model": model, "expected_version": expected}, uuid.NewString())
		return status, out
	}
	manual := map[string]any{"capability_mode": "manual", "capabilities": []modelruntime.Capability{{Operation: modelruntime.Embedding}}}
	status, out = saveModel(manual, updated.Version-1)
	if status != http.StatusConflict || out["error"].(map[string]any)["code"] != "version_conflict" {
		t.Fatal("manual capability update accepted a stale model version", status, out)
	}
	status, out = saveModel(map[string]any{"capability_mode": "manual", "capabilities": []any{}}, updated.Version)
	if status != http.StatusConflict || out["error"].(map[string]any)["code"] != "public_capability_required" {
		t.Fatal("empty manual capabilities silently replaced the routed scope", status, out)
	}
	status, out = saveModel(manual, updated.Version)
	mustOK(t, status, out)
	status, out, _ = f.call(t, "GET", base+"/catalog?pool_id="+before.PoolID+"&q="+before.CallName, nil, "")
	mustOK(t, status, out)
	values := out["items"].([]any)[0].(map[string]any)["values"].(map[string]any)
	if values["capability_mode"] != "manual" || values["capability_effective_at_required"] != false || len(values["capabilities"].([]any)) != 1 || len(values["route_capabilities"].([]any)) != 2 {
		t.Fatal("catalog did not distinguish a manual scope from its routes", values)
	}
	status, out = saveModel(map[string]any{"capability_mode": "route"}, updated.Version+1)
	mustOK(t, status, out)
	status, out = saveModel(map[string]any{"capabilities": []modelruntime.Capability{{Operation: modelruntime.Embedding}}}, updated.Version+2)
	mustOK(t, status, out)
	reset, err := f.a.Catalog.PublicModel(ctx, before.ID)
	if err != nil || reset.CapabilityMode != catalog.PublicCapabilitiesFromRoute || len(reset.Capabilities) != 2 {
		t.Fatal("ordinary edit did not preserve restored route settings", reset, err)
	}
}
