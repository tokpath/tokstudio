package portal

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
)

func TestOnboardingOfficialShortTierAndExactConversion(t *testing.T) {
	ref := modelpricing.DirectoryModel{Pricing: modelpricing.DirectoryPricing{Currency: "USD",
		Base:  map[string]ledger.Decimal{"input": ledger.MustDecimal("1.237"), "output": ledger.FromInt64(5), "cache_read": ledger.Zero()},
		Tiers: []modelpricing.DirectoryPriceTier{{AboveInputTokens: 200000, Rates: map[string]ledger.Decimal{"input": ledger.FromInt64(7)}}},
	}}
	input := modelruntime.BillingComponent{Key: "input", Unit: "token", Per: "1000000"}
	cache := modelruntime.BillingComponent{Key: "cache", Unit: "token", Per: "1000000"}
	value, key, ok := onboardingOfficialRate(&ref, input)
	if !ok || key != "input" || value.String() != "1.237" {
		t.Fatalf("short tier is not the proposed baseline: %s %s %v", value, key, ok)
	}
	converted, ok := onboardingATG(value, ledger.MustDecimal("7.01"), ledger.MustDecimal("2.5"), "0.75")
	if !ok || converted != "16.25881875" {
		t.Fatalf("invalid exact conversion: %s %v", converted, ok)
	}
	if value, key, ok = onboardingOfficialRate(&ref, cache); !ok || key != "cache_read" || !value.IsZero() {
		t.Fatalf("explicit zero cache cost was lost: %s %s %v", value, key, ok)
	}
	delete(ref.Pricing.Base, "cache_read")
	if value, key, ok = onboardingOfficialRate(&ref, cache); !ok || key != "input" || value.String() != "1.237" {
		t.Fatalf("absent cache price should use the base input: %s %s %v", value, key, ok)
	}
}

