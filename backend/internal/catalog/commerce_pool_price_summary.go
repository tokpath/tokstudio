package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

type PoolModelPriceSummary struct {
	Status           string                      `json:"status"`
	Components       []PoolPriceSummaryComponent `json:"components"`
	ContextTiered    bool                        `json:"context_tiered,omitempty"`
	PendingPoolPrice *PendingPoolPrice           `json:"pending_pool_price,omitempty"`
}

type PendingPoolPrice struct {
	Multiplier string `json:"multiplier"`
	Reason     string `json:"reason"`
}

type PoolPriceSummaryComponent struct {
	Component string `json:"component"`
	Label     string `json:"label"`
	AmountATG string `json:"amount_atg"`
	Per       string `json:"per"`
	Unit      string `json:"unit"`
}

type poolSummaryModelKey struct{ scope, model string }

type poolSummaryPriceSource struct {
	models   map[poolSummaryModelKey][]PriceVersion
	rules    map[string]PriceVersion
	pools    map[string]string
	official map[string]OfficialModelPrice
}

func (s poolSummaryPriceSource) EffectivePriceVersions(_ context.Context, scope PriceScope, model string, _ time.Time) ([]PriceVersion, error) {
	key := scope.Key()
	explicit := s.models[poolSummaryModelKey{key, model}]
	if slices.ContainsFunc(explicit, func(v PriceVersion) bool { return v.Layer == "regular" && v.Rule.Mode != "inherit" }) {
		return explicit, nil
	}
	rule := s.rules[s.pools[model]]
	if rule.ID == "" {
		return explicit, nil
	}
	if snapshot, ok := s.official[model]; ok {
		rule = rule.withOfficialPoolBase(snapshot, model)
	} else {
		return explicit, nil
	}
	return append(slices.Clone(explicit), rule), nil
}

// Resolve the complete page with one price query. A model belongs to exactly
// one pool and every pool uses the same platform service scope.
func (s CommerceCatalog) PoolModelPriceSummaries(ctx context.Context, scope PriceScope, pool string, models []PublicModel, at time.Time) (map[string]PoolModelPriceSummary, error) {
	out := make(map[string]PoolModelPriceSummary, len(models))
	if len(models) == 0 {
		return out, nil
	}
	if scope.Validate() != nil {
		return nil, ErrInvalidInput
	}
	if scope != s.ServiceScope() {
		return nil, ErrCatalogForbidden
	}
	source := poolSummaryPriceSource{models: map[poolSummaryModelKey][]PriceVersion{}, rules: map[string]PriceVersion{}, pools: map[string]string{}, official: map[string]OfficialModelPrice{}}
	ids := make([]string, 0, len(models))
	var pools []string
	for _, model := range models {
		id := model.PoolID
		if id == "" {
			id = pool
		}
		if id == "" || pool != "" && pool != id {
			return nil, ErrInvalidInput
		}
		if _, ok := source.rules[id]; !ok {
			pools = append(pools, id)
			source.rules[id] = defaultPoolPriceRule(id, scope)
		}
		source.pools[model.ID] = id
		ids = append(ids, model.ID)
	}
	if err := s.readPoolSummaryPriceVersions(ctx, &source, pools, []string{scope.Key()}, ids, at); err != nil {
		return nil, err
	}
	resolver := PriceResolver{Source: source}
	for _, model := range models {
		poolRule := source.rules[source.pools[model.ID]].Rule
		summary := PoolModelPriceSummary{Status: "missing", Components: []PoolPriceSummaryComponent{}}
		price, err := resolver.Resolve(ctx, scope, model.ID, at)
		if err != nil && !errors.Is(err, ErrPriceUnavailable) {
			return nil, err
		}
		versions := source.models[poolSummaryModelKey{scope.Key(), model.ID}]
		_, hasLegacyOverride := poolRule.ModelMultipliers[model.ID]
		if err == nil && (price.CoversModel(model) || price.CoversAnyRoutedOperation(model)) {
			summary.Status = "inherited"
			if first := price.Lineage[0]; first.Layer == "promotion" {
				summary.Status = "promotion"
			} else if hasLegacyOverride || slices.ContainsFunc(versions, func(v PriceVersion) bool { return v.ID == first.VersionID }) {
				summary.Status = "override"
			}
			summary.ContextTiered = len(price.ContextTiers) > 0
			summary.Components, err = primaryPoolPriceComponents(model, price)
			if err != nil {
				return nil, err
			}
		} else if !hasLegacyOverride && !slices.ContainsFunc(versions, func(v PriceVersion) bool { return v.Rule.Mode != "inherit" }) {
			reason := "official"
			if model.AwaitingCapabilities() {
				reason = "capabilities"
			}
			summary.PendingPoolPrice = &PendingPoolPrice{Multiplier: poolRule.Multiplier, Reason: reason}
		}
		out[model.ID] = summary
	}
	return out, nil
}

