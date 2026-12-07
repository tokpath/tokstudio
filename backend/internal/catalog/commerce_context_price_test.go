package catalog

import (
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"reflect"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestContextPriceSelectsOneTierBeforeCacheFallback(t *testing.T) {
	profile := modelruntime.DefaultBilling(modelruntime.Chat)
	profile.Input[0].CacheWrite = []string{"5m", "1h"}
	price := ResolvedPrice{FactorNumerator: "1", FactorDenominator: "1", Components: []ComponentRate{
		{Key: "input", Unit: "token", Per: "1", Rate: "1"},
		{Key: "cache", Unit: "token", Per: "1", Rate: "2"},
		{Key: "cache_write_5m", Unit: "token", Per: "1", Rate: "4"},
		{Key: "cache_write_1h", Unit: "token", Per: "1", Rate: "6"},
		{Key: "output", Unit: "token", Per: "1", Rate: "3"},
	}, ContextTiers: []ContextPriceTier{
		{AboveInputTokens: 10, Rates: map[string]string{"cache": "0"}},
		{AboveInputTokens: 8, Rates: map[string]string{"input": "2", "output": "7", "cache_write_5m": "9", "cache_write_1h": "0"}},
		{AboveInputTokens: 20, Rates: map[string]string{}},
	}}
	quantities := map[string]string{"input": "3", "cache": "2", "cache_write_5m": "1", "cache_write_1h": "1", "output": "100"}
	for _, tc := range []struct {
		name, input, verifiedTotal string
		want                       int64
	}{
		{name: "exact threshold with cached input", input: "3", verifiedTotal: "8", want: 323},
		{name: "total reconstructed from disjoint evidence", input: "4", want: 730},
		{name: "sparse tier returns previous overrides to base", input: "6", verifiedTotal: "11", want: 322},
		{name: "empty tier restores base", input: "16", verifiedTotal: "21", want: 336},
	} {
		t.Run(tc.name, func(t *testing.T) {
			measured := maps.Clone(quantities)
			measured["input"] = tc.input
			usage := modelruntime.Usage{InputTokens: tc.verifiedTotal, CacheWriteFallback: map[string]string{"input": "1"}}
			amount, err := price.ChargeUsage(&profile, measured, usage)
			if err != nil || amount.Cmp(big.NewRat(tc.want, 1)) != 0 {
				t.Fatalf("charge = %v, error = %v, want %d", amount, err, tc.want)
			}
		})
	}
	partial := modelruntime.BillingProfile{Input: []modelruntime.BillingItem{{Modality: "text", Template: "tokens"}}}
	_, err := price.ForUsage(&partial, map[string]string{"input_text_tokens": "3", "cache_text": "2"}, modelruntime.Usage{})
	if !errors.Is(err, modelruntime.ErrUsageUnknown) {
		t.Fatal("partial input was accepted", err)
	}
	_, err = price.ForUsage(&profile, quantities, modelruntime.Usage{Source: modelruntime.UsageSourceNormalized})
	if !errors.Is(err, modelruntime.ErrUsageUnknown) {
		t.Fatal("unverified normalized aggregate was accepted", err)
	}
}

func TestContextPriceReservationAndCoverageAcrossThresholds(t *testing.T) {
	profile := modelruntime.DefaultBilling(modelruntime.Chat)
	price := ResolvedPrice{ModelID: "model", FactorNumerator: "1", FactorDenominator: "1", Components: []ComponentRate{
		{Key: "input", Unit: "token", Per: "1", Rate: "1"},
		{Key: "cache", Unit: "token", Per: "1", Rate: "0"},
		{Key: "output", Unit: "token", Per: "1", Rate: "2"},
	}, ContextTiers: []ContextPriceTier{{AboveInputTokens: 8, Rates: map[string]string{"input": "0", "cache": "4", "output": "0"}}}}
	for _, tc := range []struct {
		input string
		want  int64
	}{{"8", 28}, {"9", 36}} {
		reserved, err := price.EstimateCharge(&profile, map[string]string{"input": tc.input, "cache": "0", "output": "10"})
		if err != nil || reserved.Cmp(big.NewRat(tc.want, 1)) != 0 {
			t.Fatalf("reserve at %s input = %v, error = %v, want %d", tc.input, reserved, err, tc.want)
		}
	}
	reserved, err := price.EstimateCharge(&profile, map[string]string{"input": "9", "cache": "0", "output": "20"})
	if err != nil || reserved.Cmp(big.NewRat(49, 1)) != 0 {
		t.Fatal("reservation dropped the still-reachable short price", reserved, err)
	}

	supply := price
	supply.ContextTiers = []ContextPriceTier{{AboveInputTokens: 8, Rates: map[string]string{"input": "0", "cache": "8", "output": "0"}}}
	factor, err := CoverageFactor(price, supply)
	if err != nil || factor.Cmp(big.NewRat(2, 1)) != 0 {
		t.Fatal("coverage should compare prices in the same context", factor, err)
	}
	supply.ContextTiers[0].AboveInputTokens = 7
	if _, err := CoverageFactor(price, supply); !errors.Is(err, ErrUnboundedCoverage) {
		t.Fatal("uncovered context between supply and retail thresholds", err)
	}
}

func TestContextPriceFollowsAndPublishesAnImmutableSchedule(t *testing.T) {
	at := time.Now().UTC()
	supply := PriceScope{Kind: "supply", SellerID: "platform", BuyerID: "oem"}
	retail := PriceScope{Kind: "retail", SellerID: "oem"}
	base := priceAt("supply", supply, at, "2")
	base.Rule.ContextTiers = []ContextPriceTier{
		{AboveInputTokens: 200000, Rates: map[string]string{"input": "5"}},
		{AboveInputTokens: 300000, Rates: map[string]string{}},
	}
	follow := priceAt("retail", retail, at, "1")
	follow.Rule = PriceRule{Mode: "follow", Follow: &supply, Multiplier: "1.5"}
	resolver := PriceResolver{Source: priceFacts{base, follow}}
	price, err := resolver.Resolve(t.Context(), retail, base.ModelID, at)
	if err != nil {
		t.Fatal(err)
	}
	base.Rule.ContextTiers[0].Rates["input"] = "40"
	data, err := json.Marshal(price)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot ResolvedPrice
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatal(err)
	}
	model := PublicModel{ID: base.ModelID, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
	public, err := publicPriceComponents(model, snapshot)
	want := []PublicContextPriceTier{{AboveInputTokens: 200000, AmountATG: "7.5"}, {AboveInputTokens: 300000, AmountATG: "3"}}
	if err != nil || len(public) != 1 || public[0].AmountATG != "3" || !reflect.DeepEqual(public[0].ContextTiers, want) || len(snapshot.Lineage) != 2 {
		t.Fatal("public price or accepted follow terms lost their tiers", public, snapshot.Lineage, err)
	}
	terms, err := priceTerms(model, snapshot, public)
	if err != nil || terms["200000|input"] != "token:3/400000" || terms["300000|input"] != "token:3/1000000" {
		t.Fatal("tier changes missing from notice terms", terms, err)
	}
}

func TestContextPriceTierDefinitionsRequireExistingTokenComponents(t *testing.T) {
	price := priceAt("price", PriceScope{Kind: "retail", SellerID: "platform"}, time.Now(), "1")
	price.Rule.Components = append(price.Rule.Components, ComponentRate{Key: "images", Unit: "image", Per: "1", Rate: "2"})
	for _, tiers := range [][]ContextPriceTier{
		{{AboveInputTokens: 0, Rates: map[string]string{"input": "2"}}},
		{{AboveInputTokens: maxContextInputTokens + 1, Rates: map[string]string{"input": "2"}}},
		{{AboveInputTokens: 1, Rates: map[string]string{}}, {AboveInputTokens: 1, Rates: map[string]string{}}},
		{{AboveInputTokens: 1, Rates: nil}},
		{{AboveInputTokens: 1, Rates: map[string]string{"unknown": "2"}}},
		{{AboveInputTokens: 1, Rates: map[string]string{"images": "2"}}},
		{{AboveInputTokens: 1, Rates: map[string]string{"input": "-2"}}},
	} {
		price.Rule.ContextTiers = tiers
		if err := ValidatePriceVersion(price); err == nil {
			t.Fatal("accepted invalid tier", tiers)
		}
	}
	price.Rule.ContextTiers = []ContextPriceTier{{AboveInputTokens: 2, Rates: map[string]string{}}, {AboveInputTokens: 1, Rates: map[string]string{"input": "0"}}}
	if err := ValidatePriceVersion(price); err != nil {
		t.Fatal("valid sparse tiers", err)
	}
}