func TestPostgresOnboardingPublishesReadyRowsAndReusesReviewedFX(t *testing.T) {
	f := setupPortalMonetary(t, false)
	ctx := t.Context()
	a := f.a
	operator, owner := a.Installation.OperatorID, a.Installation.OwnerStaffID
	const live, unknown = "fixture-onboarding-chat", "fixture-unknown-route"
	conn, ids := stageOnboardingDirectory(t, f, "https://api.openai.com/v1", live, unknown)
	for _, statement := range []string{
		"UPDATE ledger_monetary_settings SET currency='CNY',atg_per_unit=2,effective_at=clock_timestamp()-interval '1 minute' WHERE id='platform'",
		"INSERT INTO payments_fx_rates(base_currency,quote_currency,rate,rate_date,fetched_at,attempted_at) VALUES('USD','CNY',7,(now() AT TIME ZONE 'UTC')::date,now(),now())",
		"UPDATE model_directory_settings SET version='synthetic-catalog-1',snapshot_at=now() WHERE id='platform'",
	} {
		if err := a.DB.Exec(statement).Error; err != nil {
			t.Fatal(err)
		}
	}
	ref := modelpricing.DirectoryModel{
		Provider: "openai", ID: live, Name: "Chat Fixture", InputModalities: []string{"text"}, OutputModalities: []string{"text"},
		Source: "models.dev", SourceURL: "https://models.dev",
		Pricing: modelpricing.DirectoryPricing{Currency: "USD", Base: map[string]ledger.Decimal{"input": ledger.FromInt64(2), "output": ledger.FromInt64(5)},
			Tiers: []modelpricing.DirectoryPriceTier{
				{AboveInputTokens: 200000, Rates: map[string]ledger.Decimal{"input": ledger.FromInt64(4)}},
				{AboveInputTokens: 400000, Rates: map[string]ledger.Decimal{"output": ledger.Zero()}},
			}},
	}
	raw, err := json.Marshal(ref)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.DB.Exec("INSERT INTO model_directory_rows(provider,model_id,definition,search_text) VALUES(?,?,?::jsonb,?)", "openai", live, string(raw), live).Error; err != nil {
		t.Fatal(err)
	}
	child, err := a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: owner, ParentOperatorID: operator, Kind: organization.Channel, Name: "Onboarding child", LegalName: "Synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + operator + "/onboarding"
	yes := true
	in := onboardingPreviewInput{ConnectionID: conn.ID,
		Defaults: onboardingDefaults{RetailMultiplier: "0.75", List: &yes, Targets: []onboardingTargetInput{{OperatorID: child.Operator.ID, Multiplier: "0.5"}}},
		Rows:     []onboardingRowInput{{ModelID: ids[live]}, {ModelID: ids[unknown]}},
	}
	status, out, _ := f.call(t, http.MethodPost, base+"/preview", in, "")
	mustOK(t, status, out)
	preview := decodeOnboardingResult[onboardingPreviewResult](t, out)
	if len(preview.Rows) != 2 || preview.Rows[0].Status != "ready" || preview.Rows[1].Status == "ready" ||
		preview.FXQuote == nil || preview.FXQuote.Rate.String() != "7" || preview.Rows[0].CapabilityEvidence[modelruntime.Chat] != "supplier_and_official" {
		t.Fatalf("unexpected onboarding preview: %+v", preview)
	}
	rates := preview.Rows[0].Prices
	if len(rates) != 6 || rates[0].AmountATG != "21" || rates[0].SourcePrice != "2" ||
		rates[3].AmountATG != "14" || rates[3].BuyerID != child.Operator.ID || rates[0].Per != "1000000" {
		t.Fatalf("wrong retail or supply rates: %+v", rates)
	}
	if len(rates[0].ContextRates) != 2 || rates[0].ContextRates[0].AmountATG != "42" || rates[0].ContextRates[1].AmountATG != "21" || rates[3].ContextRates[0].AmountATG != "28" {
		t.Fatal("reviewed context prices did not use the retail and procurement multipliers", rates)
	}
	if _, err := a.Catalog.PublicModel(ctx, live); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("preview touched the live catalog", err)
	}
	if err := a.DB.Exec("UPDATE payments_fx_rates SET rate=8 WHERE base_currency='USD' AND quote_currency='CNY'").Error; err != nil {
		t.Fatal(err)
	}
	input := onboardingPublishInput{PreviewID: preview.ID}
	status, out, _ = f.call(t, http.MethodPost, base+"/publish", input, "")
	mustOK(t, status, out)
	published := decodeOnboardingResult[onboardingPublishResult](t, out)
	if len(published.Rows) != 2 || published.Rows[0].Status != "published" || published.Rows[1].Status != "skipped" {
		t.Fatalf("mixed publication did not isolate rows: %+v", published)
	}
	first := published.Rows[0]
	if first.Targets[0].Authorization != "authorized" || first.Targets[0].Listing != "unlisted" {
		t.Fatalf("child availability boundaries were not reflected: %+v", first.Targets[0])
	}
	books, err := a.pricingBooks(ctx, operator, []string{live}, time.Now().UTC())
	if err != nil || len(books) != 2 {
		t.Fatal("retail and supply price books", len(books), err)
	}
	for _, price := range books {
		want := "21"
		if price.Scope.Kind == "supply" {
			want = "14"
		}
		wantLong := "42"
		if price.Scope.Kind == "supply" {
			wantLong = "28"
		}
		tiers := price.Rule.ContextTiers
		if len(tiers) != 2 || tiers[0].AboveInputTokens != 200000 || tiers[0].Rates["input"] != wantLong || tiers[0].Rates["cache"] != wantLong || tiers[1].Rates["output"] != "0" {
			t.Fatal("published context schedule lost an override, cache fallback or explicit zero", tiers)
		}
		if _, overridden := tiers[1].Rates["input"]; overridden {
			t.Fatal("sparse second tier should use base input")
		}
		if price.Rule.Components[0].Rate != want {
			t.Fatal("published price differed from the reviewed quote", price.Rule.Components[0])
		}
	}
	status, out, _ = f.call(t, http.MethodGet, "/v1/operators/"+operator+"/pricing?q="+live, nil, "")
	mustOK(t, status, out)
	workspace := out["items"].([]any)[0].(map[string]any)["values"].(map[string]any)
	projection := decodeOnboardingResult[modelpricing.DirectoryPricing](t, workspace["reference_context_prices"].(map[string]any))
	if len(projection.Tiers) != 2 || projection.Base["input"].String() != "2" || projection.Tiers[0].Rates["cache"].String() != "4" || projection.Tiers[1].Rates["output"].String() != "0" {
		t.Fatal("wrong official context reference in standard pricing workspace", projection)
	}
	var childListings int64
	if err := a.DB.Table("tokenhub_model_listings").Where("operator_id=? AND public_model_id=?", child.Operator.ID, live).Count(&childListings).Error; err != nil || childListings != 0 {
		t.Fatal("child listing mutated", childListings, err)
	}
	if _, err := a.Catalog.PublicModel(ctx, unknown); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatal("skipped row touched the live catalog", err)
	}
	status, out, _ = f.call(t, http.MethodPost, base+"/publish", input, "")
	mustOK(t, status, out)
	retry := decodeOnboardingResult[onboardingPublishResult](t, out)
	if retry.Rows[0].RouteID == "" || retry.Rows[0].RouteID != first.RouteID || !retry.Rows[0].EffectiveAt.Equal(*first.EffectiveAt) {
		t.Fatalf("retry did not replay existing publication: %+v", retry.Rows[0])
	}
	a.deleteTemporary(ctx, onboardingPreviewKey(a, operator, owner, preview.ID))
	status, out, _ = f.call(t, http.MethodPost, base+"/publish", onboardingPublishInput{PreviewID: preview.ID, ModelIDs: []string{ids[live]}}, "")
	mustOK(t, status, out)
	retry = decodeOnboardingResult[onboardingPublishResult](t, out)
	if len(retry.Rows) != 1 || retry.Rows[0].RouteID != first.RouteID {
		t.Fatalf("committed row receipt is missing after preview expiry: %+v", retry.Rows)
	}

	// A second connection can explicitly attach to the existing public model
	// while retaining its identity, ordering, strategy and scheduled pricing.
	if err := a.DB.Exec("UPDATE payments_fx_rates SET rate=7 WHERE base_currency='USD' AND quote_currency='CNY'").Error; err != nil {
		t.Fatal(err)
	}
	if err := a.Catalog.SaveRoutingPolicy(ctx, operator, catalog.RoutingPolicy{ModelID: live, Strategy: "lowest_latency"}, 0); err != nil {
		t.Fatal(err)
	}
	next, nextIDs := stageOnboardingDirectory(t, f, "http://127.0.0.1:18744/v1", live)
	in.ConnectionID = next.ID
	in.Rows = []onboardingRowInput{{ModelID: nextIDs[live]}}
	in.Audit = true
	status, out, _ = f.call(t, http.MethodPost, base+"/preview", in, "")
	mustOK(t, status, out)
	existing := decodeOnboardingResult[onboardingPreviewResult](t, out)
	if existing.Rows[0].Status != "can_complete" || existing.Rows[0].Existing.RoutingStrategy != "lowest_latency" || existing.ID != "" {
		t.Fatalf("existing row defaulted to writes: %+v", existing.Rows[0])
	}
	in.Audit = false
	status, out, _ = f.call(t, http.MethodPost, base+"/preview", in, "")
	mustOK(t, status, out)
	existing = decodeOnboardingResult[onboardingPreviewResult](t, out)
	if existing.Rows[0].Status != "ready" || existing.Rows[0].CapabilityEvidence[modelruntime.Chat] != "catalog_suggestion" {
		t.Fatalf("uniquely matched model on a custom connector was blocked: %+v", existing.Rows[0])
	}
	status, out, _ = f.call(t, http.MethodPost, base+"/publish", onboardingPublishInput{PreviewID: existing.ID}, "")
	mustOK(t, status, out)
	appendResult := decodeOnboardingResult[onboardingPublishResult](t, out)
	if appendResult.Rows[0].Status != "published" {
		t.Fatalf("append failed: %+v", appendResult.Rows[0])
	}
	routes, err := a.Catalog.AdminUpstreams(ctx, operator, live)
	if err != nil || len(routes) != 2 || routes[0].ID != first.RouteID || routes[0].Version != 1 || routes[1].Priority <= routes[0].Priority {
		t.Fatalf("append modified previously configured route: %+v %v", routes, err)
	}
	if slices.ContainsFunc(routes[1].Capabilities, func(capability modelruntime.Capability) bool { return capability.Streaming }) {
		t.Fatal("the conservative catalog suggestion inferred streaming")
	}
	policy, err := a.Catalog.RoutingPolicy(ctx, live)
	if err != nil || policy.Strategy != "lowest_latency" || policy.Version != 1 {
		t.Fatalf("append modified routing strategy: %+v %v", policy, err)
	}
	rows, err := a.Catalog.SupplierConnectionModels(ctx, operator, next.ID)
	if err != nil || !slices.ContainsFunc(rows, func(row catalog.SupplierConnectionModel) bool {
		return row.ID == nextIDs[live] && row.PublicModelID == live && row.ReferenceProvider == "openai" && row.ReferenceModel == live
	}) {
		t.Fatalf("reviewed alias was not retained: %+v %v", rows, err)
	}

	effective := time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	in.Rows[0].UpdateExisting, in.Rows[0].RetailMultiplier = true, "1.2"
	in.Defaults.EffectiveAt = effective
	status, out, _ = f.call(t, http.MethodPost, base+"/preview", in, "")
	mustOK(t, status, out)
	preview = decodeOnboardingResult[onboardingPreviewResult](t, out)
	if preview.Rows[0].Status != "ready" || preview.Rows[0].Prices[0].PreviousATG != "21" || preview.Rows[0].Prices[0].AmountATG != "33.6" {
		t.Fatalf("existing price edit was not proposed: %+v", preview.Rows[0])
	}
	status, out, _ = f.call(t, http.MethodPost, base+"/publish", onboardingPublishInput{PreviewID: preview.ID}, "")
	mustOK(t, status, out)
	repriced := decodeOnboardingResult[onboardingPublishResult](t, out)
	if repriced.Rows[0].Status != "scheduled" {
		t.Fatalf("existing model reprice was not scheduled: %+v", repriced.Rows[0])
	}
	retailScope := catalog.PriceScope{Kind: "retail", SellerID: operator}
	for _, want := range []struct {
		at   time.Time
		rate string
	}{{effective.Add(-time.Second), "21"}, {effective, "33.6"}} {
		price, err := (catalog.PriceResolver{Source: a.Catalog}).Resolve(ctx, retailScope, live, want.at)
		if err != nil || len(price.Components) == 0 || price.Components[0].Rate != want.rate {
			t.Fatalf("retail rate at %s = %+v, want %s (%v)", want.at, price, want.rate, err)
		}
		automatic, err := onboardingPriceOrigins(a.DB, price.Lineage[0].VersionID)
		if err != nil || !slices.Contains(automatic, "input") {
			t.Fatalf("scheduled pricing origin unavailable: %v %v", automatic, err)
		}
	}

	const stale, scheduled = "fixture-onboarding-stale", "fixture-onboarding-scheduled"
	third, thirdIDs := stageOnboardingDirectory(t, f, "http://127.0.0.1:18745/v1", stale, scheduled)
	in.ConnectionID = third.ID
	in.Defaults.EffectiveAt = time.Now().UTC().Truncate(time.Microsecond).Add(time.Hour)
	in.Rows = []onboardingRowInput{{ModelID: thirdIDs[stale], ReferenceProvider: "openai", ReferenceModel: live}, {ModelID: thirdIDs[scheduled], ReferenceProvider: "openai", ReferenceModel: live}}
	status, out, _ = f.call(t, http.MethodPost, base+"/preview", in, "")
	mustOK(t, status, out)
	preview = decodeOnboardingResult[onboardingPreviewResult](t, out)
	if preview.Rows[0].Status != "ready" || preview.Rows[1].Status != "ready" {
		t.Fatalf("expected two ready rows: %+v", preview.Rows)
	}
	third, err = a.Catalog.SupplierConnection(ctx, operator, third.ID)
	if err != nil {
		t.Fatal(err)
	}
	rows, err = a.Catalog.SupplierConnectionModels(ctx, operator, third.ID)
	if err != nil {
		t.Fatal(err)
	}
	staleRow := selectOnboardingModel(rows, thirdIDs[stale])
	if staleRow == nil {
		t.Fatal("missing supplier model", stale)
	}
	_, err = a.Catalog.RecordSupplierConnectionVerification(ctx, operator, third, *staleRow, catalog.SupplierConnectionVerification{
		Operation: modelruntime.Chat, Status: "failed", Code: "invalid_model", CheckedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	status, out, _ = f.call(t, http.MethodPost, base+"/publish", onboardingPublishInput{PreviewID: preview.ID}, "")
	mustOK(t, status, out)
	published = decodeOnboardingResult[onboardingPublishResult](t, out)
	if published.Rows[0].Status != "conflict" || published.Rows[1].Status != "scheduled" || published.Rows[1].Targets[0].Authorization != "scheduled" {
		t.Fatalf("a changed row prevented another row from scheduling: %+v", published.Rows)
	}
	status, out, _ = f.call(t, http.MethodPost, base+"/preview", in, "")
	mustOK(t, status, out)
	preview = decodeOnboardingResult[onboardingPreviewResult](t, out)
	if preview.Rows[0].Status != "needs_review" || preview.Rows[0].CapabilityEvidence[modelruntime.Chat] != "probe_failed" {
		t.Fatalf("definitive failed connection verification was ignored: %+v", preview.Rows[0])
	}
}

func stageOnboardingDirectory(t *testing.T, f *testApp, endpoint string, modelIDs ...string) (catalog.SupplierConnection, map[string]string) {
	t.Helper()
	ctx := t.Context()
	op := f.a.Installation.OperatorID
	conn, err := f.a.Catalog.SaveSupplierConnection(ctx, op, catalog.SupplierConnectionInput{Name: "Synthetic connection", Adapter: "openai", BaseURL: endpoint, APIKey: "synthetic-key"})
	if err != nil {
		t.Fatal(err)
	}
	inputs := make([]catalog.SupplierConnectionModel, len(modelIDs))
	source := "supplier"
	if !standardOnboardingEndpoint(conn) {
		source = "inferred"
	}
	for i, id := range modelIDs {
		inputs[i] = catalog.SupplierConnectionModel{Model: id, SourceModel: id, Source: "directory", Adapter: "openai", CapabilitySource: source, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat, Streaming: true}}}
	}
	if err := f.a.Catalog.StoreSupplierConnectionDirectory(ctx, op, conn, inputs, "discovered"); err != nil {
		t.Fatal(err)
	}
	rows, err := f.a.Catalog.SupplierConnectionModels(ctx, op, conn.ID)
	if err != nil || len(rows) != len(modelIDs) {
		t.Fatal("supplier directory", rows, err)
	}
	ids := make(map[string]string, len(rows))
	for _, row := range rows {
		if _, err := uuid.Parse(row.ID); err != nil {
			t.Fatalf("supplier row ID %s: %v", row.ID, err)
		}
		ids[row.Model] = row.ID
	}
	return conn, ids
}

