package portal

import (
	"context"
	"maps"
	"strings"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

// A public model can route to different supplier models. A price suggestion
// is only meaningful when all enabled routes identify the same official offer.
func (a *Application) pricingContextReferences(ctx context.Context, models []string) (map[string]modelpricing.DirectoryPricing, error) {
	offers, err := officialPricingOffers(ctx, a.DB, models)
	if err != nil {
		return nil, err
	}
	out := make(map[string]modelpricing.DirectoryPricing, len(offers))
	for id, offer := range offers {
		if len(offer.Pricing.Tiers) > 0 {
			out[id] = offer.Pricing
		}
	}
	return out, nil
}

func directoryContextRates(pricing modelpricing.DirectoryPricing, meters []modelruntime.BillingComponent) *modelpricing.DirectoryPricing {
	if len(pricing.Tiers) == 0 {
		return nil
	}
	result := modelpricing.DirectoryPricing{Currency: pricing.Currency, Base: map[string]ledger.Decimal{}}
	for _, tier := range pricing.Tiers {
		fields := maps.Clone(pricing.Base)
		if fields == nil {
			return nil
		}
		maps.Copy(fields, tier.Rates)
		projected := modelpricing.DirectoryPriceTier{AboveInputTokens: tier.AboveInputTokens, Rates: map[string]ledger.Decimal{}}
		for _, meter := range meters {
			if meter.Unit != "token" || meter.Per != "1000000" {
				continue
			}
			base, ok := directoryRateForMeter(pricing.Base, meter)
			if !ok {
				continue
			}
			rate, ok := directoryRateForMeter(fields, meter)
			if ok {
				result.Base[meter.Key] = base
				projected.Rates[meter.Key] = rate
			}
		}
		result.Tiers = append(result.Tiers, projected)
	}
	if len(result.Base) == 0 {
		return nil
	}
	return &result
}

// Directory rates are per million tokens. A missing cache-read rate uses the
// input rate, while an explicitly listed zero remains zero.
func directoryRateForMeter(rates map[string]ledger.Decimal, meter modelruntime.BillingComponent) (ledger.Decimal, bool) {
	var key string
	switch meter.Key {
	case "input", "output", "input_audio_tokens", "output_audio_tokens":
		key = strings.TrimSuffix(meter.Key, "_tokens")
	case "input_text_tokens", "output_text_tokens":
		key, _, _ = strings.Cut(meter.Key, "_")
	case "cache", "cache_text":
		key = "cache_read"
	case "cache_write", "cache_write_text":
		key = "cache_write"
	default:
		return ledger.Zero(), false
	}
	rate, found := rates[key]
	if !found && key == "cache_read" {
		rate, found = rates["input"]
	}
	// An aggregate meter cannot represent distinct prices for its subtypes.
	var separateRates []string
	switch meter.Key {
	case "input":
		separateRates = []string{"input_audio"}
	case "output":
		separateRates = []string{"output_audio", "reasoning"}
	}
	for _, subtype := range separateRates {
		if separate, ok := rates[subtype]; ok && separate.Cmp(rate) != 0 {
			return rate, false
		}
	}
	return rate, found
}
