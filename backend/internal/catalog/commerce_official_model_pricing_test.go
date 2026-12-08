package catalog

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

func TestPostgresOfficialPriceAndCacheLifetimesActivateTogether(t *testing.T) {
	store := newCommerceTestStore(t)
	ctx, actor := t.Context(), "platform"
	model := multiCapabilityPricingModel(t, store, true)
	controller, now, _ := testController(t, store, actor)
	*now = now.Truncate(time.Microsecond)
	official := OfficialModelPrice{
		ID: "old-official", ModelID: model.ID, ModelVersion: model.Version, Provider: "example",
		OfficialModel: "exact-model", SourceVersion: VerifiedFirstPartyPricePrefix + "old",
		SourceURL: "https://example.test/pricing", Currency: "USD",
		FactorNumerator: "100", FactorDenominator: "1", EffectiveAt: now.Add(-time.Hour),
		Rule: PriceRule{Mode: "manual", Components: []ComponentRate{
			{Key: "input", Unit: "token", Per: "1000000", Rate: "1"},
			{Key: "cache", Unit: "token", Per: "1000000", Rate: "0.1"},
			{Key: "output", Unit: "token", Per: "1000000", Rate: "4"},
		}},
	}
	if err := store.insertOfficialModelPrice(ctx, official); err != nil {
		t.Fatal(err)
	}
	profile := modelruntime.DefaultBilling(modelruntime.Chat)
	profile.Input[0].CacheWrite = []string{"5m", "1h"}
	official.SourceVersion = VerifiedFirstPartyPricePrefix + "new"
	official.Rule.Components = append(official.Rule.Components,
		ComponentRate{Key: "cache_write_5m", Unit: "token", Per: "1000000", Rate: "1.25"},
		ComponentRate{Key: "cache_write_1h", Unit: "token", Per: "1000000", Rate: "2"},
	)
	effective := now.Add(time.Minute)
	change, err := controller.PublishOfficialModelPricing(ctx, actor, OfficialModelPricingPublication{
		ModelID: model.ID, ExpectedVersion: model.Version, EffectiveAt: effective, OfficialPrice: official,
		Billing: map[modelruntime.Operation]modelruntime.BillingProfile{modelruntime.Chat: profile, modelruntime.Responses: profile},
	})
	if err != nil || change.State != "announcing" || !change.PublishesOfficialModelPrice() {
		t.Fatalf("publication was not scheduled: %+v %v", change, err)
	}
	scope := poolPriceScope(actor, "")
	preview, err := store.ResolvePlannedOfficialModelPrice(ctx, change, scope)
	if _, ok := preview.matchingRate("cache_write_1h"); err != nil || !ok {
		t.Fatalf("projected terms did not include the planned TTL: %+v %v", preview, err)
	}
	checkLive := func(wantNew bool) {
		t.Helper()
		live, err := store.PublicModel(ctx, model.ID)
		if err != nil {
			t.Fatal(err)
		}
		terms, err := store.officialModelPrice(ctx, model.ID, *now, "")
		if err != nil {
			t.Fatal(err)
		}
		wantVersion, wantOffer := model.Version, VerifiedFirstPartyPricePrefix+"old"
		var wantLifetimes []string
		if wantNew {
			wantVersion, wantOffer = model.Version+1, official.SourceVersion
			wantLifetimes = profile.Input[0].CacheWrite
		}
		if terms.SourceVersion != wantOffer || live.Version != wantVersion || !live.Enabled ||
			!slices.Equal(live.Billing[modelruntime.Chat].Input[0].CacheWrite, wantLifetimes) ||
			!slices.Equal(live.Billing[modelruntime.Responses].Input[0].CacheWrite, wantLifetimes) {
			t.Fatalf("price and billing separated: live=%+v terms=%+v", live, terms)
		}
	}
	checkLive(false)
	directory := official
	directory.SourceVersion = "stale-directory"
	directory.Rule.Components = slices.Clone(official.Rule.Components[:3])
	directory.Rule.Components[0].Rate = "99"
	directory.Directory = &OfficialDirectoryRates{Base: map[string]bool{"input": true, "output": true, "cache": true}}
	revision, err := store.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := controller.RefreshOfficialModelPrices(ctx, actor, revision, []OfficialModelPrice{directory}); err != nil {
		t.Fatal(err)
	}
	if pending, err := store.hasFutureOfficialPrice(ctx, model.ID, *now); err != nil || pending {
		t.Fatalf("directory queued a stale price ahead of the template activation: %t %v", pending, err)
	}
	announced, err := controller.Run(ctx, 20)
	if err != nil || len(announced) != 1 || announced[0].State != "announced" {
		t.Fatalf("notice was not queued first: %+v %v", announced, err)
	}
	*now = effective
	coverage := controller.ValidateCoverage
	controller.ValidateCoverage = func(context.Context, *gorm.DB, PriceVersion) error { return ErrUnboundedCoverage }
	if _, err := controller.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	checkLive(false)
	controller.ValidateCoverage = coverage
	*now = now.Add(time.Second)
	if _, err := controller.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	checkLive(true)

	later := now.Add(10 * time.Minute)
	official.ModelVersion = model.Version + 1
	official.SourceVersion = VerifiedFirstPartyPricePrefix + "next"
	if err := store.mutate(ctx, func(tx CommerceCatalog) error {
		_, err := tx.stageVerifiedOfficialPrices(ctx, actor, []OfficialModelPrice{official}, *now, later)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	directory.ModelVersion = official.ModelVersion
	directory.Rule.Components = slices.Clone(official.Rule.Components)
	directory.Rule.Components[0].Rate = "99"
	directory.Directory.Base["cache_write_5m"], directory.Directory.Base["cache_write_1h"] = true, true
	revision, err = store.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := controller.RefreshOfficialModelPrices(ctx, actor, revision, []OfficialModelPrice{directory}); err != nil {
		t.Fatal(err)
	}
	before, err := store.officialModelPrice(ctx, model.ID, later.Add(-time.Microsecond), "")
	if err != nil || before.SourceVersion != VerifiedFirstPartyPricePrefix+"new" {
		t.Fatalf("directory interrupted the verified rate before activation: %+v %v", before, err)
	}
	active, err := store.officialModelPrice(ctx, model.ID, later, "")
	if err != nil || active.SourceVersion != official.SourceVersion {
		t.Fatalf("the scheduled verified rate did not activate: %+v %v", active, err)
	}
}
