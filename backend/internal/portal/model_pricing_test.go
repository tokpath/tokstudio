package portal

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func TestPostgresModelPricingPublishesOnePlan(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	ctx, operator := t.Context(), f.a.Installation.OperatorID
	path := "/v1/operators/" + operator + "/pricing"
	operations := []modelruntime.Operation{modelruntime.Chat, modelruntime.Responses}
	const modelID = "one-model-pricing-plan"
	model := catalog.PublicModel{ID: modelID}
	for _, operation := range operations {
		model.Capabilities = append(model.Capabilities, modelruntime.Capability{Operation: operation})
	}
	if err := f.a.Catalog.SavePublicModel(ctx, operator, model, 0); err != nil {
		t.Fatal(err)
	}
	profile := modelruntime.BillingProfile{
		Input:  []modelruntime.BillingItem{{Modality: "text", Template: "characters"}},
		Output: []modelruntime.BillingItem{{Modality: "all", Template: "tokens"}},
	}
	current := func() catalog.PublicModel {
		t.Helper()
		live, err := f.a.Catalog.PublicModel(ctx, modelID)
		if err != nil {
			t.Fatal(err)
		}
		return live
	}
	price := func(id string, billing modelruntime.BillingProfile) catalog.PriceVersion {
		components := []catalog.ComponentRate{}
		for _, meter := range billing.Components(modelruntime.Chat) {
			components = append(components, catalog.ComponentRate{Key: meter.Key, Unit: meter.Unit, Per: meter.Per, Rate: "2"})
		}
		return catalog.PriceVersion{ID: id, Scope: catalog.PriceScope{Kind: "retail"}, Layer: "regular",
			Rule: catalog.PriceRule{Mode: "manual", Components: components}}
	}
	post := func(configuration map[string]any, key string) (int, map[string]any) {
		t.Helper()
		status, body, _ := f.call(t, http.MethodPost, path, map[string]any{"configuration": configuration}, key)
		return status, body
	}
	assertPrice := func(id string, count int64) {
		t.Helper()
		var got int64
		if err := f.a.DB.Table("tokenhub_model_price_versions").Where("id=?", id).Count(&got).Error; err != nil || got != count {
			t.Fatalf("price records = %d, want %d: %v", got, count, err)
		}
	}
	version := current().Version
	firstPrice := price(uuid.NewString(), profile)
	request := map[string]any{"action": "model_pricing", "model_id": modelID, "expected_version": version,
		"operations": operations, "billing": profile, "price": firstPrice}
	request["operations"] = []modelruntime.Operation{modelruntime.Chat, modelruntime.Chat}
	if status, body := post(request, ""); status != http.StatusBadRequest {
		t.Fatalf("duplicated target accepted: %d %v", status, body)
	}
	assertPrice(firstPrice.ID, 0)
	request["operations"] = operations
	key := uuid.NewString()
	status, out := post(request, key)
	mustOK(t, status, out)
	if out["status"] != "applied" {
		t.Fatalf("first plan was not applied together: %v", out)
	}
	status, replay := post(request, key)
	mustOK(t, status, replay)
	if replay["id"] != out["id"] {
		t.Fatalf("same command published twice: %v %v", out, replay)
	}
	assertPrice(firstPrice.ID, 1)
	live := current()
	if live.Version != version+1 || live.Billing[modelruntime.Chat].Input[0].Template != "characters" || live.Billing[modelruntime.Responses].Input[0].Template != "characters" {
		t.Fatalf("first template did not update both selected capabilities: %+v", live)
	}
	clock := time.Now().UTC().Truncate(time.Microsecond)
	f.a.CatalogChanges.Now = func() time.Time { return clock }
	effective := clock.Add(time.Minute)
	newProfile := modelruntime.DefaultBilling(modelruntime.Chat)
	secondPrice := price(uuid.NewString(), newProfile)
	request["billing"], request["price"], request["expected_version"] = newProfile, secondPrice, live.Version
	pendingTime := secondPrice
	pendingTime.EffectiveAt = effective.Add(time.Minute)
	request["price"], request["effective_at"] = pendingTime, effective
	if status, body := post(request, ""); status != http.StatusBadRequest {
		t.Fatalf("two effective times were accepted: %d %v", status, body)
	}
	request["price"] = secondPrice
	status, out = post(request, "")
	mustOK(t, status, out)
	if out["status"] != "announced" {
		t.Fatalf("plan was not scheduled: %v", out)
	}
	planID := out["id"]
	assertPrice(secondPrice.ID, 0)
	if current().Version != live.Version {
		t.Fatal("scheduled template became effective early")
	}
	history := make([]catalog.CatalogChange, 101)
	for i := range history {
		history[i] = catalog.CatalogChange{ID: uuid.NewString(), OperatorID: operator, Kind: "price", ResourceID: fmt.Sprintf("other-model-%d", i),
			Payload: json.RawMessage(`{}`), Fingerprint: "fixture", State: "applied", EffectiveAt: effective, CreatedAt: effective, Evidence: "fixture"}
	}
	if err := f.a.DB.Create(&history).Error; err != nil {
		t.Fatal(err)
	}
	status, out, _ = f.call(t, http.MethodGet, path+"?q="+modelID, nil, "")
	mustOK(t, status, out)
	availableActions := map[string]bool{"model_pricing": true, "pool_pricing": true, "inherit_pool_pricing": true, "listing": true, "pool_authorization_batch": true}
	for _, raw := range out["operations"].([]any) {
		op := raw.(map[string]any)
		name := op["name"].(string)
		if !availableActions[name] {
			t.Fatalf("workspace exposes an unexpected or duplicate pricing action: %v", op)
		}
		delete(availableActions, name)
	}
	if len(availableActions) != 0 {
		t.Fatalf("workspace is missing pricing actions: %v", availableActions)
	}
	values := out["items"].([]any)[0].(map[string]any)["values"].(map[string]any)
	if values["can_edit_billing"] != true || values["billing_pending"] != true || values["current_billing"] == nil {
		t.Fatalf("workspace lacks editable current and pending profiles: %v", values)
	}
	found := false
	for _, raw := range values["price_books"].([]any) {
		book := raw.(map[string]any)
		if book["change_kind"] == catalog.ModelPricingChangeKind {
			found = book["status"] == "scheduled" && len(book["operations"].([]any)) == 2 && book["price"].(map[string]any)["id"] == secondPrice.ID
		}
	}
	if !found {
		t.Fatalf("workspace hid scheduled plan behind price history: %v", values["price_books"])
	}
	status, conflict := post(map[string]any{"action": "model_pricing", "model_id": modelID, "expected_version": live.Version,
		"price": price(uuid.NewString(), profile), "effective_at": effective}, "")
	if status != http.StatusConflict || conflict["error"].(map[string]any)["code"] != "model_pricing_pending" {
		t.Fatalf("separate price bypassed pending combined plan: %d %v", status, conflict)
	}
	coverage := f.a.CatalogChanges.ValidateCoverage
	block := true
	f.a.CatalogChanges.ValidateCoverage = func(ctx context.Context, tx *gorm.DB, v catalog.PriceVersion) error {
		if block && v.ID == secondPrice.ID {
			return catalog.ErrPriceUnavailable
		}
		return coverage(ctx, tx, v)
	}
	clock = effective
	if _, err := f.a.CatalogChanges.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	assertPrice(secondPrice.ID, 0)
	var plan catalog.CatalogChange
	if err := f.a.DB.First(&plan, "id=?", planID).Error; err != nil || plan.State != "announced" || plan.ErrorCode != "application_requires_review" || current().Version != live.Version {
		t.Fatalf("failed coverage allowed half a publication: %+v %v", plan, err)
	}
	block = false
	clock = clock.Add(time.Second)
	if _, err := f.a.CatalogChanges.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	assertPrice(secondPrice.ID, 1)
	if updated := current(); updated.Version != live.Version+1 || updated.Billing[modelruntime.Chat].Input[0].Modality != "all" || updated.Billing[modelruntime.Responses].Input[0].Modality != "all" {
		t.Fatalf("retry did not publish both halves: %+v", updated)
	}
	var book struct{ EffectiveAt time.Time }
	if err := f.a.DB.Table("tokenhub_model_price_versions").Where("id=?", secondPrice.ID).Take(&book).Error; err != nil || !book.EffectiveAt.Equal(clock) {
		t.Fatalf("activated price does not use the plan time: %+v %v", book, err)
	}
	status, out = post(map[string]any{"action": "model_pricing", "model_id": modelID, "expected_version": live.Version + 1,
		"operations": operations, "billing": profile}, "")
	mustOK(t, status, out)
	if updated := current(); out["status"] != "saved" || updated.Version != live.Version+2 || updated.Billing[modelruntime.Responses].Input[0].Template != "characters" {
		t.Fatalf("template-only publication did not update both capabilities: %v %+v", out, updated)
	}
}