func (s CommerceCatalog) readPoolSummaryPriceVersions(ctx context.Context, source *poolSummaryPriceSource, pools, scopes, models []string, at time.Time) error {
	var rows []struct {
		PublicModelID, ScopeKey, PoolID string
		Definition                      json.RawMessage
		Official                        bool
	}
	if err := s.DB.WithContext(ctx).Raw(`
WITH available AS (
 SELECT public_model_id,pool_id,scope_key,layer,definition,effective_at
 FROM tokenhub_model_price_versions WHERE scope_key IN ?
 AND (pool_id IN ? OR pool_id IS NULL AND public_model_id IN ?)
 AND effective_at<=? AND (ends_at IS NULL OR ends_at>?) AND definition->>'published'='true'
), regular AS (
 SELECT DISTINCT ON (scope_key,pool_id,CASE WHEN pool_id IS NULL THEN public_model_id ELSE '' END)
 public_model_id,pool_id,scope_key,definition FROM available WHERE layer='regular'
 ORDER BY scope_key,pool_id,CASE WHEN pool_id IS NULL THEN public_model_id ELSE '' END,effective_at DESC
), official AS (
 SELECT DISTINCT ON (public_model_id) public_model_id,definition FROM tokenhub_official_model_prices
 WHERE public_model_id IN ? AND effective_at<=? ORDER BY public_model_id,effective_at DESC
)
SELECT public_model_id,scope_key,definition,pool_id,false AS official FROM regular
UNION ALL SELECT public_model_id,scope_key,definition,NULL,false FROM available WHERE layer='promotion' AND pool_id IS NULL
UNION ALL SELECT public_model_id,'',definition,NULL,true FROM official`, scopes, pools, models, at, at, models, at).Scan(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		if row.Official {
			var price OfficialModelPrice
			if err := json.Unmarshal(row.Definition, &price); err != nil {
				return err
			}
			source.official[row.PublicModelID] = price
			continue
		}
		var price PriceVersion
		if err := json.Unmarshal(row.Definition, &price); err != nil {
			return err
		}
		if row.PoolID != "" {
			price.PoolID = row.PoolID
			source.rules[row.PoolID] = price
		} else {
			key := poolSummaryModelKey{row.ScopeKey, row.PublicModelID}
			source.models[key] = append(source.models[key], price)
		}
	}
	return nil
}

func primaryPoolPriceComponents(model PublicModel, price ResolvedPrice) ([]PoolPriceSummaryComponent, error) {
	factor, err := price.Factor()
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]ComponentRate, len(price.Components))
	for _, component := range price.Components {
		byKey[component.Key] = component
	}
	meters := model.BillingComponents()
	// Keep primary input/output rates ahead of cache reads and resolution rows.
	slices.SortStableFunc(meters, func(a, b modelruntime.BillingComponent) int {
		return poolPriceComponentPriority(a.Key) - poolPriceComponentPriority(b.Key)
	})
	out := make([]PoolPriceSummaryComponent, 0, 3)
	for _, meter := range meters {
		component, ok := byKey[meter.Key]
		if !ok || component.Unit != meter.Unit || modelruntime.IsCacheWriteComponent(meter.Key) {
			continue
		}
		rate, err := PriceDecimal(component.Rate)
		if err != nil {
			return nil, err
		}
		amount, err := exactPublicDecimal(new(big.Rat).Mul(rate, factor))
		if err != nil {
			return nil, err
		}
		out = append(out, PoolPriceSummaryComponent{meter.Key, meter.Label, amount, component.Per, component.Unit})
		if len(out) == 3 {
			break
		}
	}
	return out, nil
}

func poolPriceComponentPriority(key string) int {
	if strings.Contains(key, ":") {
		return 2
	}
	if key == "cache" || strings.HasPrefix(key, "cache_") {
		return 1
	}
	return 0
}
