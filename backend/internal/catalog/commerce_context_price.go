package catalog

import (
	"cmp"
	"maps"
	"math/big"
	"slices"
	"strings"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

// ContextPriceTier overrides base rates for a request whose input token count
// strictly exceeds the threshold. Only the highest eligible tier applies.
type ContextPriceTier struct {
	AboveInputTokens int64             `json:"above_input_tokens"`
	Rates            map[string]string `json:"rates"`
}

const maxContextInputTokens = 9_007_199_254_740_991 // Largest safe integer in JavaScript JSON clients.

func validateContextPriceTiers(tiers []ContextPriceTier, units map[string]string) error {
	seen := make(map[int64]bool, len(tiers))
	for _, tier := range tiers {
		if tier.AboveInputTokens <= 0 || tier.AboveInputTokens > maxContextInputTokens || seen[tier.AboveInputTokens] || tier.Rates == nil {
			return ErrInvalidInput
		}
		seen[tier.AboveInputTokens] = true
		for key, rate := range tier.Rates {
			if units[key] != "token" {
				return ErrInvalidInput
			}
			if _, err := PriceDecimal(rate); err != nil {
				return ErrInvalidInput
			}
		}
	}
	return nil
}

func cloneContextPriceTiers(tiers []ContextPriceTier) []ContextPriceTier {
	out := slices.Clone(tiers)
	for i := range out {
		out[i].Rates = maps.Clone(out[i].Rates)
	}
	slices.SortFunc(out, func(a, b ContextPriceTier) int {
		return cmp.Compare(a.AboveInputTokens, b.AboveInputTokens)
	})
	return out
}

func contextPriceThresholds(schedules ...[]ContextPriceTier) []int64 {
	var thresholds []int64
	for _, tiers := range schedules {
		for _, tier := range tiers {
			thresholds = append(thresholds, tier.AboveInputTokens)
		}
	}
	slices.Sort(thresholds)
	return slices.Compact(thresholds)
}

func contextRatesAbove(tiers []ContextPriceTier, threshold int64) map[string]string {
	var matched ContextPriceTier
	for _, tier := range tiers {
		if tier.AboveInputTokens <= threshold && tier.AboveInputTokens > matched.AboveInputTokens {
			matched = tier
		}
	}
	return matched.Rates
}

// The meters carried for a pending billing change keep their previous schedule
// until the new template takes effect. Rates on newly priced meters stay as submitted.
func carryContextPrices(rule *PriceRule, previous []ContextPriceTier, carried map[string]bool, factor *big.Rat) error {
	affected := false
	for _, tier := range previous {
		for key := range tier.Rates {
			affected = affected || carried[key]
		}
	}
	if !affected {
		return nil
	}
	var combined []ContextPriceTier
	for _, threshold := range contextPriceThresholds(rule.ContextTiers, previous) {
		rates := map[string]string{}
		maps.Copy(rates, contextRatesAbove(rule.ContextTiers, threshold))
		for key, raw := range contextRatesAbove(previous, threshold) {
			if !carried[key] {
				continue
			}
			rate, err := PriceDecimal(raw)
			if err != nil {
				return err
			}
			value, err := exactPublicDecimal(rate.Mul(rate, factor))
			if err != nil {
				return err
			}
			rates[key] = value
		}
		combined = append(combined, ContextPriceTier{AboveInputTokens: threshold, Rates: rates})
	}
	rule.ContextTiers = combined
	return nil
}

func (p ResolvedPrice) aboveContextThreshold(threshold int64) ResolvedPrice {
	return p.withContextRates(contextRatesAbove(p.ContextTiers, threshold))
}

func (p ResolvedPrice) withContextRates(rates map[string]string) ResolvedPrice {
	p.ContextTiers = nil
	if len(rates) > 0 {
		p.Components = slices.Clone(p.Components)
		for i, component := range p.Components {
			if rate, exists := rates[component.Key]; exists {
				p.Components[i].Rate = rate
			}
		}
	}
	return p
}

// ForUsage fixes the whole request's rates before any cache-write fallback
// classification. The verified aggregate is already inclusive of cached input.
func (p ResolvedPrice) ForUsage(billing *modelruntime.BillingProfile, quantities map[string]string, usage modelruntime.Usage) (ResolvedPrice, error) {
	if len(p.ContextTiers) == 0 {
		return p, nil
	}
	input, err := verifiedContextInput(billing, quantities, usage)
	if err != nil {
		return ResolvedPrice{}, err
	}
	var cutoff int64
	for _, tier := range p.ContextTiers {
		if tier.AboveInputTokens > cutoff && input.Cmp(big.NewRat(tier.AboveInputTokens, 1)) > 0 {
			cutoff = tier.AboveInputTokens
		}
	}
	return p.aboveContextThreshold(cutoff), nil
}

// HasVerifiedInputContext checks whether an attempt can be retained as
// settlement evidence for every accepted price book.
func (q ModelQuote) HasVerifiedInputContext(usage modelruntime.Usage) bool {
	if len(q.Retail.ContextTiers) == 0 && !slices.ContainsFunc(q.Supply, func(p ResolvedPrice) bool { return len(p.ContextTiers) > 0 }) {
		return true
	}
	quantities := make(map[string]string, len(usage.Measurements))
	for _, measurement := range usage.Measurements {
		if _, exists := quantities[measurement.Component]; exists {
			return false
		}
		quantities[measurement.Component] = measurement.Quantity
	}
	_, err := verifiedContextInput(q.Billing.Billing, quantities, usage)
	return err == nil
}

func verifiedContextInput(billing *modelruntime.BillingProfile, quantities map[string]string, usage modelruntime.Usage) (*big.Rat, error) {
	if usage.InputTokens != "" {
		return contextTokenQuantity(usage.InputTokens)
	}
	// Normalization records the provider aggregate whenever it is verified.
	// An incomplete or estimated aggregate cannot be recovered from its parts.
	if usage.Source == modelruntime.UsageSourceNormalized {
		return nil, modelruntime.ErrUsageUnknown
	}
	input, err := contextInputQuantity(billing, quantities, usage.CacheWriteFallback, false)
	if err != nil || input == nil {
		return nil, modelruntime.ErrUsageUnknown
	}
	return input, nil
}

func contextTokenQuantity(raw string) (*big.Rat, error) {
	quantity, err := PriceDecimal(raw)
	if err != nil || !quantity.IsInt() {
		return nil, modelruntime.ErrUsageUnknown
	}
	return quantity, nil
}

// Normalized input meters are disjoint. Admission's ordinary input estimate
// already represents the entire input for that meter before a cache split.
func contextInputQuantity(billing *modelruntime.BillingProfile, quantities, unmatched map[string]string, estimate bool) (*big.Rat, error) {
	total := new(big.Rat)
	add := func(raw string) error {
		quantity, err := contextTokenQuantity(raw)
		if err != nil {
			return err
		}
		total.Add(total, quantity)
		return nil
	}
	if billing == nil {
		input, exists := quantities["input"]
		if !exists {
			return nil, nil
		}
		if err := add(input); err != nil {
			return nil, err
		}
		if !estimate {
			for key, raw := range quantities {
				if key == "cache" || strings.HasPrefix(key, "cache_") {
					if err := add(raw); err != nil {
						return nil, err
					}
				}
			}
		}
		return total, nil
	}
	if !billing.Has("input", "all", "tokens") {
		// Modality-specific meters do not guarantee coverage of the whole prompt.
		return nil, nil
	}
	item := billing.Input[0]
	if estimate {
		return contextTokenQuantity(quantities[item.Key("input")])
	}
	for _, component := range item.Components("input") {
		if err := add(quantities[component.Key]); err != nil {
			return nil, err
		}
	}
	if raw, exists := unmatched[item.Key("input")]; exists {
		if err := add(raw); err != nil {
			return nil, err
		}
	}
	return total, nil
}
