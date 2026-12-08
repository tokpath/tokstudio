package portal

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPostgresTechnologyRoutesLoadOrderRemoveAndProtectCapabilities(t *testing.T) {
	f := setupPortal(t)
	ctx := context.Background()
	operator := f.a.Installation.OperatorID
	base := "/v1/operators/" + operator
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	for _, id := range []string{"tech-chat", "tech-empty"} {
		if e := f.a.Catalog.SavePublicModel(ctx, operator, catalog.PublicModel{ID: id, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}, 0); e != nil {
			t.Fatal(e)
		}
	}
	if err := f.a.DB.Exec("UPDATE tokenhub_public_models SET definition=definition-'capability_mode' WHERE id='tech-chat'").Error; err != nil {
		t.Fatal(err)
	}
	for i, id := range []string{"primary", "backup", "embedding-only"} {
		if _, e := f.a.Catalog.SaveCredential(ctx, operator, id, id, "Supplier "+id, "synthetic-key", true, 0); e != nil {
			t.Fatal(e)
		}
		op := modelruntime.Chat
		if i == 2 {
			op = modelruntime.Embedding
		}
		if e := f.a.Catalog.SaveSupplierModel(ctx, operator, catalog.SupplierModel{ID: id, CredentialID: id, Provider: "openai", Model: "vendor-" + id, Enabled: true, Capabilities: []modelruntime.Capability{{Operation: op}}}, 0); e != nil {
			t.Fatal(e)
		}
	}
	read := func(path string) map[string]any {
		t.Helper()
		status, out, _ := f.call(t, "GET", base+path, nil, "")
		mustOK(t, status, out)
		return out
	}
	refs := read("/references/supplier-models?public_model_id=tech-chat")["items"].([]any)
	if len(refs) != 3 {
		t.Fatal("picker hid a supplier usable for a new capability", refs)
	}
	saveRoute := func(version int, ids ...string) (int, map[string]any) {
		bindings := []map[string]any{}
		for _, id := range ids {
			bindings = append(bindings, map[string]any{"supplier_model_id": id, "enabled": true})
		}
		status, out, _ := f.call(t, "POST", base+"/routes", map[string]any{"route": map[string]any{"public_model_id": "tech-chat", "strategy": "priority", "bindings": bindings}, "expected_version": version}, uuid.NewString())
		return status, out
	}
	save := func(version int, ids ...string) {
		t.Helper()
		status, out := saveRoute(version, ids...)
		mustOK(t, status, out)
	}
	defaults := func() map[string]any {
		t.Helper()
		out := read("/references/models?purpose=routing&q=" + url.QueryEscape("tech-chat"))
		return out["items"].([]any)[0].(map[string]any)["defaults"].(map[string]any)
	}
	save(0, "backup", "primary")
	d := defaults()
	if d["routing_version"] != float64(1) || d["route_bindings"].([]any)[0].(map[string]any)["supplier_model_id"] != "backup" {
		t.Fatal("route picker lost order or used the public model revision", d)
	}
	status, out := saveRoute(0, "primary")
	if status != http.StatusConflict || out["error"].(map[string]any)["code"] != "version_conflict" {
		t.Fatal("reusing the initial route version must report a conflict", status, out)
	}
	if after := defaults(); after["routing_version"] != float64(1) || len(after["route_bindings"].([]any)) != 2 || after["route_bindings"].([]any)[0].(map[string]any)["supplier_model_id"] != "backup" {
		t.Fatal("conflicting save changed the existing route", after)
	}
	save(1, "primary", "backup")
	rows, e := f.a.Catalog.AdminUpstreams(ctx, operator, "tech-chat")
	if e != nil || len(rows) != 2 || rows[0].SupplierModelID != "primary" || rows[1].Priority != 1 {
		t.Fatal("array order did not become route priority", rows, e)
	}
	if e = f.a.DB.Create(&catalog.RouteHealth{UpstreamID: rows[0].ID, Circuit: "open", OpenUntil: timePointer(time.Now().Add(time.Minute))}).Error; e != nil {
		t.Fatal(e)
	}
	page := read("/routes")
	for _, item := range page["items"].([]any) {
		row := item.(map[string]any)
		values := row["values"].(map[string]any)
		if row["id"] == "tech-chat" && values["health_summary"] != "可接单" {
			t.Fatal("healthy backup marked unavailable", values)
		}
		if row["id"] == "tech-empty" && values["health_summary"] == "可接单" {
			t.Fatal("empty route marked ready", values)
		}
	}
	save(2, "backup")
	if bindings := defaults()["route_bindings"].([]any); len(bindings) != 1 || bindings[0].(map[string]any)["supplier_model_id"] != "backup" {
		t.Fatal("removed route returned to configuration", bindings)
	}
	save(3, "backup", "embedding-only")
	if defaults()["routing_version"] != float64(4) {
		t.Fatal("the new capability's route was not saved")
	}
	model, err := f.a.Catalog.PublicModel(ctx, "tech-chat")
	if err != nil || model.CapabilityMode != catalog.PublicCapabilitiesManual || len(model.Capabilities) != 1 || model.Capabilities[0].Operation != modelruntime.Chat || len(model.RouteCapabilities) != 2 {
		t.Fatal("preparing an additional supplier changed the existing manual public scope", model, err)
	}

	// Independent first saves of the same model must commit one complete configuration.
	type attempt struct {
		route catalog.RouteConfiguration
		err   error
	}
	start := make(chan struct{})
	attempts := make(chan attempt, 2)
	for supplier, strategy := range map[string]string{"primary": "lowest_latency", "backup": "lowest_cost"} {
		route := catalog.RouteConfiguration{PublicModelID: "tech-empty", Strategy: strategy, Bindings: []catalog.RouteBinding{{SupplierModelID: supplier, Enabled: true}}}
		go func() {
			<-start
			attempts <- attempt{route, f.a.Catalog.SaveRouteConfiguration(ctx, operator, route, 0)}
		}()
	}
	close(start)
	winner, loser := <-attempts, <-attempts
	if winner.err != nil {
		winner, loser = loser, winner
	}
	if winner.err != nil || !errors.Is(loser.err, catalog.ErrCatalogVersion) {
		t.Fatal("concurrent first route saves must have one winner and one conflict", winner.err, loser.err)
	}
	policy, err := f.a.Catalog.RoutingPolicy(ctx, "tech-empty")
	if err != nil || policy.Version != 1 || policy.Strategy != winner.route.Strategy {
		t.Fatal("the losing save changed the committed policy", policy, err)
	}
	rows, err = f.a.Catalog.AdminUpstreams(ctx, operator, "tech-empty")
	if err != nil || len(rows) != 1 || rows[0].SupplierModelID != winner.route.Bindings[0].SupplierModelID {
		t.Fatal("the losing save changed the committed bindings", rows, err)
	}
}

