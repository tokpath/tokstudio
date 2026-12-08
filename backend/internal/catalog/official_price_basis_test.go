package catalog

import (
	"slices"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPostgresDeepSeekDirectoryCannotReplaceVerifiedOffPeakPrices(t *testing.T) {
	store := newCommerceTestStore(t)
	controller, now, _ := testController(t, store, "platform")
	*now = now.Truncate(time.Microsecond)
	const verifiedVersion = VerifiedFirstPartyPricePrefix + "off-peak-fixture"
	const directoryVersion = "new-unclassified-directory-price"
	for _, item := range []struct{ callName, officialModel, sourceVersion string }{
		{"deepseek-flash", "deepseek-flash", verifiedVersion},
		{"deepseek-v4-flash", "deepseek-flash", verifiedVersion},
		{"deepseek-v4.1-flash", "deepseek-flash", verifiedVersion},
		{"deepseek-v4-pro", "deepseek-v4-pro", verifiedVersion},
		{"ordinary-flash", "deepseek-flash", "unverified-directory-price"},
		{"other-deepseek-model", "deepseek-other", VerifiedFirstPartyPricePrefix + "ordinary-fixture"},
	} {
		initial := officialPriceBasisFixture(t, store, item.callName, "deepseek", item.officialModel, "USD")
		initial.SourceVersion = item.sourceVersion
		initial.SourceURL = "https://api-docs.deepseek.com/quick_start/pricing/"
		refreshOfficialPrice(t, controller, initial)
		candidate := initial
		candidate.SourceVersion = directoryVersion
		candidate.Rule.Components = slices.Clone(initial.Rule.Components)
		candidate.Rule.Components[0].Rate = "2"
		candidate.Directory = &OfficialDirectoryRates{Fingerprint: "new-quote", Base: map[string]bool{"input": true, "cache": true, "output": true}}
		refreshOfficialPrice(t, controller, candidate)

		want, rate := directoryVersion, "2"
		if item.sourceVersion == verifiedVersion {
			want, rate = verifiedVersion, "1"
		}
		assertOfficialPriceBasis(t, store, initial.ModelID, now.Add(time.Hour), want, rate)
		if item.sourceVersion != verifiedVersion {
			continue
		}
		updated := initial
		updated.SourceVersion = VerifiedFirstPartyPricePrefix + "following-off-peak-fixture"
		updated.Rule = candidate.Rule
		refreshOfficialPrice(t, controller, updated)
		assertOfficialPriceBasis(t, store, initial.ModelID, *now, verifiedVersion, "1")
		assertOfficialPriceBasis(t, store, initial.ModelID, now.Add(time.Hour), updated.SourceVersion, "2")
	}
}

func TestPostgresQwenDirectoryRequiresSameTierAutomaticCachePrice(t *testing.T) {
	store := newCommerceTestStore(t)
	controller, now, _ := testController(t, store, "platform")
	*now = now.Truncate(time.Microsecond)
	const previousVersion = VerifiedFirstPartyPricePrefix + "automatic-cache-fixture"
	for _, name := range []string{"qwen3.5-plus", "qwen3.7-max"} {
		initial := officialPriceBasisFixture(t, store, name, "alibaba-cn", name, "CNY")
		initial.SourceVersion = previousVersion
		initial.SourceURL = "https://help.aliyun.com/zh/model-studio/model-pricing"
		if name == "qwen3.5-plus" {
			initial.Rule.ContextTiers = []ContextPriceTier{
				{AboveInputTokens: 128_000, Rates: map[string]string{"input": "2", "cache": "0.4"}},
				{AboveInputTokens: 256_000, Rates: map[string]string{"input": "4", "cache": "0.8"}},
			}
		}
		refreshOfficialPrice(t, controller, initial)
		candidate := initial
		candidate.Rule.Components = slices.Clone(initial.Rule.Components)
		candidate.Rule.Components[0].Rate = "2"
		candidate.Rule.Components[1].Rate = "0.2"
		candidate.Directory = &OfficialDirectoryRates{
			Fingerprint: "wrong-base-cached-rate", Base: map[string]bool{"input": true, "cache": true, "output": true},
			Tiers: map[int64]map[string]bool{128_000: {"input": true, "cache": true}, 256_000: {"input": true, "cache": true}},
		}
		candidate.SourceVersion = "wrong-base-cached-rate"
		refreshOfficialPrice(t, controller, candidate)
		assertOfficialPriceBasis(t, store, initial.ModelID, now.Add(time.Hour), previousVersion, "1")

		candidate.Rule.Components[1].Rate = "0.4"
		if name == "qwen3.5-plus" {
			candidate.SourceVersion = "wrong-long-context-cache-ratio"
			candidate.Directory.Fingerprint = candidate.SourceVersion
			candidate.Rule.ContextTiers = cloneContextPriceTiers(initial.Rule.ContextTiers)
			candidate.Rule.ContextTiers[1].Rates["cache"] = "0.7"
			refreshOfficialPrice(t, controller, candidate)
			assertOfficialPriceBasis(t, store, initial.ModelID, now.Add(time.Hour), previousVersion, "1")
			candidate.Rule.ContextTiers[1].Rates["cache"] = "0.8"
		}
		candidate.SourceVersion = "same-tier-cache-ratio"
		candidate.Directory.Fingerprint = candidate.SourceVersion
		refreshOfficialPrice(t, controller, candidate)
		assertOfficialPriceBasis(t, store, initial.ModelID, *now, previousVersion, "1")
		assertOfficialPriceBasis(t, store, initial.ModelID, now.Add(time.Hour), candidate.SourceVersion, "2")
	}
}

func officialPriceBasisFixture(t *testing.T, store CommerceCatalog, callName, provider, officialModel, currency string) OfficialModelPrice {
	t.Helper()
	model := PublicModel{ID: callName, OfficialProvider: provider, OfficialModel: officialModel,
		Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
	if err := store.SavePublicModel(t.Context(), "platform", model, 0); err != nil {
		t.Fatal(err)
	}
	return OfficialModelPrice{ModelID: callName, Provider: provider, OfficialModel: officialModel, Currency: currency,
		FactorNumerator: "1", FactorDenominator: "1", DirectoryBaselineFingerprint: "already-observed-directory-rate",
		Rule: PriceRule{Mode: "manual", Components: []ComponentRate{
			{Key: "input", Unit: "token", Per: "1000000", Rate: "1"},
			{Key: "cache", Unit: "token", Per: "1000000", Rate: "0.2"},
			{Key: "output", Unit: "token", Per: "1000000", Rate: "3"},
		}},
	}
}

func assertOfficialPriceBasis(t *testing.T, store CommerceCatalog, model string, at time.Time, source, inputRate string) {
	t.Helper()
	price, err := store.officialModelPrice(t.Context(), model, at, "")
	if err != nil || price.SourceVersion != source || len(price.Rule.Components) == 0 || price.Rule.Components[0].Rate != inputRate {
		t.Fatalf("model %s at %s: got %+v, want source %q with input %s, error %v", model, at, price, source, inputRate, err)
	}
}
