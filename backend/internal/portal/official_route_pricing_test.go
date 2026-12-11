package portal

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPostgresPoolPricingProjectsNewAndExistingModelsFromExactRoutes(t *testing.T) {
	f := setupPortalMonetary(t, false)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	a, ctx := f.a, t.Context()
	operator := a.Installation.OperatorID
	base := "/v1/operators/" + operator
	pool := catalog.DefaultModelPoolID
	if err := a.DB.Exec("UPDATE ledger_monetary_settings SET currency='USD',atg_per_unit=100,effective_at=clock_timestamp()-interval '1 minute' WHERE id='platform'").Error; err != nil {
		t.Fatal(err)
	}
	status, out, _ := f.call(t, http.MethodPost, base+"/pricing", map[string]any{"configuration": map[string]any{
		"action": "pool_pricing", "pool_id": pool, "expected_version": 0, "targets": []map[string]string{{"multiplier": "1.5"}},
	}}, "")
	mustOK(t, status, out)

	writeOffer := func(provider, model string) {
		t.Helper()
		writeOfficialDirectoryOffer(t, a, modelpricing.DirectoryModel{Provider: provider, ID: model, Source: "models.dev",
			InputModalities: []string{"text"}, OutputModalities: []string{"text"},
			Pricing: modelpricing.DirectoryPricing{Currency: "USD", Base: map[string]ledger.Decimal{
				"input": ledger.FromInt64(2), "output": ledger.FromInt64(5), "cache_read": ledger.Zero(),
			}},
		})
	}
	const stale, ambiguous = "gpt-later-offer", "gpt-shared-offer"
	writeOffer("openai", ambiguous)
	writeOffer("anthropic", ambiguous)
	status, out, _ = f.call(t, http.MethodPost, base+"/public-model-batches", map[string]any{
		"pool_id": pool, "model_ids": []string{"public-call-alias", stale, ambiguous},
	}, "")
	mustOK(t, status, out)
	items := out["items"].([]any)
	scope := catalog.PriceScope{Kind: "retail", SellerID: operator}
	assertInputRate := func(id, want string) {
		t.Helper()
		price, err := a.Catalog.ResolveInheritedPoolPrice(ctx, scope, id, time.Now().UTC())
		if want == "" {
			if !errors.Is(err, catalog.ErrPriceUnavailable) {
				t.Fatalf("model %s got an inherited price without a complete identified offer: %+v, %v", id, price, err)
			}
			return
		}
		if err != nil {
			t.Fatalf("model %s inherited price: %v", id, err)
		}
		rule, err := price.DisplayRule()
		if err != nil || len(rule.Components) == 0 || rule.Components[0].Key != "input" || rule.Components[0].Rate != want {
			t.Fatalf("model %s inherited input price: %+v, %v", id, rule, err)
		}
	}
	credential := "exact-route-credential"
	if _, err := a.Catalog.SaveCredential(ctx, operator, credential, credential, "Test upstream", "test-key", true, 0); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, len(items))
	for i, upstream := range []string{"openai/" + ambiguous, stale, ambiguous} {
		id := items[i].(map[string]any)["id"].(string)
		ids[i] = id
		assertInputRate(id, "")
		supplier := catalog.SupplierModel{ID: "supplier-" + id, CredentialID: credential, Provider: "openai", Model: upstream, Enabled: true,
			Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
		if err := a.Catalog.SaveSupplierModel(ctx, operator, supplier, 0); err != nil {
			t.Fatal(err)
		}
		status, out, _ = f.call(t, http.MethodPost, base+"/routes", map[string]any{"route": catalog.RouteConfiguration{
			PublicModelID: id, Bindings: []catalog.RouteBinding{{SupplierModelID: supplier.ID, Enabled: true}},
		}}, "")
		mustOK(t, status, out)
	}
	assertInputRate(ids[0], "300")
	assertInputRate(ids[1], "")
	assertInputRate(ids[2], "")
	writeOffer("openai", stale)
	for range 2 {
		if err := a.RefreshOfficialPoolPrices(ctx); err != nil {
			t.Fatal(err)
		}
		assertInputRate(ids[0], "300")
		assertInputRate(ids[1], "300")
		assertInputRate(ids[2], "")
	}
	var count int64
	if err := a.DB.Table("tokenhub_official_model_prices").Where("public_model_id IN ?", ids).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("expected one official snapshot for each recognized model, got %d, %v", count, err)
	}
}

func TestPostgresPoolPricingProjectsAfterCompatibleBillingIsSaved(t *testing.T) {
	f := setupPortalMonetary(t, false)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	a, ctx := f.a, t.Context()
	operator := a.Installation.OperatorID
	base := "/v1/operators/" + operator
	if err := a.DB.Exec("UPDATE ledger_monetary_settings SET currency='USD',atg_per_unit=100,effective_at=clock_timestamp()-interval '1 minute' WHERE id='platform'").Error; err != nil {
		t.Fatal(err)
	}
	const id = "gpt-pricing-after-template-edit"
	writeOfficialDirectoryOffer(t, a, modelpricing.DirectoryModel{Provider: "openai", ID: id, Source: "models.dev",
		InputModalities: []string{"text"}, OutputModalities: []string{"text"},
		Pricing: modelpricing.DirectoryPricing{Currency: "USD", Base: map[string]ledger.Decimal{"input": ledger.FromInt64(2), "output": ledger.FromInt64(5)}},
	})
	model := catalog.PublicModel{ID: id, OfficialProvider: "openai", OfficialModel: id,
		Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}},
		Billing: map[modelruntime.Operation]modelruntime.BillingProfile{modelruntime.Chat: {
			Input: []modelruntime.BillingItem{{Modality: "text", Template: "characters"}},
		}},
	}
	status, out, _ := f.call(t, http.MethodPost, base+"/catalog", map[string]any{"model": model}, "")
	mustOK(t, status, out)
	scope := catalog.PriceScope{Kind: "retail", SellerID: operator}
	if price, err := a.Catalog.ResolveInheritedPoolPrice(ctx, scope, id, time.Now().UTC()); !errors.Is(err, catalog.ErrPriceUnavailable) {
		t.Fatalf("a token offer must not price a character meter: %+v, %v", price, err)
	}
	status, out, _ = f.call(t, http.MethodPost, base+"/pricing", map[string]any{"configuration": map[string]any{
		"action": "model_pricing", "model_id": id, "expected_version": 1,
		"operations": []modelruntime.Operation{modelruntime.Chat}, "billing": modelruntime.DefaultBilling(modelruntime.Chat),
	}}, "")
	mustOK(t, status, out)
	price, err := a.Catalog.ResolveInheritedPoolPrice(ctx, scope, id, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	rule, err := price.DisplayRule()
	if err != nil || len(rule.Components) == 0 || rule.Components[0].Key != "input" || rule.Components[0].Rate != "200" {
		t.Fatalf("the compatible saved billing template did not activate the official basis: %+v, %v", rule, err)
	}
}
