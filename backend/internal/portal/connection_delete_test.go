package portal

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresSupplierConnectionDeletionRequiresCurrentAuthorizedPreview(t *testing.T) {
	f := setupPortal(t)
	ctx, cat := t.Context(), f.a.Catalog
	operator, owner := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	const secret = "synthetic-retiring-key"
	conn, err := cat.SaveSupplierConnection(ctx, operator, catalog.SupplierConnectionInput{
		Name: "Retiring supplier", BaseURL: "https://retiring.example.test", Adapter: "openai", APIKey: secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	const alternateKey = "alternate-key"
	if _, err := cat.SaveCredential(ctx, operator, alternateKey, alternateKey, "Alternate supplier", "synthetic-alternate-key", true, 0); err != nil {
		t.Fatal(err)
	}
	const targetModel, alternateModel, publicModel = "target-supplier-model", "alternate-supplier-model", "public-preview-model"
	const targetRoute, alternateRoute = "target-route", "alternate-route"
	chat := []modelruntime.Capability{{Operation: modelruntime.Chat}}
	for _, model := range []catalog.SupplierModel{
		{ID: targetModel, CredentialID: conn.ID, BaseURL: conn.BaseURL, Provider: "openai", Model: "target", Enabled: true, Capabilities: chat},
		{ID: alternateModel, CredentialID: alternateKey, Provider: "openai", Model: "alternate", Enabled: true, Capabilities: chat},
	} {
		if err := cat.SaveSupplierModel(ctx, operator, model, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err := cat.SavePublicModel(ctx, operator, catalog.PublicModel{ID: publicModel, Capabilities: chat}, 0); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveRouteConfiguration(ctx, operator, catalog.RouteConfiguration{PublicModelID: publicModel, Bindings: []catalog.RouteBinding{
		{ID: targetRoute, SupplierModelID: targetModel, Enabled: true}, {ID: alternateRoute, SupplierModelID: alternateModel, Enabled: true},
	}}, 0); err != nil {
		t.Fatal(err)
	}
	base := "/v1/operators/" + operator
	connections := base + "/supplier-connections/"
	previewPath, deletePath := connections+conn.ID+"/delete-preview", connections+conn.ID+"/delete"
	if status, _, _ := f.call(t, http.MethodGet, previewPath, nil, ""); status != http.StatusUnauthorized {
		t.Fatalf("anonymous preview returned %d", status)
	}
	const restrictedEmail, restrictedPassword = "restricted-supplier@fixture.test", "fixture-restricted-password"
	restricted := reviewStaff(t, f, owner, operator, restrictedEmail, "readonly")
	hash, err := organization.HashPassword(restrictedPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Model(&restricted).Update("password_hash", hash).Error; err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", restrictedEmail, restrictedPassword)
	if status, _, _ := f.call(t, http.MethodGet, previewPath, nil, ""); status != http.StatusForbidden {
		t.Fatalf("preview without catalog permission returned %d", status)
	}
	if status, _, _ := f.call(t, http.MethodPost, deletePath, map[string]string{"confirmation_token": "supplied-token"}, ""); status != http.StatusForbidden {
		t.Fatalf("deletion without catalog permission returned %d", status)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	status, page, _ := f.call(t, http.MethodGet, base+"/providers", nil, "")
	mustOK(t, status, page)
	if !slices.ContainsFunc(page["row_operations"].([]any), func(raw any) bool {
		action := raw.(map[string]any)
		return action["name"] == deleteSupplierCredentialAction && action["permission"] == "catalog.manage" && action["method"] == http.MethodPost &&
			action["path"] == "/api"+connections+"{id}/delete"
	}) {
		t.Fatal("missing scoped row operation", page["row_operations"])
	}
	for _, raw := range page["items"].([]any) {
		row := raw.(map[string]any)
		wantDelete := row["id"] == conn.ID || row["id"] == alternateKey
		if slices.Contains(row["allowed_actions"].([]any), any(deleteSupplierCredentialAction)) != wantDelete {
			t.Fatal("deletion eligibility did not match credential rows", row)
		}
	}
	if status, _, _ := f.call(t, http.MethodPost, deletePath, struct{}{}, ""); status != http.StatusBadRequest {
		t.Fatalf("deletion without confirmation returned %d", status)
	}
	readPreview := func() map[string]any {
		t.Helper()
		status, preview, headers := f.call(t, http.MethodGet, previewPath, nil, "")
		mustOK(t, status, preview)
		if preview["connection_id"] != conn.ID || preview["name"] != conn.Name || headers.Get("Cache-Control") != "no-store" ||
			preview["supplier_model_count"] != float64(1) || preview["route_count"] != float64(1) || strings.Contains(fmt.Sprint(preview), secret) {
			t.Fatal("unexpected deletion preview", preview)
		}
		models := preview["public_models"].([]any)
		if len(models) != 1 || models[0].(map[string]any)["id"] != publicModel || models[0].(map[string]any)["remaining_enabled_routes"] != float64(1) {
			t.Fatal("preview did not show the surviving public model route", preview)
		}
		return preview
	}
	preview := readPreview()
	status, out, _ := f.call(t, http.MethodPost, connections+conn.ID+"/models", map[string]string{"models": "directory-only-model"}, "")
	mustOK(t, status, out)
	commandKey := uuid.NewString()
	status, out, _ = f.call(t, http.MethodPost, deletePath, map[string]any{"confirmation_token": preview["confirmation_token"]}, commandKey)
	if status != http.StatusConflict || out["error"].(map[string]any)["code"] != "supplier_connection_delete_preview_changed" {
		t.Fatal("stale deletion preview was accepted", status, out)
	}
	preview = readPreview()
	if preview["directory_model_count"] != float64(1) {
		t.Fatal("updated preview omitted the directory entry", preview)
	}
	attemptID := uuid.NewString()
	if err := cat.ClaimRoute(ctx, targetRoute, attemptID, uuid.NewString(), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	preview = readPreview()
	if preview["pending_request_count"] != float64(1) {
		t.Fatal("preview did not report the in-progress request", preview)
	}
	tool := f.issueOps(t, operator, "supplier.previewDelete", "supplier.delete")
	toolPreview := tool.ok(t, "supplier.previewDelete", map[string]any{"connection_id": conn.ID})
	if toolPreview["pending_request_count"] != float64(1) || toolPreview["confirmation_token"] != preview["confirmation_token"] {
		t.Fatal("inconsistent active dependencies")
	}
	if blocked := tool.call(t, "supplier.delete", map[string]any{"connection_id": conn.ID, "confirmation_token": toolPreview["confirmation_token"]}, 409); blocked["code"] != "supplier_connection_delete_in_use" {
		t.Fatal("tool bypassed dispatch guard")
	}
	status, out, _ = f.call(t, http.MethodPost, deletePath, map[string]any{"confirmation_token": preview["confirmation_token"]}, commandKey)
	if status != http.StatusConflict || out["error"].(map[string]any)["code"] != "supplier_connection_delete_in_use" {
		t.Fatal("deletion did not stop while the route was in use", status, out)
	}
	if err := cat.ObserveRoute(ctx, attemptID, modelruntime.Result{State: "not_dispatched"}); err != nil {
		t.Fatal(err)
	}
	input := map[string]any{"confirmation_token": readPreview()["confirmation_token"]}
	for range 2 {
		status, out, _ = f.call(t, http.MethodPost, deletePath, input, commandKey)
		mustOK(t, status, out)
		if out["id"] != conn.ID || out["status"] != "deleted" {
			t.Fatal("unexpected deletion receipt", out)
		}
	}
	if status, _, _ := f.call(t, http.MethodGet, previewPath, nil, ""); status != http.StatusNotFound {
		t.Fatalf("deleted credential still has a preview, status %d", status)
	}
	routes, err := cat.AdminUpstreams(ctx, operator, publicModel)
	if err != nil || len(routes) != 1 || routes[0].SupplierModelID != alternateModel {
		t.Fatal("deletion did not preserve the alternate route", routes, err)
	}
	var retained int64
	if err := f.a.DB.Table("tokenhub_route_leases").Where("attempt_id=? AND finished_at IS NOT NULL", attemptID).Count(&retained).Error; err != nil || retained != 1 {
		t.Fatal("finished route lease was lost", retained, err)
	}
	status, refs, _ := f.call(t, http.MethodGet, base+"/references/routes", nil, "")
	mustOK(t, status, refs)
	choices := refs["items"].([]any)
	if len(choices) != 1 || choices[0].(map[string]any)["value"] != alternateRoute {
		t.Fatal("route choices did not match the surviving route", choices)
	}
}