func TestPostgresTechnologySettingsExposeOnlyNecessaryControls(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + f.a.Installation.OperatorID
	status, page, _ := f.call(t, "GET", base+"/bifrost", nil, "")
	mustOK(t, status, page)
	if ops := page["operations"].([]any); len(ops) != 0 {
		t.Fatal("reference feeds exposed global operations", ops)
	}
	rowOps := page["row_operations"].([]any)
	want := map[string]bool{"sync": true, "sync_directory": true, "set_sync_interval": true, "set_directory_interval": true}
	if len(rowOps) != len(want) {
		t.Fatal("expected a manual sync and interval operation for each reference feed", rowOps)
	}
	for _, raw := range rowOps {
		op := raw.(map[string]any)
		name, _ := op["name"].(string)
		if !want[name] {
			t.Fatal("unexpected reference feed operation", op)
		}
		delete(want, name)
		for _, rawField := range op["fields"].([]any) {
			field := rawField.(map[string]any)
			if field["kind"] != "hidden" && !((name == "set_sync_interval" || name == "set_directory_interval") && field["name"] == "interval_hours" && field["kind"] == "integer") {
				t.Fatal("reference feed exposes an unexpected editable field", name, field)
			}
		}
	}
	status, out, _ := f.call(t, "POST", base+"/bifrost", map[string]any{"action": "configure", "source_url": "https://invalid.example/feed"}, uuid.NewString())
	if status < 400 {
		t.Fatal("removed configuration command remained active", status, out)
	}
	status, out, _ = f.call(t, "POST", base+"/bifrost", map[string]any{"action": "sync"}, uuid.NewString())
	mustOK(t, status, out)
	var obsolete int64
	if e := f.a.DB.Raw("SELECT count(*) FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='model_pricing_settings' AND column_name IN ('source_url','interval_hours','enabled')").Scan(&obsolete).Error; e != nil || obsolete != 0 {
		t.Fatal("obsolete feed settings remain in storage", obsolete, e)
	}
}

func timePointer(value time.Time) *time.Time { return &value }
