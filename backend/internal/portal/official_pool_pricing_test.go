package portal

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresPoolPricingUsesTheExistingCompleteOfficialOffer(t *testing.T) {
	f := setupPortalMonetary(t, false)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	a := f.a
	operator := a.Installation.OperatorID
	ctx := t.Context()
	if err := a.DB.Exec("UPDATE ledger_monetary_settings SET currency='USD',atg_per_unit=100,effective_at=clock_timestamp()-interval '1 minute' WHERE id='platform'").Error; err != nil {
		t.Fatal(err)
	}
	const complete, partial = "gpt-test-complete", "gpt-test-partial"
	child, err := a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: a.Installation.OwnerStaffID,
		ParentOperatorID: operator, Kind: organization.Channel, Name: "Price summary buyer"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{complete, partial} {
		offer := modelpricing.DirectoryModel{Provider: "openai", ID: id, Source: "models.dev",
			InputModalities: []string{"text"}, OutputModalities: []string{"text"},
			Pricing: modelpricing.DirectoryPricing{Currency: "USD", Base: map[string]ledger.Decimal{"input": ledger.FromInt64(2)}}}
		if id == complete {
			offer.Pricing.Base["output"] = ledger.FromInt64(5)
			offer.Pricing.Base["cache_read"] = ledger.Zero()
		}
		writeOfficialDirectoryOffer(t, a, offer)
		model := catalog.PublicModel{ID: id, OfficialProvider: offer.Provider, OfficialModel: id,
			Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
		if err := a.Catalog.SavePublicModel(ctx, operator, model, 0); err != nil {
			t.Fatal(err)
		}
	}
	endpoint := "/v1/operators/" + operator + "/pricing"
	status, summary, _ := f.call(t, http.MethodGet, endpoint+"?summary_only=true", nil, "")
	mustOK(t, status, summary)
	if len(summary["items"].([]any)) != 0 || len(summary["pricing_pools"].([]any)) != 1 {
		t.Fatal("the pricing index did not return just pool summaries", summary)
	}
	if summary["pricing_pools"].([]any)[0].(map[string]any)["has_current_inherited_price"] != false {
		t.Fatal("an unpublished official offer was treated as an active price", summary)
	}
	status, _, _ = f.call(t, http.MethodPost, endpoint, map[string]any{"configuration": map[string]any{
		"action": "pool_pricing", "pool_id": catalog.DefaultModelPoolID, "expected_version": 0,
		"targets": []map[string]string{{"multiplier": "1.5"}, {"buyer_id": child.Operator.ID, "multiplier": "2"}},
	}}, uuid.NewString())
	if status != http.StatusBadRequest {
		t.Fatal("accepted a split retail and downstream price")
	}
	status, result, _ := f.call(t, http.MethodPost, endpoint, map[string]any{"configuration": map[string]any{
		"action": "pool_pricing", "pool_id": catalog.DefaultModelPoolID, "expected_version": 0,
		"targets": []map[string]string{{"multiplier": "1.5"}},
	}}, uuid.NewString())
	mustOK(t, status, result)
	status, listing, _ := f.call(t, http.MethodGet, endpoint+"?pool_id="+catalog.DefaultModelPoolID, nil, "")
	mustOK(t, status, listing)
	if listing["pricing_pools"].([]any)[0].(map[string]any)["has_current_inherited_price"] != true {
		t.Fatal("live inherited price was not marked for an advance effective date", listing)
	}
	rows := listing["items"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["values"].(map[string]any)["pricing_components"] != nil {
		t.Fatal("the model list should load independently of editable prices", rows)
	}
	status, drafts, _ := f.call(t, http.MethodPost, "/v1/operators/"+operator+"/public-model-batches", map[string]any{
		"pool_id": catalog.DefaultModelPoolID, "model_ids": []string{"new-model-with-no-route"},
	}, uuid.NewString())
	mustOK(t, status, drafts)
	draftID := drafts["items"].([]any)[0].(map[string]any)["id"].(string)
	waitingReasons := map[string]string{partial: "official", draftID: "capabilities"}
	status, listing, _ = f.call(t, http.MethodGet, endpoint+"?pool_id="+catalog.DefaultModelPoolID+"&price_summary=true", nil, "")
	mustOK(t, status, listing)
	rows = listing["items"].([]any)
	if len(rows) != 3 {
		t.Fatal("the new model was missing from the unified price summaries", rows)
	}
	for _, item := range rows {
		row := item.(map[string]any)
		summary := row["values"].(map[string]any)["price_summary"].(map[string]any)
		components := summary["components"].([]any)
		if reason, waiting := waitingReasons[row["id"].(string)]; waiting {
			pending, _ := summary["pending_pool_price"].(map[string]any)
			if summary["status"] != "missing" || len(components) != 0 || pending["reason"] != reason || pending["multiplier"] != "1.5" {
				t.Fatal("the summary should show the inherited multiplier and what the unit price is waiting for", summary)
			}
			continue
		}
		if summary["status"] != "inherited" || len(components) != 3 ||
			components[0].(map[string]any)["amount_atg"] != "300" || components[1].(map[string]any)["amount_atg"] != "750" ||
			components[2].(map[string]any)["amount_atg"] != "0" {
			t.Fatal("preparing platform prices did not use the pool multiplier, including the zero cache rate", summary)
		}
	}
	status, _, _ = f.call(t, http.MethodGet, endpoint+"?pool_id="+catalog.DefaultModelPoolID+"&price_summary=true&buyer_id="+uuid.NewString(), nil, "")
	if status != http.StatusBadRequest {
		t.Fatal("price summary accepted a custom buyer", status)
	}
	for _, id := range []string{complete, partial} {
		status, detail, _ := f.call(t, http.MethodGet, endpoint+"?model_id="+id, nil, "")
		mustOK(t, status, detail)
		row := detail["items"].([]any)[0].(map[string]any)["values"].(map[string]any)
		target := row["inherited_prices"].([]any)[0].(map[string]any)
		if target["available"] != (id == complete) || target["multiplier"] != "1.5" {
			t.Fatal("the official rate book was wrongly available or scaled", target)
		}
		if id == partial {
			continue
		}
		rule := target["price"].(map[string]any)["rule"].(map[string]any)
		got := map[string]string{}
		for _, raw := range rule["components"].([]any) {
			rate := raw.(map[string]any)
			got[rate["key"].(string)] = rate["rate"].(string)
		}
		if got["input"] != "300" || got["output"] != "750" || got["cache"] != "0" {
			t.Fatal("official USD rates were not converted to exact ATG rates", got)
		}
	}
}

func TestPostgresOfficialDirectoryPreservesVerifiedRatesAndAcceptsCompleteRepricing(t *testing.T) {
	f := setupPortalMonetary(t, false)
	a, ctx := f.a, t.Context()
	operator := a.Installation.OperatorID
	now := time.Now().UTC().Truncate(time.Microsecond)
	a.CatalogChanges.Now = func() time.Time { return now }
	if err := a.DB.Exec("UPDATE ledger_monetary_settings SET currency='USD',atg_per_unit=1,effective_at=? WHERE id='platform'", now.Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	const id, provider, threshold = "gpt-verified-rates", "openai", 200_000
	model := catalog.PublicModel{ID: id, OfficialProvider: provider, OfficialModel: id,
		Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
	if err := a.Catalog.SavePublicModel(ctx, operator, model, 0); err != nil {
		t.Fatal(err)
	}
	model, err := a.Catalog.PublicModel(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	storeOffer := func(version string, pricing modelpricing.DirectoryPricing) {
		t.Helper()
		offer := modelpricing.DirectoryModel{Provider: provider, ID: id, Source: "models.dev", Pricing: pricing,
			InputModalities: []string{"text"}, OutputModalities: []string{"text"}}
		writeOfficialDirectoryOffer(t, a, offer)
		if err := a.DB.Exec("UPDATE model_directory_settings SET version=? WHERE id='platform'", version).Error; err != nil {
			t.Fatal(err)
		}
	}
	old := modelpricing.DirectoryPricing{Currency: "USD",
		Base:  map[string]ledger.Decimal{"input": ledger.FromInt64(1), "output": ledger.FromInt64(2), "cache_read": ledger.Zero()},
		Tiers: []modelpricing.DirectoryPriceTier{{AboveInputTokens: threshold, Rates: map[string]ledger.Decimal{"input": ledger.FromInt64(2)}}}}
	storeOffer("directory-old", old)
	var fingerprint string
	if err = a.DB.Raw(`SELECT md5(COALESCE(definition->'pricing','{}'::jsonb)::text) FROM model_directory_rows WHERE provider=? AND model_id=?`, provider, id).Scan(&fingerprint).Error; err != nil || fingerprint == "" {
		t.Fatalf("reading the observed directory price: %q, %v", fingerprint, err)
	}
	verified := catalog.OfficialModelPrice{ModelID: id, ModelVersion: model.Version, Provider: provider, OfficialModel: id,
		SourceVersion: catalog.VerifiedFirstPartyPricePrefix + "fixture", SourceURL: "https://provider.example.test/pricing", DirectoryBaselineFingerprint: fingerprint, Currency: "USD",
		FactorNumerator: "1", FactorDenominator: "1", Rule: catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{
			{Key: "input", Unit: "token", Per: "1000000", Rate: "4"},
			{Key: "output", Unit: "token", Per: "1000000", Rate: "5"},
			{Key: "cache", Unit: "token", Per: "1000000", Rate: "1"},
		}, ContextTiers: []catalog.ContextPriceTier{{AboveInputTokens: threshold, Rates: map[string]string{"input": "8"}}}}}
	revision, err := a.Catalog.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.CatalogChanges.RefreshOfficialModelPrices(ctx, operator, revision, []catalog.OfficialModelPrice{verified}); err != nil {
		t.Fatal(err)
	}
	countPrices := func(want int64) {
		t.Helper()
		var count int64
		if err := a.DB.Table("tokenhub_official_model_prices").Where("public_model_id=?", id).Count(&count).Error; err != nil || count != want {
			t.Fatalf("official versions: got %d, want %d, error %v", count, want, err)
		}
	}
	refresh := func(want int64) {
		t.Helper()
		if err := a.RefreshOfficialPoolPrices(ctx); err != nil {
			t.Fatal(err)
		}
		countPrices(want)
	}
	countPrices(1)
	now = now.Add(time.Hour)
	storeOffer("only-other-directory-models-changed", old)
	refresh(1)
	storeOffer("no-context-tier", modelpricing.DirectoryPricing{Currency: "USD", Base: old.Base})
	refresh(1)
	noCacheRate := old
	noCacheRate.Base = map[string]ledger.Decimal{"input": ledger.FromInt64(1), "output": ledger.FromInt64(2)}
	storeOffer("no-explicit-cache-rate", noCacheRate)
	refresh(1)

	fresh := modelpricing.DirectoryPricing{Currency: "USD",
		Base:  map[string]ledger.Decimal{"input": ledger.FromInt64(6), "output": ledger.FromInt64(5), "cache_read": ledger.FromInt64(1)},
		Tiers: []modelpricing.DirectoryPriceTier{{AboveInputTokens: threshold, Rates: map[string]ledger.Decimal{"input": ledger.FromInt64(9)}}}}
	storeOffer("complete-new-quote", fresh)
	refresh(2)
	scope := catalog.PriceScope{Kind: "retail", SellerID: operator}
	assertRates := func(at time.Time, base, tier string) {
		t.Helper()
		price, err := a.Catalog.ResolveInheritedPoolPrice(ctx, scope, id, at)
		if err != nil {
			t.Fatal(err)
		}
		rule, err := price.DisplayRule()
		if err != nil || len(rule.ContextTiers) != 1 || rule.ContextTiers[0].AboveInputTokens != threshold || rule.ContextTiers[0].Rates["input"] != tier {
			t.Fatalf("context prices at %s: %+v, %v", at, rule, err)
		}
		for _, component := range rule.Components {
			if component.Key == "input" && component.Rate == base {
				return
			}
		}
		t.Fatalf("base input price at %s is not %s: %+v", at, base, rule.Components)
	}
	assertRates(now, "4", "8")
	now = now.Add(time.Hour)
	assertRates(now, "6", "9")
	storeOffer("old-quote-returned", old)
	refresh(2)
}

func writeOfficialDirectoryOffer(t *testing.T, a *Application, offer modelpricing.DirectoryModel) {
	t.Helper()
	raw, err := json.Marshal(offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.DB.Exec(`INSERT INTO model_directory_rows(provider,model_id,definition,search_text) VALUES(?,?,?::jsonb,?)
		ON CONFLICT(provider,model_id) DO UPDATE SET definition=EXCLUDED.definition`, offer.Provider, offer.ID, string(raw), offer.ID).Error; err != nil {
		t.Fatal(err)
	}
}

func TestPostgresOfficialDirectoryPrefersVerifiedRegionalIdentityToRouteReference(t *testing.T) {
	f := setupPortalMonetary(t, false)
	a, ctx := f.a, t.Context()
	operator := a.Installation.OperatorID
	now := time.Now().UTC().Truncate(time.Microsecond)
	a.CatalogChanges.Now = func() time.Time { return now }
	if err := a.DB.Exec("UPDATE ledger_monetary_settings SET currency='USD',atg_per_unit=1,effective_at=? WHERE id='platform'", now.Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	const id, officialID = "regional-test", "qwen-test"
	chat := []modelruntime.Capability{{Operation: modelruntime.Chat}}
	if err := a.Catalog.SavePublicModel(ctx, operator, catalog.PublicModel{ID: id, Capabilities: chat}, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Catalog.SaveCredential(ctx, operator, "test-credential", "test-provider", "Regional fixture", "fake-key", true, 0); err != nil {
		t.Fatal(err)
	}
	if err := a.Catalog.SaveSupplierModel(ctx, operator, catalog.SupplierModel{ID: "test-supplier", CredentialID: "test-credential", Provider: "openai",
		Model: "route-deployment", ReferenceProvider: "alibaba", ReferenceModel: officialID, Enabled: true, Capabilities: chat}, 0); err != nil {
		t.Fatal(err)
	}
	if err := a.Catalog.SaveRouteConfiguration(ctx, operator, catalog.RouteConfiguration{PublicModelID: id,
		Bindings: []catalog.RouteBinding{{SupplierModelID: "test-supplier", Enabled: true}}}, 0); err != nil {
		t.Fatal(err)
	}
	model, err := a.Catalog.PublicModel(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	international := modelpricing.DirectoryModel{Provider: "alibaba", ID: officialID, Source: "models.dev",
		InputModalities: []string{"text"}, OutputModalities: []string{"text"},
		Pricing: modelpricing.DirectoryPricing{Currency: "USD", Base: map[string]ledger.Decimal{
			"input": ledger.FromInt64(10), "output": ledger.FromInt64(20), "cache_read": ledger.Zero(),
		}}}
	writeOfficialDirectoryOffer(t, a, international)
	assertOffer := func(provider string) {
		t.Helper()
		offers, err := officialPricingOffers(ctx, a.DB, []string{id})
		if err != nil || offers[id].Provider != provider {
			t.Fatalf("directory offer provider=%q, want %q, error %v", offers[id].Provider, provider, err)
		}
	}
	assertOffer("alibaba")
	verified := catalog.OfficialModelPrice{ModelID: id, ModelVersion: model.Version, Provider: "alibaba-cn", OfficialModel: officialID,
		SourceVersion: catalog.VerifiedFirstPartyPricePrefix + "regional-fixture", Currency: "CNY", FactorNumerator: "1", FactorDenominator: "1",
		Rule: catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{
			{Key: "input", Unit: "token", Per: "1000000", Rate: "3"},
			{Key: "output", Unit: "token", Per: "1000000", Rate: "6"},
			{Key: "cache", Unit: "token", Per: "1000000", Rate: "1"},
		}}}
	revision, err := a.Catalog.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = a.CatalogChanges.RefreshOfficialModelPrices(ctx, operator, revision, []catalog.OfficialModelPrice{verified}); err != nil {
		t.Fatal(err)
	}
	assertOffer("")
	mainland := international
	mainland.Provider = "alibaba-cn"
	writeOfficialDirectoryOffer(t, a, mainland)
	assertOffer("alibaba-cn")
	if prices, err := a.officialPoolPrices(ctx, a.Catalog, false, []string{id}); err != nil || len(prices) != 1 || prices[0].Currency != "USD" {
		t.Fatalf("expected a complete USD directory candidate, got %+v, %v", prices, err)
	}
	now = now.Add(time.Hour)
	if err = a.RefreshOfficialPoolPrices(ctx); err != nil {
		t.Fatal(err)
	}
	var count int64
	if err = a.DB.Table("tokenhub_official_model_prices").Where("public_model_id=?", id).Count(&count).Error; err != nil || count != 1 {
		t.Fatalf("a USD directory offer replaced the CNY book: count=%d, error %v", count, err)
	}
	model.OfficialProvider, model.OfficialModel = "alibaba", officialID
	if err = a.Catalog.SavePublicModel(ctx, operator, model, model.Version); err != nil {
		t.Fatal(err)
	}
	assertOffer("alibaba")
}
