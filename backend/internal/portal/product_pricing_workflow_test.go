package portal

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresCacheWriteTemplateCanActivateWithOptionalPrices(t *testing.T) {
	f := setupPortal(t)
	ctx, operator := t.Context(), f.a.Installation.OperatorID
	modelID := f.configureExternalCatalog(t, f.server.URL)
	if err := f.a.DB.Exec("UPDATE organization_operator_statuses SET model_usage=true WHERE operator_id=?", operator).Error; err != nil {
		t.Fatal(err)
	}
	draft, err := f.a.Catalog.PublicModel(ctx, modelID)
	if err != nil {
		t.Fatal(err)
	}
	draft.Billing[modelruntime.Chat].Input[0].CacheWrite = []string{"all", "5m", "1h"}
	now := time.Now().UTC().Truncate(time.Microsecond)
	changes := f.a.CatalogChanges
	changes.Now = func() time.Time { return now }
	plan, err := changes.SchedulePublicModel(ctx, operator, draft, draft.Version, now.Add(2*time.Minute), "")
	if err != nil {
		t.Fatal(err)
	}
	price := catalog.PriceVersion{
		ID: uuid.NewString(), Scope: catalog.PriceScope{Kind: "retail", SellerID: operator}, ModelID: modelID,
		Layer: "regular", EffectiveAt: now.Add(time.Minute), Rule: catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{
			{Key: "cache_write_5m", Unit: "token", Per: "1000000", Rate: "2"},
		}},
	}
	if _, err = changes.SchedulePrice(ctx, operator, price, ""); err != nil {
		t.Fatal(err)
	}
	now = plan.EffectiveAt
	if _, err = changes.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	live, err := f.a.Catalog.PublicModel(ctx, modelID)
	if err != nil || live.Version != draft.Version+1 {
		t.Fatalf("template did not activate with base rates and an optional write price: version %d, error %v", live.Version, err)
	}

	live.Billing[modelruntime.Chat].Input[0].CacheWrite = []string{"all", "5m", "30m", "1h"}
	if _, err = changes.SchedulePublicModel(ctx, operator, live, live.Version, now.Add(2*time.Minute), ""); err != nil {
		t.Fatal(err)
	}
	price.ID, price.EffectiveAt = uuid.NewString(), now.Add(time.Minute)
	price.Rule.Components = []catalog.ComponentRate{
		{Key: "cache_write_1h", Unit: "token", Per: "1000000", Rate: "4"},
		{Key: "cache_write", Unit: "token", Per: "1000000", Rate: "0"},
	}
	if _, err = changes.SchedulePrice(ctx, operator, price, ""); err != nil {
		t.Fatal(err)
	}
	now = price.EffectiveAt
	if _, err = changes.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	models, err := f.a.Catalog.PublicCatalog(ctx, operator, now, modelID)
	if err != nil || len(models) != 1 || models[0].Status != "available" {
		t.Fatalf("the fully priced model is unavailable: %+v, error %v", models, err)
	}
	rates := map[string]string{}
	for _, component := range models[0].Prices {
		rates[component.Component] = component.AmountATG
	}
	if rates["cache_write_5m"] != "" || rates["cache_write_1h"] != "4" || rates["cache_write"] != "0" || rates["cache"] != "0.001" || rates["input"] != "0.001" {
		t.Fatalf("the live catalog prices were incomplete: %+v", rates)
	}
}