func decodeOnboardingResult[T any](t *testing.T, data map[string]any) T {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var result T
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestOnboardingContextRefreshPreservesManualSchedules(t *testing.T) {
	meter := func(key string) modelruntime.BillingComponent {
		return modelruntime.BillingComponent{Key: key, Per: "1000000", Unit: "token"}
	}
	ref := modelpricing.DirectoryModel{Source: "models.dev", Pricing: modelpricing.DirectoryPricing{Currency: "USD",
		Base:  map[string]ledger.Decimal{"input": ledger.FromInt64(2), "output": ledger.FromInt64(5)},
		Tiers: []modelpricing.DirectoryPriceTier{{AboveInputTokens: 200000, Rates: map[string]ledger.Decimal{"input": ledger.FromInt64(4), "output": ledger.FromInt64(9)}}}}}
	review := onboardingRowReview{PublicModelID: "test", Official: &ref}
	preview := onboardingPreviewResult{ReviewedAt: time.Now(), FXQuote: &payments.ReferenceFXQuote{BaseCurrency: "USD", Rate: ledger.FromInt64(1)}, Monetary: &ledger.MonetarySnapshot{AtgPerUnit: ledger.FromInt64(10)}}
	current := catalog.PriceVersion{Published: true, Layer: "regular", Rule: catalog.PriceRule{Mode: "manual",
		Components: []catalog.ComponentRate{{Key: "input", Per: "1000000", Unit: "token", Rate: "10"}, {Key: "output", Per: "1000", Unit: "token", Rate: "0.05"}},
		ContextTiers: []catalog.ContextPriceTier{
			{AboveInputTokens: 100000, Rates: map[string]string{"output": "0"}},
			{AboveInputTokens: 300000, Rates: map[string]string{"output": "0.075"}},
		}}}
	plan := planOnboardingBook(&review, preview, []modelruntime.BillingComponent{meter("input"), meter("output")}, onboardingBookInput{Multiplier: "1"}, onboardingBookState{Versions: []catalog.PriceVersion{current}, Automatic: []string{"input"}}, nil, true)
	if plan == nil || len(review.Issues) > 0 {
		t.Fatalf("cannot reprice mixed book: %+v", review)
	}
	tiers := plan.Price.Rule.ContextTiers
	if len(tiers) != 3 || tiers[0].Rates["output"] != "0" || tiers[1].Rates["input"] != "40" || tiers[1].Rates["output"] != "0" || tiers[2].Rates["input"] != "40" || tiers[2].Rates["output"] != "0.075" {
		t.Fatal("manual or automatic tier changed at the wrong threshold", tiers)
	}
	if review.Prices[1].ContextRates[2].AmountATG != "75" {
		t.Fatal("review didn't rescale manual price to displayed unit", review.Prices[1])
	}
}
