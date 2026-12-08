package catalog

import (
	"context"
	"errors"
	"maps"
	"math/big"
	"slices"
	"strconv"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

// PriceImpact records the first time the selected version changes a model's
// effective terms. A customer-facing impact always contains retail terms.
type PriceImpact struct {
	ModelID     string
	EffectiveAt time.Time
	Prices      []PublicPriceComponent
}

// Capture the models each audience could use when the plan was published.
// Later listing a model must not fan out notifications for its old setup edits.
func (s CommerceCatalog) priceNoticeModels(ctx context.Context, operator, model string, wholesale bool, pools ...string) (retail, supply []string, err error) {
	query := s.publicModelRows(ctx).
		Where("m.archived_at IS NULL AND m.definition->>'enabled'='true'")
	if model != "*" {
		query = query.Where("m.id=?", model)
	}
	if len(pools) > 0 && pools[0] != "" {
		query = query.Where("m.pool_id=?", pools[0])
	}
	listed := s.DB.WithContext(ctx).Table("tokenhub_model_pool_listings").
		Select("pool_id").Where("operator_id=? AND enabled", operator)
	if !wholesale {
		query = query.Where("m.pool_id IN (?)", listed)
	}
	var rows []catalogJSONRow
	if err = query.Order("m.id").Scan(&rows).Error; err != nil {
		return nil, nil, err
	}
	var listedIDs []string
	if wholesale {
		if err = listed.Pluck("pool_id", &listedIDs).Error; err != nil {
			return nil, nil, err
		}
	}
	for _, row := range rows {
		public, err := row.publicModel()
		if err != nil {
			return nil, nil, err
		}
		err = s.requireModelAuthorization(ctx, operator, public, true)
		if errors.Is(err, ErrModelNotVisible) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if !wholesale || slices.Contains(listedIDs, public.PoolID) {
			retail = append(retail, public.ID)
		}
		if wholesale {
			supply = append(supply, public.ID)
		}
	}
	return retail, supply, nil
}

type excludedPriceSource struct {
	Catalog CommerceCatalog
	IDs     []string
}

func (s excludedPriceSource) EffectivePriceVersions(ctx context.Context, scope PriceScope, model string, at time.Time) ([]PriceVersion, error) {
	return s.Catalog.effectivePriceVersions(ctx, scope, model, at, s.IDs...)
}

func priceTerms(model PublicModel, price ResolvedPrice, components []PublicPriceComponent) (map[string]string, error) {
	terms, err := flatPriceTerms(model, price.withContextRates(nil), components)
	if err != nil {
		return nil, err
	}
	previous := terms
	for _, threshold := range contextPriceThresholds(price.ContextTiers) {
		contextPrice := price.aboveContextThreshold(threshold)
		contextComponents, err := publicPriceComponents(model, contextPrice)
		if err != nil {
			return nil, err
		}
		current, err := flatPriceTerms(model, contextPrice, contextComponents)
		if err != nil {
			return nil, err
		}
		if maps.Equal(previous, current) {
			continue
		}
		prefix := strconv.FormatInt(threshold, 10) + "|"
		for key, rate := range current {
			terms[prefix+key] = rate
		}
		previous = current
	}
	return terms, nil
}

func flatPriceTerms(model PublicModel, price ResolvedPrice, components []PublicPriceComponent) (map[string]string, error) {
	terms := make(map[string]string, len(components))
	for _, item := range components {
		if modelruntime.IsCacheWriteComponent(item.Component) {
			continue
		}
		amount, _ := new(big.Rat).SetString(item.AmountATG)
		per, _ := new(big.Rat).SetString(item.Per)
		terms[item.Component] = item.Unit + ":" + amount.Quo(amount, per).RatString()
	}
	for _, meter := range model.BillingComponents() {
		if _, priced := terms[meter.Key]; priced {
			continue
		}
		if parent, ok := resolutionParent(meter.Key); ok && terms[parent] != "" {
			terms[meter.Key] = terms[parent]
		}
	}
	factor, err := price.Factor()
	if err != nil {
		return nil, err
	}
	for _, capability := range model.Capabilities {
		profile := model.billingProfile(capability.Operation)
		for _, item := range profile.Input {
			input := item.Key("input")
			if len(item.CacheWrite) == 0 || terms[input] == "" {
				continue
			}
			prices, err := price.cacheWritePrices(item)
			if err != nil {
				return nil, err
			}
			store := func(key string, rate ComponentRate) error {
				unit, err := extremeRate(rate, false)
				if err != nil {
					return err
				}
				terms[string(capability.Operation)+"|"+key] = rate.Unit + ":" + unit.Mul(unit, factor).RatString()
				return nil
			}
			for _, ttl := range item.CacheWrite {
				key := item.CacheWriteKey(ttl)
				if err = store(key, prices.effective(key).rate); err != nil {
					return nil, err
				}
			}
			if err = store(unmatchedCacheWriteComponent(input), prices.fallback.rate); err != nil {
				return nil, err
			}
		}
	}
	return terms, nil
}

func (s CommerceCatalog) priceImpact(ctx context.Context, model PublicModel, scope PriceScope, scopes []PriceScope, candidate PriceVersion) (PriceImpact, error) {
	excluded := candidate.groupVersionIDs
	if len(excluded) == 0 {
		excluded = []string{candidate.ID}
	}
	without := PriceResolver{Source: excludedPriceSource{Catalog: s, IDs: excluded}}
	with := PriceResolver{Source: plannedPriceSource{Base: s, Plans: []PriceVersion{candidate}}}
	if candidate.PoolID != "" || candidate.Official || candidate.ModelID == "*" || candidate.Rule.Mode == "inherit" {
		with.Source = s
	}
	compare := func(at time.Time) (PriceImpact, error) {
		before, err := without.Resolve(ctx, scope, model.ID, at)
		if errors.Is(err, ErrPriceUnavailable) {
			return PriceImpact{}, nil
		}
		if err != nil {
			return PriceImpact{}, err
		}
		after, err := with.Resolve(ctx, scope, model.ID, at)
		if errors.Is(err, ErrPriceUnavailable) {
			return PriceImpact{}, nil
		}
		if err != nil {
			return PriceImpact{}, err
		}
		beforeTerms, err := publicPriceComponents(model, before)
		if err != nil {
			return PriceImpact{}, err
		}
		afterTerms, err := publicPriceComponents(model, after)
		if err != nil {
			return PriceImpact{}, err
		}
		newTerms, err := priceTerms(model, after, afterTerms)
		if err != nil {
			return PriceImpact{}, err
		}
		oldTerms, err := priceTerms(model, before, beforeTerms)
		if err != nil {
			return PriceImpact{}, err
		}
		if maps.Equal(oldTerms, newTerms) {
			return PriceImpact{}, nil
		}
		// Another scheduled version or promotion can mask the price at the
		// boundary. The real customer-facing price must also change across it.
		prior, err := with.Resolve(ctx, scope, model.ID, at.Add(-time.Microsecond))
		if err != nil && !errors.Is(err, ErrPriceUnavailable) {
			return PriceImpact{}, err
		}
		if err == nil {
			priorTerms, err := publicPriceComponents(model, prior)
			if err != nil {
				return PriceImpact{}, err
			}
			oldTerms, err = priceTerms(model, prior, priorTerms)
			if err != nil {
				return PriceImpact{}, err
			}
			if maps.Equal(oldTerms, newTerms) {
				return PriceImpact{}, nil
			}
		}
		return PriceImpact{ModelID: model.ID, EffectiveAt: at, Prices: afterTerms}, nil
	}
	impact, err := compare(candidate.EffectiveAt)
	if err != nil || impact.ModelID != "" || candidate.Layer == "promotion" {
		return impact, err
	}

	// A regular revision can be masked by one or more promotions in the
	// price chain. Compare again at their exact end, when it can take effect.
	scopeKeys := []string{scope.Key()}
	for _, item := range scopes {
		if item != scope {
			scopeKeys = append(scopeKeys, item.Key())
		}
	}
	var endings []struct{ Starts, Ends string }
	query := s.DB.WithContext(ctx).Table("tokenhub_model_price_versions").
		Select("definition->>'effective_at' AS starts, definition->>'ends_at' AS ends").
		Where("scope_key IN ? AND public_model_id IN ? AND layer='promotion' AND ends_at>? AND definition->>'published'='true'", scopeKeys, []string{model.ID, "*"}, candidate.EffectiveAt).
		Order("effective_at,ends_at")
	if err = query.Scan(&endings).Error; err != nil {
		return PriceImpact{}, err
	}
	horizon := candidate.EffectiveAt
	var boundaries []time.Time
	for _, promotion := range endings {
		start, err := time.Parse(time.RFC3339Nano, promotion.Starts)
		if err != nil {
			return PriceImpact{}, err
		}
		if start.After(horizon) {
			break
		}
		end, err := time.Parse(time.RFC3339Nano, promotion.Ends)
		if err != nil {
			return PriceImpact{}, err
		}
		if end.After(horizon) {
			horizon = end
		}
		if end.After(candidate.EffectiveAt) {
			boundaries = append(boundaries, end)
		}
	}
	slices.SortFunc(boundaries, time.Time.Compare)
	for _, end := range slices.CompactFunc(boundaries, time.Time.Equal) {
		if candidate.EndsAt != nil && !end.Before(*candidate.EndsAt) {
			break
		}
		impact, err = compare(end)
		if err != nil || impact.ModelID != "" {
			return impact, err
		}
	}
	return PriceImpact{}, nil
}

func (s CommerceCatalog) priceNoticeImpacts(ctx context.Context, operator string, candidate PriceVersion, retailModels, supplyModels []string) (retail, supply []PriceImpact, err error) {
	if len(retailModels) == 0 && len(supplyModels) == 0 {
		return nil, nil, nil
	}
	scopes, err := s.supplyScopes(ctx, operator)
	if err != nil {
		return nil, nil, err
	}
	visible, authorized, err := s.priceNoticeModels(ctx, operator, candidate.ModelID, len(supplyModels) > 0, candidate.PoolID)
	if err != nil {
		return nil, nil, err
	}
	for _, group := range []struct {
		planned, current []string
		scope            PriceScope
		impacts          *[]PriceImpact
	}{
		{retailModels, visible, PriceScope{Kind: "retail", SellerID: operator}, &retail},
		{supplyModels, authorized, PriceScope{}, &supply},
	} {
		if len(group.planned) == 0 {
			continue
		}
		scope := group.scope
		if scope.Kind == "" {
			if len(scopes) == 0 {
				continue
			}
			scope = scopes[0]
		}
		current := make(map[string]bool, len(group.current))
		for _, id := range group.current {
			current[id] = true
		}
		for _, id := range group.planned {
			if !current[id] {
				continue
			}
			model, err := s.PublicModel(ctx, id)
			if err != nil {
				return nil, nil, err
			}
			impact, err := s.priceImpact(ctx, model, scope, scopes, candidate)
			if err != nil {
				return nil, nil, err
			}
			if impact.ModelID != "" {
				impact.Prices = nil
				*group.impacts = append(*group.impacts, impact)
			}
		}
	}
	return retail, supply, nil
}
