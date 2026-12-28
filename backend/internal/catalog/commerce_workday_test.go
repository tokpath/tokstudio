package catalog

import (
	"encoding/json"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"maps"
	"testing"
	"time"
)

func TestWorkdayRatesPinAtAcceptance(t *testing.T) {
	scope := PriceScope{Kind: "retail", SellerID: "platform"}
	day := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	base := priceAt("base", scope, day.Add(-time.Hour), "300")
	base.Rule.WorkdayWindows = []WorkdayWindow{
		{Start: "09:00", End: "12:00", Multiplier: "0.7", Rates: map[string]string{"input": "600"}},
		{Start: "14:00", End: "18:00", Multiplier: "0.7", Rates: map[string]string{"input": "600"}},
	}
	resolve := PriceResolver{Source: priceFacts{base}}
	quantities := map[string]string{"input": "1000"}
	model := PublicModel{ID: base.ModelID, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
	var previous map[string]string
	for _, tc := range []struct {
		offset int
		want   string
	}{{3599, "0.300"}, {3600, "0.600"}, {14399, "0.600"}, {14400, "0.300"}, {21600, "0.600"}, {35999, "0.600"}, {36000, "0.300"}, {5*86400 + 3600, "0.300"}, {6*86400 + 3600, "0.300"}} {
		price, err := resolve.Resolve(t.Context(), scope, "model", day.Add(time.Duration(tc.offset)*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		estimate, err := price.EstimateCharge(nil, quantities)
		if err != nil || estimate.FloatString(3) != tc.want {
			t.Fatalf("estimate %d: %v %v", tc.offset, estimate, err)
		}
		public, err := publicPriceComponents(model, price)
		if err != nil || len(public) != 1 || public[0].AmountATG != "300" || len(public[0].WorkdayWindows) != 2 || public[0].WorkdayWindows[0].AmountATG != "600" {
			t.Fatalf("prices: %+v %v", public, err)
		}
		terms, err := priceTerms(model, price, public)
		if err != nil || previous != nil && !maps.Equal(terms, previous) || len(terms) != 3 {
			t.Fatalf("terms changed %v %v", terms, err)
		}
		previous = terms
		data, _ := json.Marshal(price.pinWindow())
		var frozen ResolvedPrice
		if err = json.Unmarshal(data, &frozen); err != nil {
			t.Fatal(err)
		}
		price.WorkdayWindows[0].Rates["input"] = "9"
		actual, err := frozen.Charge(quantities)
		if err != nil || actual.FloatString(3) != tc.want {
			t.Fatalf("charge %v: %v %v", tc.offset, actual, err)
		}
	}
}

func TestWorkdayWindowConstraints(t *testing.T) {
	base := priceAt("base", PriceScope{Kind: "retail", SellerID: "platform"}, time.Now(), "300")
	good := WorkdayWindow{Start: "09:00", End: "12:00", Rates: map[string]string{"input": "0"}}
	base.Rule.WorkdayWindows = []WorkdayWindow{good}
	if err := ValidatePriceVersion(base); err != nil {
		t.Fatal(err)
	}
	for _, win := range []WorkdayWindow{
		good, {Start: "13:00", End: "13:00", Rates: good.Rates}, {Start: "13:75", End: "14:30", Rates: good.Rates}, {Start: "15:00", End: "24:09", Rates: good.Rates}, {Start: "15:00", End: "18:00", Rates: map[string]string{"other": "9"}}, {Start: "15:00", End: "18:00", Rates: map[string]string{"input": "-1"}},
	} {
		base.Rule.WorkdayWindows = []WorkdayWindow{good, win}
		if ValidatePriceVersion(base) == nil {
			t.Fatalf("invalid window %v accepted", win)
		}
	}
	base.Rule.WorkdayWindows = []WorkdayWindow{good}
	base.Rule.ContextTiers = []ContextPriceTier{{AboveInputTokens: 10, Rates: good.Rates}}
	if ValidatePriceVersion(base) == nil {
		t.Fatal("unsupported stacked rules")
	}
}
