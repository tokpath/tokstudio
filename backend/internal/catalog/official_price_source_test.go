package catalog

import (
	"slices"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestOfficialDirectoryCoveragePreservesSeparatelyBilledMeters(t *testing.T) {
	model := PublicModel{
		Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}},
		Billing: map[modelruntime.Operation]modelruntime.BillingProfile{modelruntime.Chat: {
			Input: []modelruntime.BillingItem{
				{Modality: "text", Template: "tokens", CacheWrite: []string{"5m", "1h"}},
				{Modality: "image", Template: "tokens"},
			},
			Output: []modelruntime.BillingItem{{Modality: "all", Template: "tokens"}},
		}},
	}
	verified := OfficialModelPrice{DirectoryBaselineFingerprint: "stale-quote", Rule: PriceRule{
		ContextTiers: []ContextPriceTier{
			{AboveInputTokens: 200_000, Rates: map[string]string{"input_text_tokens": "5"}},
			{AboveInputTokens: 400_000, Rates: map[string]string{}},
		},
	}}
	for _, meter := range model.BillingComponents() {
		verified.Rule.Components = append(verified.Rule.Components, ComponentRate{Key: meter.Key, Unit: meter.Unit, Per: meter.Per, Rate: "2"})
	}
	for _, test := range []struct {
		name   string
		change func(*OfficialDirectoryRates)
		covers bool
	}{
		{"complete terms", func(*OfficialDirectoryRates) {}, true},
		{"known stale quote", func(source *OfficialDirectoryRates) { source.Fingerprint = "stale-quote" }, false},
		{"omitted image input", func(source *OfficialDirectoryRates) { delete(source.Base, "input_image_tokens") }, false},
		{"omitted one-hour cache writes", func(source *OfficialDirectoryRates) { delete(source.Base, "cache_write_text_1h") }, false},
		{"other meter at the same threshold", func(source *OfficialDirectoryRates) {
			source.Tiers[200_000] = map[string]bool{"output": true}
		}, false},
		{"omitted base rate reset", func(source *OfficialDirectoryRates) { delete(source.Tiers, 400_000) }, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := OfficialDirectoryRates{Fingerprint: "updated-quote", Base: map[string]bool{},
				Tiers: map[int64]map[string]bool{200_000: {"input_text_tokens": true}, 400_000: {}}}
			for _, rate := range verified.Rule.Components {
				source.Base[rate.Key] = true
			}
			test.change(&source)
			if got := source.coversVerifiedPrice(model, verified); got != test.covers {
				t.Fatalf("coverage=%t, want %t for billing components %+v", got, test.covers, verified.Rule.Components)
			}
		})
	}
}

func TestPostgresIdenticalOfficialPricesRecordVerificationWithoutRescheduling(t *testing.T) {
	for _, test := range []struct {
		name      string
		scheduled bool
	}{
		{name: "verify the current rate before an announced change"},
		{name: "verify the announced rate without bringing it forward", scheduled: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := newCommerceTestStore(t)
			seedCommerceModel(t, store)
			controller, now, _ := testController(t, store, "platform")
			*now = now.Truncate(time.Microsecond)
			initial := OfficialModelPrice{ModelID: "model", Provider: "alibaba", OfficialModel: "qwen-fixture", Currency: "USD",
				SourceVersion: "directory-current", FactorNumerator: "1", FactorDenominator: "1", Rule: PriceRule{
					Mode: "manual", Components: []ComponentRate{
						{Key: "input", Unit: "token", Per: "1000000", Rate: "2"},
						{Key: "cache", Unit: "token", Per: "1000000", Rate: "0"},
						{Key: "output", Unit: "token", Per: "1000000", Rate: "3"},
					},
				}}
			refreshOfficialPrice(t, controller, initial)
			futureAt := now.Add(5 * time.Minute)
			future := initial
			future.SourceVersion = "directory-announced"
			future.Rule.Components = slices.Clone(initial.Rule.Components)
			future.Rule.Components[0].Rate = "4"
			refreshOfficialPrice(t, controller, future)
			controller.Audience = nil // A rate change would need a notice audience.

			verified := initial
			if test.scheduled {
				verified = future
			}
			verified.Provider, verified.Currency = "alibaba-cn", "CNY"
			verified.SourceVersion = VerifiedFirstPartyPricePrefix + "equal-rates-fixture"
			verified.SourceURL = "https://provider.example.test/pricing"
			verified.DirectoryBaselineFingerprint = "first-observed-directory-quote"

			assertCount := func(want int64) {
				t.Helper()
				var count int64
				if err := store.DB.Table("tokenhub_official_model_prices").Where("public_model_id=?", initial.ModelID).Count(&count).Error; err != nil || count != want {
					t.Fatalf("snapshot count = %d, want %d, error %v", count, want, err)
				}
			}
			assertVerification := func(want string) {
				t.Helper()
				price, err := store.verifiedOfficialPrice(t.Context(), verified, futureAt.Add(time.Millisecond))
				if err != nil || !price.isVerifiedOffer(verified) || price.DirectoryBaselineFingerprint != want || price.Currency != "CNY" {
					t.Fatalf("verification missing: %+v, error %v", price, err)
				}
				if test.scheduled && price.EffectiveAt.Before(futureAt) || !test.scheduled && !price.EffectiveAt.Before(futureAt) {
					t.Fatalf("verification changed the price schedule: %s, original change at %s", price.EffectiveAt, futureAt)
				}
			}
			assertCount(2)
			refreshOfficialPrice(t, controller, verified)
			assertCount(3)
			assertVerification(verified.DirectoryBaselineFingerprint)
			revision, err := store.Revision(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			refreshOfficialPrice(t, controller, verified)
			assertCount(3)
			if after, err := store.Revision(t.Context()); err != nil || after != revision {
				t.Fatalf("replaying verification advanced revision: %d to %d, error %v", revision, after, err)
			}
			verified.DirectoryBaselineFingerprint = "updated-observed-directory-quote"
			refreshOfficialPrice(t, controller, verified)
			assertCount(4)
			assertVerification(verified.DirectoryBaselineFingerprint)
			for _, usage := range []struct {
				at   time.Time
				rate string
			}{{*now, "2"}, {futureAt.Add(-time.Microsecond), "2"}, {futureAt, "4"}, {futureAt.Add(time.Millisecond), "4"}} {
				price, err := store.officialModelPrice(t.Context(), initial.ModelID, usage.at, "")
				if err != nil || len(price.Rule.Components) == 0 || price.Rule.Components[0].Rate != usage.rate {
					t.Fatalf("rate at %s: %+v, want %s, error %v", usage.at, price.Rule, usage.rate, err)
				}
			}
		})
	}
}
