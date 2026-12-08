package catalog

import (
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPostgresPoolPricesFollowAndKeepAcceptedTerms(t *testing.T) {
	store := newCommerceTestStore(t)
	ctx := t.Context()
	model := multiCapabilityPricingModel(t, store, true)
	controller, now, _ := testController(t, store, "platform")
	*now = now.Truncate(time.Microsecond)
	controller.Audience = testNoticeAudience{descendants: map[string][]string{"platform": {"oem"}}}
	if err := store.SetPoolAuthorization(ctx, "platform", "oem", model.PoolID, true, 0); err != nil {
		t.Fatal(err)
	}
	staleRevision, err := store.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetPoolListing(ctx, "oem", model.PoolID, true, 0); err != nil {
		t.Fatal(err)
	}
	official := OfficialModelPrice{ModelID: model.ID, ModelVersion: model.Version, Provider: "openai", OfficialModel: "gpt-test",
		FactorNumerator: "100", FactorDenominator: "1", Rule: PriceRule{Mode: "manual", Components: []ComponentRate{
			{Key: "input", Unit: "token", Per: "1", Rate: "2"},
			{Key: "cache", Unit: "token", Per: "1", Rate: "0"},
			{Key: "output", Unit: "token", Per: "1", Rate: "1"},
		}, ContextTiers: []ContextPriceTier{{AboveInputTokens: 1, Rates: map[string]string{"input": "3"}}}}}
	for _, prices := range [][]OfficialModelPrice{nil, {official}} {
		if err := controller.RefreshOfficialModelPrices(ctx, "platform", staleRevision, prices); !errors.Is(err, ErrCatalogVersion) {
			t.Fatalf("the official projection confirmed a stale catalog revision: %v", err)
		}
	}
	retail := poolPriceScope("platform", "")
	dist := poolPriceScope("platform", "oem")
	oem := poolPriceScope("oem", "")
	if _, err := (PriceResolver{Source: store}).Resolve(ctx, retail, model.ID, *now); !errors.Is(err, ErrPriceUnavailable) {
		t.Fatalf("an official price was published from stale bindings: %v", err)
	}
	refresh := func(price OfficialModelPrice) {
		t.Helper()
		revision, err := store.Revision(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := controller.RefreshOfficialModelPrices(ctx, "platform", revision, []OfficialModelPrice{price}); err != nil {
			t.Fatal(err)
		}
	}
	refresh(official)
	resolve := func(scope PriceScope, at time.Time) ResolvedPrice {
		t.Helper()
		price, err := (PriceResolver{Source: store}).Resolve(ctx, scope, model.ID, at)
		if err != nil {
			t.Fatal(err)
		}
		return price
	}
	assertCharge := func(price ResolvedPrice, want int64) {
		t.Helper()
		amount, err := price.ChargeUsage(nil, map[string]string{"input": "2", "cache": "0", "output": "1"}, modelruntime.Usage{InputTokens: "2"})
		if err != nil || amount.Cmp(big.NewRat(want, 1)) != 0 {
			t.Fatalf("charge=%v, want %d, error=%v", amount, want, err)
		}
	}
	accepted := resolve(oem, *now)
	assertCharge(accepted, 700)
	targets := []PoolPriceTarget{{Multiplier: "1.5"}, {BuyerID: "oem", Multiplier: "2"}}
	if _, _, err := controller.PublishPoolPricing(ctx, "platform", model.PoolID, 0, targets, time.Time{}); !errors.Is(err, ErrEffectiveTimeRequired) {
		t.Fatalf("retail and supply changed without a date: %v", err)
	}
	effective := now.Add(time.Minute)
	if _, changed, err := controller.PublishPoolPricing(ctx, "platform", model.PoolID, 0, targets, effective); err != nil || !changed {
		t.Fatalf("publishing both target prices: changed=%v, error=%v", changed, err)
	}
	if _, changed, err := controller.PublishPoolPricing(ctx, "oem", model.PoolID, 0, []PoolPriceTarget{{Multiplier: "3"}}, effective); err != nil || !changed {
		t.Fatalf("publishing the real procurement multiplier: changed=%v, error=%v", changed, err)
	}
	assertCharge(resolve(retail, effective), 1050)
	assertCharge(resolve(dist, effective), 1400)
	assertCharge(resolve(oem, effective), 4200)
	var frozen ResolvedPrice
	raw, _ := json.Marshal(accepted)
	if err := json.Unmarshal(raw, &frozen); err != nil {
		t.Fatal(err)
	}
	assertCharge(frozen, 700)

	revision, err := store.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, changed, err := controller.PublishPoolPricing(ctx, "platform", model.PoolID, 1, targets, effective); err != nil || changed {
		t.Fatalf("an identical pool update was written: changed=%v, error=%v", changed, err)
	}
	official.SourceVersion = "unrelated-feed-metadata"
	refresh(official)
	if after, err := store.Revision(ctx); err != nil || after != revision {
		t.Fatalf("no-op changes advanced catalog version: %d to %d, error=%v", revision, after, err)
	}

	manual := combinedRateBook("exception", "input", "10", effective.Add(time.Minute))
	manual.Scope = retail
	manual.Rule.Components = append(manual.Rule.Components, ComponentRate{Key: "cache", Unit: "token", Per: "1000000", Rate: "0"})
	if _, err := controller.SchedulePrice(ctx, "platform", manual, ""); err != nil {
		t.Fatal(err)
	}
	promotion := manual
	promotion.ID, promotion.Layer, promotion.EffectiveAt = "promotion", "promotion", effective.Add(2*time.Minute)
	promotionEnd := effective.Add(4 * time.Minute)
	promotion.EndsAt = &promotionEnd
	if _, err := controller.SchedulePrice(ctx, "platform", promotion, ""); err != nil {
		t.Fatal(err)
	}
	clearAt := effective.Add(3 * time.Minute)
	if _, changed, err := controller.InheritPoolPricing(ctx, "platform", model.ID, model.Version, []string{""}, clearAt); err != nil || !changed {
		t.Fatalf("restoring inherited price: changed=%v, error=%v", changed, err)
	}
	if price := resolve(retail, clearAt); price.Lineage[0].VersionID != promotion.ID {
		t.Fatalf("clearing a regular exception cut the promotion short: %+v", price.Lineage)
	}
	assertCharge(resolve(retail, promotionEnd), 1050)
	*now = promotionEnd.Add(time.Minute)
	missing := official
	missing.Rule.Components = missing.Rule.Components[:1]
	refresh(missing)
	assertCharge(resolve(retail, *now), 1050)
	official.Rule.ContextTiers[0].Rates["input"] = "4"
	refresh(official)
	assertCharge(resolve(retail, *now), 1050)
	assertCharge(resolve(retail, now.Add(5*time.Minute)), 1350)
	if _, err := controller.Run(ctx, 100); err != nil {
		t.Fatal(err)
	}
	var notices int64
	if err := store.DB.Table("test_catalog_announcements").Where("operator_id=?", "oem").Count(&notices).Error; err != nil || notices == 0 {
		t.Fatalf("downstream customer/procurement changes did not reach existing notices: %d, %v", notices, err)
	}
}

func TestPostgresPoolMultipliersKeepIndependentRevisions(t *testing.T) {
	store := newCommerceTestStore(t)
	ctx := t.Context()
	controller, now, _ := testController(t, store, "platform")
	first, err := store.SaveModelPool(ctx, "platform", ModelPool{Name: "First"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.SaveModelPool(ctx, "platform", ModelPool{Name: "Second"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	effective := now.Add(time.Minute)
	for _, pool := range []ModelPool{first, second} {
		if _, changed, err := controller.PublishPoolPricing(ctx, "platform", pool.ID, 0, []PoolPriceTarget{{Multiplier: "2"}}, effective); err != nil || !changed {
			t.Fatalf("same activation time in independent books: changed=%v, error=%v", changed, err)
		}
	}
	states, err := store.PoolPriceStates(ctx, "platform", []string{first.ID, second.ID}, effective)
	if err != nil || len(states) != 2 {
		t.Fatal(states, err)
	}
	for _, state := range states {
		if state.Version != 1 || state.Current[poolPriceScope("platform", "").Key()].Rule.Multiplier != "2" {
			t.Fatal(state)
		}
	}
}

func TestPostgresOfficialPriceExpansionRespectsExistingRates(t *testing.T) {
	for _, tc := range []struct {
		name, chatRate string
		wait           time.Duration
		wantNotices    int64
	}{
		{name: "only fills missing prices", chatRate: "2"},
		{name: "also changes an existing rate", chatRate: "3", wait: 5 * time.Minute, wantNotices: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, controller, now, initial := officialPriceWithNewUnpricedRoute(t)
			ctx := t.Context()
			expanded := initial
			expanded.Rule.Components = append(slices.Clone(initial.Rule.Components), ComponentRate{Key: "output_text_tokens", Unit: "token", Per: "1", Rate: "1"})
			expanded.Rule.Components[0].Rate = tc.chatRate
			refreshOfficialPrice(t, controller, expanded)
			scope := poolPriceScope("platform", "")
			assertRates := func(at time.Time, chatRate string, responsesPriced bool) {
				t.Helper()
				price, err := (PriceResolver{Source: store}).Resolve(ctx, scope, initial.ModelID, at)
				if err != nil {
					t.Fatal(err)
				}
				input, _ := price.matchingRate("input")
				_, newRate := price.matchingRate("output_text_tokens")
				if input.Rate != chatRate || responsesPriced != newRate {
					t.Fatalf("at %s: input price %q, new capability priced %v", at, input.Rate, newRate)
				}
			}
			if tc.wait > 0 {
				assertRates(now.Add(tc.wait-time.Microsecond), "2", false)
			}
			assertRates(now.Add(tc.wait), tc.chatRate, true)
			if _, err := controller.Run(ctx, 100); err != nil {
				t.Fatal(err)
			}
			var notices int64
			if err := store.DB.Table("test_catalog_announcements").Count(&notices).Error; err != nil || notices != tc.wantNotices {
				t.Fatalf("delivered %d notices, want %d: %v", notices, tc.wantNotices, err)
			}
		})
	}
}

func TestPostgresRestorePoolPricePreservesPricedRouteOperations(t *testing.T) {
	for _, tc := range []struct {
		name            string
		pricesResponses bool
	}{
		{name: "same priced operations"},
		{name: "would lose Responses prices", pricesResponses: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, controller, now, official := officialPriceWithNewUnpricedRoute(t)
			ctx := t.Context()
			scope := poolPriceScope("platform", "")
			manual := PriceVersion{ID: "override", ModelID: official.ModelID, Scope: scope, Layer: "regular", EffectiveAt: *now, Rule: official.Rule}
			manual.Rule.Components = slices.Clone(official.Rule.Components)
			manual.Rule.Components[0].Rate = "4"
			if tc.pricesResponses {
				manual.Rule.Components = append(manual.Rule.Components, ComponentRate{Key: "output_text_tokens", Unit: "token", Per: "1", Rate: "1"})
			}
			if _, err := controller.SchedulePrice(ctx, "platform", manual, ""); err != nil {
				t.Fatal(err)
			}
			model, err := store.PublicModel(ctx, official.ModelID)
			if err != nil {
				t.Fatal(err)
			}
			effective := now.Add(time.Minute)
			_, changed, err := controller.InheritPoolPricing(ctx, "platform", model.ID, model.Version, []string{""}, effective)
			wantRate := "2"
			if tc.pricesResponses {
				if changed || !errors.Is(err, ErrPriceUnavailable) {
					t.Fatalf("lost a previously priced operation: changed=%v, error=%v", changed, err)
				}
				wantRate = "4"
			} else if !changed || err != nil {
				t.Fatalf("could not restore the shared price for the same operations: changed=%v, error=%v", changed, err)
			}
			price, err := (PriceResolver{Source: store}).Resolve(ctx, scope, model.ID, effective)
			if err != nil {
				t.Fatal(err)
			}
			input, _ := price.matchingRate("input")
			if input.Rate != wantRate {
				t.Fatalf("effective input rate was %s, want %s", input.Rate, wantRate)
			}
		})
	}
}

func officialPriceWithNewUnpricedRoute(t *testing.T) (CommerceCatalog, ChangeController, *time.Time, OfficialModelPrice) {
	t.Helper()
	store := newCommerceTestStore(t)
	ctx := t.Context()
	controller, now, _ := testController(t, store, "platform")
	*now = now.Truncate(time.Microsecond)
	responses := modelruntime.DefaultBilling(modelruntime.Responses)
	responses.Output = []modelruntime.BillingItem{{Modality: "text", Template: "tokens"}}
	model := PublicModel{ID: "model", Billing: map[modelruntime.Operation]modelruntime.BillingProfile{modelruntime.Responses: responses}}
	if err := store.SavePublicModel(ctx, "platform", model, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SaveCredential(ctx, "platform", "credential", "provider", "Catalog test", "synthetic-key", true, 0); err != nil {
		t.Fatal(err)
	}
	for _, op := range []modelruntime.Operation{modelruntime.Chat, modelruntime.Responses} {
		supplier := SupplierModel{ID: string(op), CredentialID: "credential", Provider: "openai", Model: "vendor-" + string(op),
			Enabled: true, Capabilities: []modelruntime.Capability{{Operation: op}}}
		if err := store.SaveSupplierModel(ctx, "platform", supplier, 0); err != nil {
			t.Fatal(err)
		}
	}
	routes := RouteConfiguration{PublicModelID: model.ID, Bindings: []RouteBinding{{SupplierModelID: string(modelruntime.Chat), Enabled: true}}}
	if err := store.SaveRouteConfiguration(ctx, "platform", routes, 0); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPublicModelEnabled(ctx, "platform", model.ID, true, 1); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPoolListing(ctx, "platform", DefaultModelPoolID, true, 0); err != nil {
		t.Fatal(err)
	}
	initial := OfficialModelPrice{ModelID: model.ID, Provider: "openai", OfficialModel: "gpt-test",
		FactorNumerator: "1", FactorDenominator: "1", Rule: PriceRule{Mode: "manual", Components: []ComponentRate{
			{Key: "input", Unit: "token", Per: "1", Rate: "2"},
			{Key: "cache", Unit: "token", Per: "1", Rate: "0"},
			{Key: "output", Unit: "token", Per: "1", Rate: "1"},
		}}}
	refreshOfficialPrice(t, controller, initial)
	routes.Bindings = append(routes.Bindings, RouteBinding{SupplierModelID: string(modelruntime.Responses), Enabled: true})
	if err := store.SaveRouteConfiguration(ctx, "platform", routes, 1); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(time.Minute)
	return store, controller, now, initial
}

func refreshOfficialPrice(t *testing.T, controller ChangeController, price OfficialModelPrice) {
	t.Helper()
	ctx := t.Context()
	model, err := controller.Catalog.PublicModel(ctx, price.ModelID)
	if err != nil {
		t.Fatal(err)
	}
	price.ModelVersion = model.Version
	revision, err := controller.Catalog.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = controller.RefreshOfficialModelPrices(ctx, "platform", revision, []OfficialModelPrice{price}); err != nil {
		t.Fatal(err)
	}
}
