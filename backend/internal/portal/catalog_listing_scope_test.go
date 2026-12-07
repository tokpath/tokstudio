package portal

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func TestPostgresListingAndAuthorizationRequireAnOpenPublicModel(t *testing.T) {
	f := setupPortal(t)
	ctx, platform, owner := t.Context(), f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	model := catalog.PublicModel{ID: "closed-public-model", Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
	if err := f.a.Catalog.SavePublicModel(ctx, platform, model, 0); err != nil {
		t.Fatal(err)
	}
	child, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{
		ActorStaffID: owner, ParentOperatorID: platform, Kind: organization.Channel, Name: "Model client", LegalName: "Synthetic operator",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + platform
	for _, action := range []string{"listing", "authorization"} {
		t.Run(action, func(t *testing.T) {
			configuration := map[string]any{"action": action, "model_id": model.ID, "enabled": true, "expected_version": 0}
			if action == "authorization" {
				configuration["buyer_id"] = child.Operator.ID
			}
			status, out, _ := f.call(t, "POST", base+"/pricing", map[string]any{"configuration": configuration}, "")
			response, _ := out["error"].(map[string]any)
			if status != http.StatusConflict || response["code"] != "public_model_disabled" || response["retryable"] != false {
				t.Fatalf("closed model %s returned %d: %v", action, status, out)
			}
			if action == "listing" {
				configuration["effective_at"] = time.Now().Add(3 * time.Minute)
				status, out, _ = f.call(t, "POST", base+"/pricing", map[string]any{"configuration": configuration}, "")
				response, _ = out["error"].(map[string]any)
				if status != http.StatusConflict || response["code"] != "public_model_disabled" {
					t.Fatalf("closed model scheduled listing returned %d: %v", status, out)
				}
			}
		})
	}
	for _, suffix := range []string{"", "&buyer_id=" + child.Operator.ID} {
		status, out, _ := f.call(t, "GET", base+"/references/models?q="+model.ID+suffix, nil, "")
		mustOK(t, status, out)
		if len(out["items"].([]any)) != 1 {
			t.Fatal("closed model should remain available for price preparation", out)
		}
		status, out, _ = f.call(t, "GET", base+"/references/models?purpose=listing&q="+model.ID+suffix, nil, "")
		mustOK(t, status, out)
		if len(out["items"].([]any)) != 0 {
			t.Fatal("closed model without an existing flag should not be selectable", out)
		}
	}
}

func TestPostgresModelFlagReferencesKeepOnlyOwnListingsGrantsAndPlans(t *testing.T) {
	f := setupPortal(t)
	ctx, platform, owner := t.Context(), f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	create := func(parent string, kind organization.OperatorKind, name string) string {
		t.Helper()
		created, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{
			ActorStaffID: owner, ParentOperatorID: parent, Kind: kind, Name: name, LegalName: "Synthetic operator", BrandName: name,
		})
		if err != nil {
			t.Fatal(err)
		}
		return created.Operator.ID
	}
	oem := create(platform, organization.OEM, "Model reseller")
	invitation, err := f.a.Organization.InviteFirstOwner(ctx, nil, owner, oem, "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.a.Organization.AcceptAuthenticatedStaffInvitation(ctx, nil, invitation.Token, owner, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	buyer := create(oem, organization.Channel, "Model client")
	otherBuyer := create(oem, organization.Channel, "Other model client")
	pool := createFlagTestPool(t, f, "Authorized pool")
	otherPool := createFlagTestPool(t, f, "Separate pool")
	model := f.configureExternalCatalogInPool(t, pool, f.server.URL)
	otherModel := f.configureExternalCatalogInPool(t, otherPool, f.server.URL)
	if err = f.a.Catalog.SetAuthorization(ctx, platform, oem, model, true, 0); err != nil {
		t.Fatal(err)
	}
	if err = f.a.Catalog.SetListing(ctx, oem, model, true, 0); err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + oem
	post := func(configuration map[string]any) (int, map[string]any) {
		t.Helper()
		status, out, _ := f.call(t, "POST", base+"/pricing", map[string]any{"configuration": configuration}, "")
		return status, out
	}
	choices := func(modelID, buyerID string) []any {
		t.Helper()
		path := base + "/references/models?purpose=listing&q=" + modelID
		if buyerID != "" {
			path += "&buyer_id=" + buyerID
		}
		status, out, _ := f.call(t, "GET", path, nil, "")
		mustOK(t, status, out)
		return out["items"].([]any)
	}
	grant := map[string]any{"action": "authorization", "model_id": model, "buyer_id": buyer, "enabled": true, "expected_version": 0}
	status, out := post(grant)
	mustOK(t, status, out)
	status, out = post(grant)
	response, _ := out["error"].(map[string]any)
	if status != http.StatusConflict || response["code"] != "version_conflict" {
		t.Fatalf("stale first authorization returned %d: %v", status, out)
	}
	if err = f.a.Catalog.SetPoolAuthorization(ctx, platform, oem, otherPool, true, 0); err != nil {
		t.Fatal(err)
	}
	status, out = post(map[string]any{"action": "authorization", "model_id": otherModel, "buyer_id": otherBuyer,
		"enabled": true, "expected_version": 0, "effective_at": time.Now().Add(3 * time.Minute)})
	mustOK(t, status, out)
	if err = f.a.DB.Exec("UPDATE tokenhub_model_pool_authorizations SET enabled=false,version=2 WHERE seller_id=? AND buyer_id=? AND pool_id IN ?", platform, oem, []string{pool, otherPool}).Error; err != nil {
		t.Fatal(err)
	}
	for _, scope := range []struct{ buyer, enabled, version string }{
		{"", "listing_enabled", "listing_version"},
		{buyer, "authorization_enabled", "authorization_version"},
	} {
		items := choices(model, scope.buyer)
		if len(items) != 1 {
			t.Fatal("existing record must remain available for withdrawal", items)
		}
		defaults := items[0].(map[string]any)["defaults"].(map[string]any)
		if defaults[scope.enabled] != true || defaults[scope.version] != float64(1) || defaults["model_enabled"] != true || defaults["can_enable"] != false {
			t.Fatal("existing record did not preserve its withdrawal state and revision", defaults)
		}
	}
	if items := choices(model, otherBuyer); len(items) != 0 {
		t.Fatal("an unrelated buyer inherited the existing listing or grant", items)
	}
	if items := choices(otherModel, buyer); len(items) != 0 {
		t.Fatal("an unrelated model was selectable without a grant", items)
	}
	grant["buyer_id"] = otherBuyer
	status, out = post(grant)
	response, _ = out["error"].(map[string]any)
	if status != http.StatusConflict || response["code"] != "model_authorization_required" {
		t.Fatalf("missing upstream authorization returned %d: %v", status, out)
	}
	grant["effective_at"] = time.Now().Add(3 * time.Minute)
	grant["model_id"] = "unknown-model-id"
	if status, out = post(grant); status != http.StatusNotFound {
		t.Fatal("an unknown model accepted a pending authorization", status, out)
	}
	items := choices(otherModel, otherBuyer)
	if len(items) != 1 {
		t.Fatal("own pending plan must remain manageable", items)
	}
	defaults := items[0].(map[string]any)["defaults"].(map[string]any)
	if defaults["pending_enabled"] != true || defaults["can_enable"] != false || defaults["model_enabled"] != nil || defaults["identity"] != "" || defaults["expected_version"] != float64(0) {
		t.Fatal("pending plan was hidden or revealed out-of-scope model data", defaults)
	}
	if items = choices(otherModel, buyer); len(items) != 0 {
		t.Fatal("the plan appeared for a different buyer", items)
	}
}

func TestPostgresListingCoverageDoesNotTraverseUnrelatedOperators(t *testing.T) {
	f := setupPortal(t)
	ctx := context.Background()
	child, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{
		ActorStaffID: f.a.Installation.OwnerStaffID, ParentOperatorID: f.a.Installation.OperatorID,
		Kind: organization.Channel, Name: "Unconfigured independent channel", LegalName: "Synthetic operator"})
	if err != nil {
		t.Fatal(err)
	}
	pool := createFlagTestPool(t, f, "Independent coverage fixture")
	model := f.configureExternalCatalogInPool(t, pool, f.server.URL)
	if err = f.a.Catalog.SetAuthorization(ctx, f.a.Installation.OperatorID, child.Operator.ID, model, true, 0); err != nil {
		t.Fatal(err)
	}
	if err = f.a.Catalog.SetListing(ctx, child.Operator.ID, model, true, 0); err != nil {
		t.Fatal(err)
	}
	// A configured free retail price with positive upstream cost is unbounded;
	// this is distinct from a new operator preparing unpriced stock.
	controller := *f.a.CatalogChanges
	controller.ValidateCoverage = func(context.Context, *gorm.DB, catalog.PriceVersion) error { return nil }
	for _, pair := range []struct {
		scope catalog.PriceScope
		rate  string
	}{{catalog.PriceScope{Kind: "supply", SellerID: f.a.Installation.OperatorID, BuyerID: child.Operator.ID}, "1"}, {catalog.PriceScope{Kind: "retail", SellerID: child.Operator.ID}, "0"}} {
		v := catalog.PriceVersion{ID: uuid.NewString(), Scope: pair.scope, ModelID: model, Layer: "regular", Published: true, EffectiveAt: time.Now().Add(-time.Hour), Rule: catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{{Key: "input", Unit: "token", Per: "1", Rate: pair.rate}, {Key: "output", Unit: "token", Per: "1", Rate: pair.rate}, {Key: "cache", Unit: "token", Per: "1", Rate: pair.rate}}}}
		if _, err = controller.SchedulePrice(ctx, pair.scope.SellerID, v, "synthetic unbounded coverage fixture"); err != nil {
			t.Fatal(err)
		}
	}
	// An unbounded channel cannot pass its own coverage check, but its setup
	// must not gate a listing used only by the platform's direct customers.
	payload, _ := json.Marshal(map[string]any{"enabled": true, "model_id": model})
	change := catalog.CatalogChange{Kind: "listing", EffectiveAt: time.Now().UTC(), Payload: payload}
	change.OperatorID = child.Operator.ID
	if err = f.a.DB.Transaction(func(tx *gorm.DB) error { return f.a.validateCatalogChange(ctx, tx, change) }); err == nil {
		t.Fatal("unconfigured channel unexpectedly passed its own coverage check")
	}
	change.OperatorID = f.a.Installation.OperatorID
	if err = f.a.DB.Transaction(func(tx *gorm.DB) error { return f.a.validateCatalogChange(ctx, tx, change) }); err != nil {
		t.Fatal("independent child blocked platform retail listing:", err)
	}
	// Changes to inherited authorization or the public model still affect the
	// child, and must retain its coverage check.
	change.Kind = "authorization"
	change.Payload, _ = json.Marshal(map[string]any{"buyer_id": child.Operator.ID, "model_id": model, "enabled": false})
	if err = f.a.DB.Transaction(func(tx *gorm.DB) error { return f.a.validateCatalogChange(ctx, tx, change) }); err == nil {
		t.Fatal("authorization change skipped affected child coverage")
	}
	change.Kind = "model"
	if err = f.a.DB.Transaction(func(tx *gorm.DB) error { return f.a.validateCatalogChange(ctx, tx, change) }); err == nil {
		t.Fatal("global model change skipped descendant coverage")
	}
}