func TestPostgresModelPricingPermissionBoundaries(t *testing.T) {
	f := setupPortal(t)
	ctx, operator, owner := t.Context(), f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	path := "/v1/operators/" + operator + "/pricing"
	const modelID = "price-permission-image"
	profile := modelruntime.DefaultBilling(modelruntime.Image)
	profile.Output[0].Variants = []modelruntime.BillingVariant{{ID: "1024x1024", Name: "1024x1024", Size: "1024x1024"}}
	privatePool, err := f.a.Catalog.SaveModelPool(ctx, operator, catalog.ModelPool{Name: "Unlicensed model pool"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	model := catalog.PublicModel{ID: modelID, PoolID: privatePool.ID, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Image}},
		Billing: map[modelruntime.Operation]modelruntime.BillingProfile{modelruntime.Image: profile}}
	if err := f.a.Catalog.SavePublicModel(ctx, operator, model, 0); err != nil {
		t.Fatal(err)
	}
	current, err := f.a.Catalog.PublicModel(ctx, modelID)
	if err != nil {
		t.Fatal(err)
	}
	child, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: owner, ParentOperatorID: operator,
		Kind: organization.Channel, Name: "Child proprietor", LegalName: "Child proprietor"})
	if err != nil {
		t.Fatal(err)
	}
	authorized := f.configureExternalCatalog(t, f.server.URL)
	if err = f.a.Catalog.SetAuthorization(ctx, operator, child.Operator.ID, authorized, true, 0); err != nil {
		t.Fatal(err)
	}
	membership := organization.Membership{ID: uuid.NewString(), OperatorID: child.Operator.ID, StaffID: owner, Role: "custom", Status: "active", CreatedAt: time.Now().UTC()}
	if err = f.a.DB.Table("organization_staff_memberships").Create(&membership).Error; err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Exec("INSERT INTO organization_staff_grants(membership_id,action) VALUES (?,'sales.manage')", membership.ID).Error; err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	if err := f.a.DB.Exec("UPDATE organization_staff_memberships SET role='custom' WHERE staff_id=? AND operator_id=?", owner, operator).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Exec("INSERT INTO organization_staff_grants(membership_id,action) SELECT id,'sales.manage' FROM organization_staff_memberships WHERE staff_id=? AND operator_id=?", owner, operator).Error; err != nil {
		t.Fatal(err)
	}
	status, out, _ := f.call(t, http.MethodGet, path+"?q="+modelID, nil, "")
	mustOK(t, status, out)
	if values := out["items"].([]any)[0].(map[string]any)["values"].(map[string]any); values["can_edit_billing"] != false {
		t.Fatalf("sales staff received template edit permission: %v", values)
	}
	book := func(scope catalog.PriceScope, size string) catalog.PriceVersion {
		return catalog.PriceVersion{Scope: scope, Layer: "regular", Rule: catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{
			{Key: "output_image_images", Unit: "image", Per: "1", Rate: "2"},
			{Key: "output_image_images:" + size, Unit: "image", Per: "1", Rate: "3"},
		}}}
	}
	retail := catalog.PriceScope{Kind: "retail"}
	config := map[string]any{"action": "model_pricing", "model_id": modelID, "expected_version": current.Version}
	post := func() (int, map[string]any) {
		t.Helper()
		status, body, _ := f.call(t, http.MethodPost, path, map[string]any{"configuration": config}, "")
		return status, body
	}
	config["billing"], config["operations"] = profile, []modelruntime.Operation{modelruntime.Image}
	if status, out = post(); status != http.StatusForbidden {
		t.Fatalf("sales staff performed a template-only edit: %d %v", status, out)
	}
	config["price"] = book(retail, "1024x1024")
	if status, out = post(); status != http.StatusForbidden {
		t.Fatalf("sales staff performed a combined edit: %d %v", status, out)
	}
	delete(config, "billing")
	delete(config, "operations")
	config["price"] = book(catalog.PriceScope{Kind: "retail", SellerID: child.Operator.ID}, "1024x1024")
	if status, out = post(); status != http.StatusForbidden {
		t.Fatalf("sales staff changed another operator's retail book: %d %v", status, out)
	}
	config["price"] = book(retail, "2048x2048")
	if status, out = post(); status != http.StatusForbidden || out["error"].(map[string]any)["code"] != "resolution_owner" {
		t.Fatalf("price-only command added a template size: %d %v", status, out)
	}
	legacy := book(retail, "2048x2048")
	legacy.ModelID = modelID
	status, out, _ = f.call(t, http.MethodPost, path, map[string]any{"configuration": map[string]any{"action": "price", "price": legacy}}, "")
	if status != http.StatusForbidden || out["error"].(map[string]any)["code"] != "resolution_owner" {
		t.Fatalf("legacy price command added a template size: %d %v", status, out)
	}
	config["price"] = book(retail, "1024x1024")
	status, out = post()
	mustOK(t, status, out)
	updated, err := f.a.Catalog.PublicModel(ctx, modelID)
	if err != nil || updated.Version != current.Version || len(updated.Billing[modelruntime.Image].Output[0].Variants) != 1 || out["status"] != "published" {
		t.Fatalf("sales price changed the template or failed to publish: %+v %v %v", updated, out, err)
	}
	config["expected_version"] = current.Version + 1
	if status, out = post(); status != http.StatusConflict || out["error"].(map[string]any)["code"] != "version_conflict" {
		t.Fatalf("price-only command accepted a stale model version: %d %v", status, out)
	}

	childPath := "/v1/operators/" + child.Operator.ID + "/pricing"
	config["expected_version"] = current.Version
	status, out, _ = f.call(t, http.MethodPost, childPath, map[string]any{"configuration": config}, "")
	if status != http.StatusForbidden || out["error"].(map[string]any)["code"] != "forbidden" {
		t.Fatalf("child wrote a price outside its authorized model pool: %d %v", status, out)
	}
	allowedModel, err := f.a.Catalog.PublicModel(ctx, authorized)
	if err != nil {
		t.Fatal(err)
	}
	config["model_id"], config["expected_version"] = authorized, allowedModel.Version
	config["price"] = catalog.PriceVersion{Scope: retail, Layer: "regular", Rule: catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{
		{Key: "input", Unit: "token", Per: "1000000", Rate: "2"}, {Key: "cache", Unit: "token", Per: "1000000", Rate: "1"},
		{Key: "output", Unit: "token", Per: "1000000", Rate: "3"},
	}}}
	status, out, _ = f.call(t, http.MethodPost, childPath, map[string]any{"configuration": config}, "")
	mustOK(t, status, out)
	config["billing"], config["operations"] = modelruntime.DefaultBilling(modelruntime.Chat), []modelruntime.Operation{modelruntime.Chat}
	status, out, _ = f.call(t, http.MethodPost, childPath, map[string]any{"configuration": config}, "")
	if status != http.StatusForbidden {
		t.Fatalf("child retail access permitted a shared template edit: %d %v", status, out)
	}
}
