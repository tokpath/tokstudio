package catalog

import (
	"maps"
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestCacheWriteNoticesCompareEffectiveInsteadOfExplicitRates(t *testing.T) {
	chat := modelruntime.DefaultBilling(modelruntime.Chat)
	chat.Input[0].CacheWrite = []string{"all", "5m", "1h"}
	model := PublicModel{Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}, Billing: map[modelruntime.Operation]modelruntime.BillingProfile{modelruntime.Chat: chat}}
	book := ResolvedPrice{FactorNumerator: "3", FactorDenominator: "2", Components: []ComponentRate{
		{Key: "input", Unit: "token", Per: "1", Rate: "4"},
		{Key: "cache_write", Unit: "token", Per: "2", Rate: "10"},
		{Key: "cache_write_1h", Unit: "token", Per: "1", Rate: "7"},
	}}
	terms := func() map[string]string {
		t.Helper()
		public, err := publicPriceComponents(model, book)
		if err != nil {
			t.Fatal(err)
		}
		current, err := priceTerms(model, book, public)
		if err != nil {
			t.Fatal(err)
		}
		return current
	}
	before := terms()
	book.Components = append(book.Components, ComponentRate{Key: "cache_write_5m", Unit: "token", Per: "1", Rate: "5"})
	if explicit := terms(); !maps.Equal(before, explicit) {
		t.Fatal("an equal explicit rate changed effective price terms", before, explicit)
	}
	book.Components[1].Rate = "0"
	if freeFallback := terms(); maps.Equal(before, freeFallback) || freeFallback["chat|cache_write_fallback:input"] != "token:0" {
		t.Fatal("free fallback did not change effective price terms", before, freeFallback)
	}
}
