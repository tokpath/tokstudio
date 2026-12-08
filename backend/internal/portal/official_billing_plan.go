package portal

import (
	"fmt"
	"maps"
	"slices"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

// PlanOfficialBilling aligns existing billing profiles with verified rates
// indexed by their billing component keys. Rates are per million tokens.
func PlanOfficialBilling(model catalog.PublicModel, rates map[string]string) (catalog.PublicModel, error) {
	if len(model.Capabilities) == 0 || len(rates) == 0 {
		return model, catalog.ErrInvalidInput
	}
	planned := model
	planned.Billing = maps.Clone(model.Billing)
	matched := make(map[string]bool, len(rates))
	for _, capability := range model.Capabilities {
		op := capability.Operation
		profile, exists := model.Billing[op]
		if !exists {
			profile = modelruntime.DefaultBilling(op)
		}
		profile, changed := addOfficialCacheLifetimes(profile, rates)
		if !profile.Valid(op) {
			return model, fmt.Errorf("%w: %s billing profile for %s", catalog.ErrInvalidInput, model.CallName, op)
		}
		for _, meter := range profile.Components(op) {
			_, priced := rates[meter.Key]
			if meter.Unit != "token" || meter.Per != "1000000" || !priced && !modelruntime.IsCacheWriteComponent(meter.Key) {
				return model, fmt.Errorf("%w: %s %s meter %s", catalog.ErrPriceUnavailable, model.CallName, op, meter.Key)
			}
			matched[meter.Key] = true
		}
		if changed {
			if planned.Billing == nil {
				planned.Billing = map[modelruntime.Operation]modelruntime.BillingProfile{}
			}
			planned.Billing[op] = profile
		}
	}
	for _, key := range slices.Sorted(maps.Keys(rates)) {
		if !matched[key] {
			return model, fmt.Errorf("%w: %s has no meter for %s", catalog.ErrPriceUnavailable, model.CallName, key)
		}
		rate, err := catalog.PriceDecimal(rates[key])
		if err != nil || rate.Sign() < 0 {
			return model, fmt.Errorf("%w: %s has an invalid rate for %s", catalog.ErrInvalidInput, model.CallName, key)
		}
	}
	return planned, nil
}

func addOfficialCacheLifetimes(profile modelruntime.BillingProfile, rates map[string]string) (modelruntime.BillingProfile, bool) {
	changed := false
	input := slices.Clone(profile.Input)
	for i, item := range input {
		if item.Template != "tokens" {
			continue
		}
		lifetimes := slices.Clone(item.CacheWrite)
		for _, ttl := range []string{"all", "5m", "30m", "1h", "12h"} {
			if _, priced := rates[item.CacheWriteKey(ttl)]; priced && !slices.Contains(lifetimes, ttl) {
				lifetimes = append(lifetimes, ttl)
			}
		}
		if len(lifetimes) != len(item.CacheWrite) {
			input[i].CacheWrite = lifetimes
			changed = true
		}
	}
	if changed {
		profile.Input = input
	}
	return profile, changed
}
