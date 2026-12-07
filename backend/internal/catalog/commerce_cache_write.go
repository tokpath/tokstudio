package catalog

import (
	"fmt"
	"maps"
	"math/big"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

type cacheWritePrice struct {
	rate  ComponentRate
	basis string
}

type cacheWritePrices struct {
	explicit map[string]ComponentRate
	fallback cacheWritePrice
}

func (p ResolvedPrice) cacheWritePrices(item modelruntime.BillingItem) (cacheWritePrices, error) {
	input := item.Key("input")
	ordinary, exists := p.matchingRate(input)
	if !exists || ordinary.Unit != "token" {
		return cacheWritePrices{}, fmt.Errorf("%w: unpriced metering component %s", ErrPriceUnavailable, input)
	}
	prices := cacheWritePrices{explicit: map[string]ComponentRate{}, fallback: cacheWritePrice{ordinary, "cache_write_input"}}
	var unified, highest ComponentRate
	var highestUnit *big.Rat
	for _, ttl := range item.CacheWrite {
		key := item.CacheWriteKey(ttl)
		rate, exists := p.matchingRate(key)
		if !exists {
			continue
		}
		if rate.Unit != ordinary.Unit {
			return cacheWritePrices{}, fmt.Errorf("%w: incompatible metering unit for %s", ErrPriceUnavailable, key)
		}
		prices.explicit[key] = rate
		if ttl == "all" {
			unified = rate
			continue
		}
		unit, err := extremeRate(rate, false)
		if err != nil {
			return cacheWritePrices{}, err
		}
		if highestUnit == nil || unit.Cmp(highestUnit) > 0 {
			highest, highestUnit = rate, unit
		}
	}
	if unified.Key != "" {
		prices.fallback = cacheWritePrice{unified, "cache_write_unified"}
	} else if highestUnit != nil {
		prices.fallback = cacheWritePrice{highest, "cache_write_highest_tier"}
	}
	return prices, nil
}

func (p cacheWritePrices) effective(component string) cacheWritePrice {
	if rate, exists := p.explicit[component]; exists {
		return cacheWritePrice{rate: rate}
	}
	return p.fallback
}

func unmatchedCacheWriteComponent(input string) string { return "cache_write_fallback:" + input }

// CacheWriteFallbackCharge retains the measured category separately from the
// component whose rate applies. An unmatched quantity has its own category.
type CacheWriteFallbackCharge struct {
	Component, InputComponent, Quantity, PriceBasis string
	Rate                                            ComponentRate
}

// CacheWriteFallbackCharges removes unpriced write components from the normal
// quantity map and prices their quantities and other unmatched writes per book.
func (p ResolvedPrice) CacheWriteFallbackCharges(billing *modelruntime.BillingProfile, quantities, unmatched map[string]string) (map[string]string, []CacheWriteFallbackCharge, error) {
	var nominal map[string]string
	var fallback []CacheWriteFallbackCharge
	seenUnmatched := 0
	if billing != nil {
		for _, item := range billing.Input {
			if len(item.CacheWrite) == 0 {
				continue
			}
			prices, err := p.cacheWritePrices(item)
			if err != nil {
				return nil, nil, err
			}
			input := item.Key("input")
			for _, ttl := range item.CacheWrite {
				key := item.CacheWriteKey(ttl)
				raw, exists := quantities[key]
				if !exists {
					return nil, nil, modelruntime.ErrUsageUnknown
				}
				if _, priced := prices.explicit[key]; priced {
					continue
				}
				quantity, err := PriceDecimal(raw)
				if err != nil || !quantity.IsInt() {
					return nil, nil, modelruntime.ErrUsageUnknown
				}
				if nominal == nil {
					nominal = maps.Clone(quantities)
				}
				delete(nominal, key)
				if quantity.Sign() > 0 {
					fallback = append(fallback, CacheWriteFallbackCharge{key, input, raw, prices.fallback.basis, prices.fallback.rate})
				}
			}
			if raw, exists := unmatched[input]; exists {
				seenUnmatched++
				quantity, err := PriceDecimal(raw)
				if err != nil || !quantity.IsInt() || quantity.Sign() <= 0 {
					return nil, nil, modelruntime.ErrUsageUnknown
				}
				fallback = append(fallback, CacheWriteFallbackCharge{unmatchedCacheWriteComponent(input), input, raw, prices.fallback.basis, prices.fallback.rate})
			}
		}
	}
	if seenUnmatched != len(unmatched) {
		return nil, nil, modelruntime.ErrUsageUnknown
	}
	if nominal == nil {
		nominal = quantities
	}
	return nominal, fallback, nil
}

// ChargeUsage settles verified quantities against one accepted price book.
func (p ResolvedPrice) ChargeUsage(billing *modelruntime.BillingProfile, quantities map[string]string, usage modelruntime.Usage) (*big.Rat, error) {
	price, err := p.ForUsage(billing, quantities, usage)
	if err != nil {
		return nil, err
	}
	nominal, fallback, err := price.CacheWriteFallbackCharges(billing, quantities, usage.CacheWriteFallback)
	if err != nil {
		return nil, err
	}
	total, err := price.charge(nominal)
	if err != nil || len(fallback) == 0 {
		return total, err
	}
	additional := new(big.Rat)
	for _, charge := range fallback {
		if err = applyCost(additional, charge.Rate, charge.Quantity); err != nil {
			return nil, err
		}
	}
	factor, err := price.Factor()
	if err != nil {
		return nil, err
	}
	return total.Add(total, additional.Mul(additional, factor)), nil
}
