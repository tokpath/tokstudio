package portal

import (
	"maps"
	"slices"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func sameOnboardingTier(a, b catalog.ContextPriceTier) bool {
	return a.AboveInputTokens == b.AboveInputTokens && maps.Equal(a.Rates, b.Rates)
}

// Reviewed official prices use the same FX snapshot and multiplier at every
// threshold. Manual components can have different thresholds from the source.
func onboardingContextPrices(result *onboardingRowReview, rows []onboardingPriceReview, preview onboardingPreviewResult, meters []modelruntime.BillingComponent, book onboardingBookInput, current *catalog.PriceVersion, next map[string]catalog.ComponentRate) []catalog.ContextPriceTier {
	old := map[int64]map[string]string{}
	oldUnits := map[string]string{}
	var thresholds []int64
	if current != nil {
		for _, c := range current.Rule.Components {
			oldUnits[c.Key] = c.Per
		}
		for _, tier := range current.Rule.ContextTiers {
			old[tier.AboveInputTokens] = tier.Rates
			thresholds = append(thresholds, tier.AboveInputTokens)
		}
	}
	official := map[int64]map[string]ledger.Decimal{}
	if result.Official != nil && slices.ContainsFunc(rows, func(row onboardingPriceReview) bool { return row.Source == "models.dev" && row.Method == "official" }) {
		for _, tier := range result.Official.Pricing.Tiers {
			fields := map[string]ledger.Decimal{}
			maps.Copy(fields, result.Official.Pricing.Base)
			maps.Copy(fields, tier.Rates)
			official[tier.AboveInputTokens] = fields
			thresholds = append(thresholds, tier.AboveInputTokens)
		}
	}
	slices.Sort(thresholds)
	var tiers []catalog.ContextPriceTier
	var inherited map[string]string
	var source map[string]ledger.Decimal
	var last map[string]string
	missing := map[string]bool{}
	for _, threshold := range slices.Compact(thresholds) {
		if v, ok := old[threshold]; ok {
			inherited = v
		}
		if v, ok := official[threshold]; ok {
			source = v
		}
		rates := map[string]string{}
		maps.Copy(rates, inherited)
		reviews := make([]onboardingContextRate, len(rows))
		for i, row := range rows {
			if row.Unit != "token" || row.AmountATG == "" {
				continue
			}
			review := onboardingContextRate{AboveInputTokens: threshold, AmountATG: row.AmountATG}
			if row.Method == "official" && row.Source == "models.dev" {
				delete(rates, row.Component)
				if source != nil {
					amount, _, ok := onboardingRateForMeter(source, meters[i])
					if ok {
						review.SourcePrice = amount.String()
						review.AmountATG, ok = onboardingATG(amount, preview.FXQuote.Rate, preview.Monetary.AtgPerUnit, book.Multiplier)
					}
					if !ok {
						if !missing[row.Component] {
							result.issue("请在计费与价格中核对 {component} 的上下文分档价格。", "component", row.Component)
							missing[row.Component] = true
						}
						continue
					}
					if review.AmountATG != row.AmountATG {
						rates[row.Component] = review.AmountATG
					}
				}
			} else if v, ok := rates[row.Component]; ok {
				// Existing overrides are priced per the old book's unit count.
				// The review displays the meter's per; the saved book may retain the old per.
				review.AmountATG = onboardingRescaleRate(v, oldUnits[row.Component], row.Per)
				if target, ok := next[row.Component]; ok && target.Per != oldUnits[row.Component] {
					rates[row.Component] = onboardingRescaleRate(v, oldUnits[row.Component], target.Per)
				}
			}
			reviews[i] = review
		}
		if maps.Equal(last, rates) {
			continue
		}
		tiers = append(tiers, catalog.ContextPriceTier{AboveInputTokens: threshold, Rates: rates})
		for i, review := range reviews {
			if review.AmountATG != "" {
				rows[i].ContextRates = append(rows[i].ContextRates, review)
			}
		}
		last = rates
	}
	return tiers
}

func onboardingRescaleRate(value, oldPer, newPer string) string {
	if oldPer == newPer {
		return value
	}
	amount, _ := catalog.PriceDecimal(value)
	from, _ := catalog.PriceDecimal(oldPer)
	to, _ := catalog.PriceDecimal(newPer)
	return onboardingDecimal(amount.Mul(amount, to).Quo(amount, from))
}