func TestPostgresLegacyPackageRequiresRepublicationBeforeNewPurchase(t *testing.T) {
	f := setupPortal(t)
	ctx := t.Context()
	op, owner := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	f.openRegistration(t)
	const email = "legacy-package-buyer@example.test"
	f.registered(t, email)
	quote, err := f.a.Commerce.PublishPackage(ctx, nil, commerce.PublishPackageInput{
		OperatorID: op, ActorStaffID: owner, Name: "Legacy quote", PriceMoney: ledger.FromInt64(12), Period: ledger.Month,
		NewPurchaseEnabled: true, RenewalEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	legacy := quote
	legacy.ID, legacy.Version = uuid.NewString(), quote.Version+1
	legacy.PaidATG, legacy.PaidATGRemainder = ledger.FromInt64(99), ""
	if err = f.a.DB.Table("commerce_package_quotes").Create(&legacy).Error; err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Table("commerce_packages").Where("id=?", quote.PackageID).Update("current_quote_id", legacy.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Exec("UPDATE organization_operator_statuses SET new_purchase=true, renewal=true WHERE operator_id=?", op).Error; err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	path := "/v1/operators/" + op + "/plans"
	status, out, _ := f.call(t, "GET", path, nil, "")
	mustOK(t, status, out)
	v := planItemByID(t, out, quote.PackageID)["values"].(map[string]any)
	if v["purchase_amount_out_of_date"] != true || v["paid_atg"] != "99" {
		t.Fatal("must flag the existing quote while preserving its published amount", v)
	}
	status, out, _ = f.call(t, "GET", "/v1/public/plans", nil, "")
	mustOK(t, status, out)
	v = planItemByID(t, out, quote.PackageID)
	if v["status"] != "disabled" || v["auto_renew_available"] != false {
		t.Fatal("legacy quote is available for a new agreement", v)
	}
	f.login(t, "customer", email, "customer-password-test")
	status, out, _ = f.call(t, "POST", "/v1/me/orders/quotes", map[string]any{"plan_id": quote.PackageID}, "")
	if status != 409 || out["error"].(map[string]any)["code"] != "package_purchase_out_of_date" {
		t.Fatal("legacy price and amount were offered for a new purchase", status, out)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	status, out, _ = f.call(t, "POST", path, map[string]any{
		"package_id": quote.PackageID, "expected_version": legacy.Version, "name": "Legacy quote", "price_money": "12", "gift_atg": "0",
		"period": "month", "new_purchase_enabled": true, "renewal_enabled": true,
	}, "")
	mustOK(t, status, out)
	status, out, _ = f.call(t, "GET", "/v1/public/plans", nil, "")
	mustOK(t, status, out)
	v = planItemByID(t, out, quote.PackageID)
	if v["status"] != "active" || v["auto_renew_available"] != true || v["purchase_atg"] != "12" {
		t.Fatal("republication did not restore the new-sale option", v)
	}
}

func TestPostgresProductPricingNeedsNoManualPublicationPaperwork(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	ctx, operator := context.Background(), f.a.Installation.OperatorID
	base := "/v1/operators/" + operator
	model := "new-unlisted-model"
	status, out, _ := f.call(t, "POST", base+"/catalog", map[string]any{"configuration": map[string]any{"model": map[string]any{"id": model, "capabilities": []map[string]string{{"operation": "chat"}}}, "expected_version": 0}}, "")
	mustOK(t, status, out)
	status, out, _ = f.call(t, "GET", base+"/pricing", nil, "")
	mustOK(t, status, out)
	items := out["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["status"] != "disabled" {
		t.Fatal("unlisted model cannot be prepared", out)
	}
	status, out, _ = f.call(t, "GET", base+"/pricing?q=not-a-matching-model", nil, "")
	mustOK(t, status, out)
	if len(out["items"].([]any)) != 0 || out["search_supported"] != true {
		t.Fatal("model search is unavailable or ignored", out)
	}
	for _, name := range []string{model, "another-model"} {
		if name != model {
			if e := f.a.Catalog.SavePublicModel(ctx, operator, catalog.PublicModel{ID: name, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}, 0); e != nil {
				t.Fatal(e)
			}
		}
		key := uuid.NewString()
		price := map[string]any{"action": "price", "price": map[string]any{"model_id": name, "scope": map[string]string{"kind": "retail"}, "layer": "regular", "rule": map[string]any{"mode": "manual", "components": []map[string]string{{"key": "input", "unit": "token", "per": "1000000", "rate": "1"}, {"key": "cache", "unit": "token", "per": "1000000", "rate": "0.1"}, {"key": "output", "unit": "token", "per": "1000000", "rate": "2"}}}}}
		status, out, _ = f.call(t, "POST", base+"/pricing", map[string]any{"configuration": price}, key)
		mustOK(t, status, out)
		if out["status"] != "published" {
			t.Fatal("each model's first price must publish directly", out)
		}
		status, replay, _ := f.call(t, "POST", base+"/pricing", map[string]any{"configuration": price}, key)
		mustOK(t, status, replay)
		if replay["id"] != out["id"] {
			t.Fatal("publication replay generated another version")
		}
	}
	// A revision needs the operator's time. Notices go out before the response,
	// and a time only 30 seconds ahead is accepted.
	effective := time.Now().UTC().Add(30 * time.Second).Truncate(time.Microsecond)
	change := map[string]any{"configuration": map[string]any{"action": "price", "price": map[string]any{"model_id": model, "scope": map[string]string{"kind": "retail"}, "layer": "regular", "effective_at": effective, "rule": map[string]any{"mode": "manual", "components": []map[string]string{{"key": "input", "unit": "token", "per": "1000000", "rate": "3"}}}}}}
	status, out, _ = f.call(t, "POST", base+"/pricing", change, "")
	mustOK(t, status, out)
	if out["status"] != "applied" {
		t.Fatal("revision was not notified on submit", out)
	}
	var pending catalog.CatalogChange
	if err := f.a.DB.First(&pending, "id=?", out["id"]).Error; err != nil || pending.AnnouncedAt == nil || !pending.EffectiveAt.Equal(effective) {
		t.Fatal("operator effective time was replaced", pending, err)
	}
	omitted := map[string]any{"configuration": map[string]any{"action": "price", "price": map[string]any{"model_id": model, "scope": map[string]string{"kind": "retail"}, "layer": "regular", "rule": map[string]any{"mode": "manual", "components": []map[string]string{{"key": "input", "unit": "token", "per": "1000000", "rate": "4"}}}}}}
	status, out, _ = f.call(t, "POST", base+"/pricing", omitted, "")
	if status != 400 {
		t.Fatal("revision without an effective time was accepted", status, out)
	}

	// Package publishing accepts the business inputs without IDs, contract
	// references or a manually chosen timezone. Editing preserves its timezone.
	packageInput := map[string]any{"name": "Simple package", "price_money": "80", "gift_atg": "20", "period": "month", "new_purchase_enabled": true, "renewal_enabled": true, "expected_version": 0}
	status, out, _ = f.call(t, "POST", base+"/plans", packageInput, "")
	mustOK(t, status, out)
	pkg, err := f.a.Commerce.GetPackage(ctx, nil, operator, out["id"].(string))
	if err != nil {
		t.Fatal(err)
	}
	quote, err := f.a.Commerce.GetQuote(ctx, nil, *pkg.CurrentQuoteID)
	if err != nil || quote.Timezone != "Asia/Shanghai" || quote.PriceMoney.String() != "80" || quote.PaidATG.String() != "80" {
		t.Fatal(quote, err)
	}
	packageInput["package_id"], packageInput["expected_version"], packageInput["new_purchase_enabled"] = pkg.ID, 1, false
	packageInput["price_money"] = "75.125"
	status, out, _ = f.call(t, "POST", base+"/plans", packageInput, "")
	mustOK(t, status, out)
	pkg, err = f.a.Commerce.GetPackage(ctx, nil, operator, pkg.ID)
	if err != nil || pkg.NewPurchaseEnabled || !pkg.RenewalEnabled {
		t.Fatal("new sales and renewal are coupled", pkg, err)
	}
	quote, err = f.a.Commerce.GetQuote(ctx, nil, *pkg.CurrentQuoteID)
	if err != nil || quote.Timezone != "Asia/Shanghai" || quote.Version != 2 || quote.PaidATG.String() != "75.125" {
		t.Fatal("editing lost package identity, timezone or the derived purchase amount", quote, err)
	}
	active := f.configureExternalCatalog(t, f.server.URL)
	f.openRegistration(t)
	business, err := f.a.Organization.GetBusinessStatus(ctx, nil, operator)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.a.Organization.SetBusinessStatus(ctx, nil, organization.SetBusinessStatusInput{ActorStaffID: f.a.Installation.OwnerStaffID, OperatorID: operator, Feature: organization.ModelUsage, Enabled: true, ExpectedVersion: business.Version, EvidenceReference: "synthetic live service"}, f.a); err != nil {
		t.Fatal(err)
	}
	current, err := f.a.Catalog.PublicModel(ctx, active)
	if err != nil {
		t.Fatal(err)
	}
	profile := map[string]any{"input": []map[string]string{{"modality": "text", "template": "characters"}}, "output": []map[string]string{{"modality": "text", "template": "tokens"}}}
	templateAt := time.Now().UTC().Add(8 * time.Minute).Truncate(time.Microsecond)
	request := map[string]any{"configuration": map[string]any{"action": "billing", "model_id": active, "operation": "chat", "billing": profile, "expected_version": current.Version, "effective_at": templateAt}}
	status, out, _ = f.call(t, "POST", base+"/pricing", request, "")
	mustOK(t, status, out)
	if out["status"] != "announced" {
		t.Fatal("open-model template was not announced on submit", out)
	}
	firstChange := out["id"]
	status, out, _ = f.call(t, "GET", base+"/references/models?q="+active, nil, "")
	mustOK(t, status, out)
	defaults := out["items"].([]any)[0].(map[string]any)["defaults"].(map[string]any)
	meters := defaults["pricing_components"].([]any)
	if meters[0].(map[string]any)["key"] != "input_text_characters" {
		t.Fatal("cannot prepare prices until template activates", defaults)
	}
	profile["input"] = []map[string]string{{"modality": "text", "template": "characters"}, {"modality": "image", "template": "megapixels"}}
	status, out, _ = f.call(t, "POST", base+"/pricing", request, "")
	mustOK(t, status, out)
	pending = catalog.CatalogChange{}
	if err := f.a.DB.First(&pending, "id=?", firstChange).Error; err != nil || pending.State != "superseded" {
		t.Fatal("re-edit left stale changes competing", pending, err)
	}
	clock := time.Now().UTC().Add(4 * time.Minute)
	f.a.CatalogChanges.Now = func() time.Time { return clock }
	if _, err = f.a.CatalogChanges.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Minute)
	if _, err = f.a.CatalogChanges.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	still, err := f.a.Catalog.PublicModel(ctx, active)
	if err != nil || still.Version != current.Version {
		t.Fatal("live service switched before replacement prices were ready", still, err)
	}
	price := map[string]any{"configuration": map[string]any{"action": "price", "price": map[string]any{"model_id": active, "scope": map[string]string{"kind": "retail"}, "layer": "regular", "effective_at": time.Now().UTC().Add(time.Minute), "rule": map[string]any{"mode": "manual", "components": []map[string]string{
		{"key": "input_text_characters", "unit": "character", "per": "1000", "rate": "1"},
		{"key": "input_image_megapixels", "unit": "megapixel", "per": "1", "rate": "2"},
		{"key": "input_image_megapixels:1024x1024", "unit": "megapixel", "per": "1", "rate": "3"},
		{"key": "output_text_tokens", "unit": "token", "per": "1000000", "rate": "4"},
	}}}}}
	status, out, _ = f.call(t, "POST", base+"/pricing", price, "")
	mustOK(t, status, out)
	if _, err = f.a.CatalogChanges.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(3 * time.Minute)
	if _, err = f.a.CatalogChanges.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	ready, err := f.a.Catalog.PublicModel(ctx, active)
	if err != nil || ready.Version != current.Version+1 || ready.Billing[modelruntime.Chat].Input[0].Template != "characters" {
		t.Fatal("later prices did not unblock automatic template publication", ready, err)
	}
}

func TestPostgresBillingTemplateEffectiveTimeRequirements(t *testing.T) {
	f := setupPortal(t)
	ctx, op, owner := t.Context(), f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	base := "/v1/operators/" + op
	const draft, paused = "draft-billing-model", "paused-billing-model"
	pools := map[string]string{draft: createFlagTestPool(t, f, "Draft"), paused: createFlagTestPool(t, f, "Paused")}
	for _, id := range []string{draft, paused} {
		model := catalog.PublicModel{ID: id, PoolID: pools[id], CallName: id, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
		if err := f.a.Catalog.SavePublicModel(ctx, op, model, 0); err != nil {
			t.Fatal(err)
		}
	}
	enabled := f.configureExternalCatalog(t, f.server.URL)
	if err := f.a.DB.Exec("DELETE FROM tokenhub_model_pool_listings WHERE operator_id=? AND pool_id=?", op, catalog.DefaultModelPoolID).Error; err != nil {
		t.Fatal(err)
	}
	downstream, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: owner, ParentOperatorID: op, Kind: organization.OEM, Name: "Billing fixture", LegalName: "Billing fixture", BrandName: "Billing fixture"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Exec("INSERT INTO tokenhub_model_pool_listings (operator_id,pool_id,enabled,version) VALUES (?,?,false,2),(?,?,true,1)", downstream.Operator.ID, pools[draft], downstream.Operator.ID, pools[paused]).Error; err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	for _, tc := range []struct {
		name     string
		model    string
		required bool
	}{
		{"disabled without enabled listings", draft, false},
		{"enabled without listings", enabled, true},
		{"disabled with downstream listing", paused, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, surface := range []struct{ path, metadata string }{
				{base + "/pricing?q=" + tc.model, "values"},
				{base + "/references/models?purpose=billing&q=" + tc.model, "defaults"},
			} {
				status, out, _ := f.call(t, "GET", surface.path, nil, "")
				mustOK(t, status, out)
				items := out["items"].([]any)
				if len(items) != 1 || items[0].(map[string]any)[surface.metadata].(map[string]any)["billing_effective_at_required"] != tc.required {
					t.Fatalf("incorrect billing time requirement from %s: %v", surface.path, items)
				}
			}
			model, err := f.a.Catalog.PublicModel(ctx, tc.model)
			if err != nil {
				t.Fatal(err)
			}
			profile := modelruntime.BillingProfile{
				Input:  []modelruntime.BillingItem{{Modality: "text", Template: "characters"}},
				Output: []modelruntime.BillingItem{{Modality: "text", Template: "tokens"}},
			}
			input := map[string]any{"action": "billing", "model_id": model.ID, "operation": "chat", "billing": profile, "expected_version": model.Version}
			status, out, _ := f.call(t, "POST", base+"/pricing", map[string]any{"configuration": input}, "")
			if tc.required {
				if status != 400 || out["error"].(map[string]any)["code"] != "effective_time_required" {
					t.Fatal("billing template edit must have an effective time", status, out)
				}
				return
			}
			mustOK(t, status, out)
			updated, err := f.a.Catalog.PublicModel(ctx, model.ID)
			if err != nil || out["status"] != "saved" || updated.Version != model.Version+1 || updated.Billing[modelruntime.Chat].Input[0].Template != "characters" {
				t.Fatal("billing template was not saved immediately", out, updated, err)
			}
		})
	}
}

func TestPostgresFirstListingImmediatelyUpdatesPricingAndCustomerModels(t *testing.T) {
	f := setupPortal(t)
	op := f.a.Installation.OperatorID
	pool := catalog.DefaultModelPoolID
	first := f.configureExternalCatalog(t, f.server.URL)
	second := f.configureExternalCatalog(t, f.server.URL)
	// Both verified models are ready for their first pool publication.
	if err := f.a.DB.Exec("DELETE FROM tokenhub_model_pool_listings WHERE operator_id=? AND pool_id=?", op, pool).Error; err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + op
	path := base + "/model-pools/" + pool
	input := map[string]any{"enabled": true, "expected_version": 0}
	key := uuid.NewString()
	status, out, _ := f.call(t, "POST", path+"/listing", input, key)
	mustOK(t, status, out)
	if out["status"] != "configured" {
		t.Fatal("new model unexpectedly delayed", out)
	}
	status, replay, _ := f.call(t, "POST", path+"/listing", input, key)
	mustOK(t, status, replay)
	if replay["id"] != out["id"] {
		t.Fatal("listing replay changed result", replay)
	}
	var changes int64
	if err := f.a.DB.Table("tokenhub_catalog_changes").Where("operator_id=? AND kind='listing' AND resource_id=?", op, pool).Count(&changes).Error; err != nil || changes != 0 {
		t.Fatal("first listing created a notification plan", changes, err)
	}
	var checks int64
	if err := f.a.DB.Table("portal_price_checks").Where("price_id=? AND operator_id=?", "model-pool-listing:"+op+":"+pool, op).Count(&checks).Error; err != nil || checks != 1 {
		t.Fatal("first listing did not recalculate coverage exactly once", checks, err)
	}
	status, out, _ = f.call(t, "GET", base+"/pricing", nil, "")
	mustOK(t, status, out)
	found := map[string]bool{}
	for _, r := range out["items"].([]any) {
		row := r.(map[string]any)
		if row["id"] == first || row["id"] == second {
			found[row["id"].(string)] = row["status"] == "available"
		}
	}
	if !found[first] || !found[second] {
		t.Fatal("pricing workspace did not update", out)
	}
	status, out, _ = f.call(t, "GET", "/v1/public/models", nil, "")
	mustOK(t, status, out)
	found = map[string]bool{}
	for _, r := range out["items"].([]any) {
		row := r.(map[string]any)
		if row["id"] == first || row["id"] == second {
			found[row["id"].(string)] = true
		}
	}
	if !found[first] || !found[second] {
		t.Fatal("platform direct customer catalog did not update", out)
	}
	status, out, _ = f.call(t, "POST", path+"/listing", map[string]any{"enabled": false, "expected_version": 1}, uuid.NewString())
	if status != http.StatusBadRequest || out["error"].(map[string]any)["code"] != "effective_time_required" {
		t.Fatal("unlisting was accepted without an effective time", status, out)
	}
	effective := time.Now().UTC().Truncate(time.Second).Add(3 * time.Minute)
	status, out, _ = f.call(t, "POST", path+"/listing", map[string]any{
		"enabled": false, "expected_version": 1, "effective_at": effective,
	}, uuid.NewString())
	mustOK(t, status, out)
	withdrawal := out["id"]
	status, out, _ = f.call(t, "GET", path, nil, "")
	mustOK(t, status, out)
	if out["listing_enabled"] != true || out["listing_pending_enabled"] != false || out["listing_effective_at"] == nil {
		t.Fatal("live listing or scheduled withdrawal missing", out)
	}
	replacementAt := effective.Add(time.Minute)
	status, out, _ = f.call(t, "POST", path+"/listing", map[string]any{
		"enabled": true, "expected_version": 0, "effective_at": replacementAt,
	}, uuid.NewString())
	if status != http.StatusConflict || out["error"].(map[string]any)["code"] != "version_conflict" {
		t.Fatal("stale replacement was accepted", status, out)
	}
	status, out, _ = f.call(t, "POST", path+"/listing", map[string]any{
		"enabled": true, "expected_version": 1, "effective_at": replacementAt,
	}, uuid.NewString())
	mustOK(t, status, out)
	if out["status"] != "announced" {
		t.Fatal("keeping the pool listed did not save a replacement plan", out)
	}
	var superseded catalog.CatalogChange
	if err := f.a.DB.First(&superseded, "id=?", withdrawal).Error; err != nil || superseded.State != "superseded" {
		t.Fatal("the old withdrawal plan remained active", superseded, err)
	}
	status, out, _ = f.call(t, "GET", path, nil, "")
	mustOK(t, status, out)
	announcedAt, _ := out["listing_effective_at"].(string)
	scheduledAt, err := time.Parse(time.RFC3339, announcedAt)
	if err != nil || out["listing_enabled"] != true || out["listing_pending_enabled"] != true || !scheduledAt.Equal(replacementAt) {
		t.Fatal("the replacement plan did not retain the existing listing", out, err)
	}
	controller := *f.a.CatalogChanges
	now := effective.Add(time.Second)
	controller.Now = func() time.Time { return now }
	for _, at := range []time.Time{now, replacementAt.Add(time.Second)} {
		now = at
		if _, err := controller.Run(t.Context(), 20); err != nil {
			t.Fatal(err)
		}
		flag, err := f.a.Catalog.PoolListing(t.Context(), op, pool)
		if err != nil || !flag.Enabled || flag.Version != 1 {
			t.Fatal("replacement unexpectedly changed the live listing", flag, err)
		}
	}
}
