package portal

import (
	"encoding/json"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

func TestCacheWriteBillingKeepsMeasuredCategoryAndAcceptedPriceSeparate(t *testing.T) {
	profile := modelruntime.DefaultBilling(modelruntime.Chat)
	profile.Input[0].CacheWrite = []string{"all", "5m", "1h"}
	quote := catalog.ModelQuote{Billing: profile.Capability(modelruntime.Chat, false), Retail: catalog.ResolvedPrice{
		FactorNumerator: "3", FactorDenominator: "2", Components: []catalog.ComponentRate{
			{Key: "input", Unit: "token", Per: "1", Rate: "0.01"},
			{Key: "cache", Unit: "token", Per: "1", Rate: "0.005"},
			{Key: "cache_write", Unit: "token", Per: "1", Rate: "0.03"},
			{Key: "cache_write_1h", Unit: "token", Per: "1", Rate: "0.01"},
			{Key: "output", Unit: "token", Per: "1", Rate: "0.002"},
		},
		ContextTiers: []catalog.ContextPriceTier{{AboveInputTokens: 1000, Rates: map[string]string{"cache_write": "0", "cache_write_1h": "0.02"}}},
	}}
	settlement := usage.Settlement{Usage: modelruntime.Usage{Reliable: true, Source: modelruntime.UsageSourceNormalized, InputTokens: "1215", CacheWriteFallback: map[string]string{"input": "400"}, Measurements: []modelruntime.Measurement{
		{Component: "input", Unit: "token", Quantity: "10"}, {Component: "cache", Unit: "token", Quantity: "5"},
		{Component: "cache_write", Unit: "token", Quantity: "0"}, {Component: "cache_write_5m", Unit: "token", Quantity: "600"},
		{Component: "cache_write_1h", Unit: "token", Quantity: "200"}, {Component: "output", Unit: "token", Quantity: "0"},
	}}}
	accepted, err := json.Marshal(quote)
	if err != nil {
		t.Fatal(err)
	}
	actual, err := json.Marshal(settlement)
	if err != nil {
		t.Fatal(err)
	}
	r := usage.Request{PriceSnapshot: accepted, Settlement: actual, ActualATG: ledger.MustDecimal("6.1875")}
	out := gin.H{}
	if err = (&Application{}).billingDetails(t.Context(), r, out); err != nil {
		t.Fatal(err)
	}
	rows := map[string]gin.H{}
	for _, component := range out["components"].([]any) {
		row := component.(gin.H)
		rows[row["component"].(string)] = row
	}
	for key, quantity := range map[string]string{"cache_write_5m": "600", "cache_write_fallback:input": "400"} {
		line := rows[key]
		if line["quantity"] != quantity || line["price_component"] != "cache_write" || line["price_basis"] != "cache_write_unified" || line["price_description"] != "0 / 1 token × 3/2" || line["amount_atg"].(ledger.Decimal).String() != "0" {
			t.Fatal("fallback line", key, line)
		}
	}
	unknown, long := rows["cache_write_fallback:input"], rows["cache_write_1h"]
	if unknown["label"] != "缓存写入（未匹配档位）" || long["quantity"] != "200" || long["price_component"] != nil || long["amount_atg"].(ledger.Decimal).String() != "6" || rows["precision_carry"] != nil {
		t.Fatal("write evidence or amounts changed in history", rows)
	}
}
