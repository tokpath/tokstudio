package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

type PoolPriceTarget struct {
	BuyerID    string `json:"buyer_id,omitempty"`
	Multiplier string `json:"multiplier"`
}

type OfficialModelPrice struct {
	ID                string    `json:"id"`
	ModelID           string    `json:"model_id"`
	ModelVersion      uint64    `json:"-"`
	Provider          string    `json:"provider"`
	OfficialModel     string    `json:"official_model"`
	SourceVersion     string    `json:"source_version"`
	EffectiveAt       time.Time `json:"effective_at"`
	Rule              PriceRule `json:"rule"`
	FactorNumerator   string    `json:"factor_numerator"`
	FactorDenominator string    `json:"factor_denominator"`
}

func (p OfficialModelPrice) factor() (*big.Rat, error) {
	factor, err := (ResolvedPrice{FactorNumerator: p.FactorNumerator, FactorDenominator: p.FactorDenominator}).Factor()
	if err != nil || factor.Sign() <= 0 {
		return nil, ErrInvalidInput
	}
	return factor, nil
}

func poolPriceScope(seller, buyer string) PriceScope {
	if buyer == "" {
		return PriceScope{Kind: "retail", SellerID: seller}
	}
	return PriceScope{Kind: "supply", SellerID: seller, BuyerID: buyer}
}

func (s CommerceCatalog) PoolPriceRevision(ctx context.Context, seller, pool string) (uint64, error) {
	var version uint64
	err := s.DB.WithContext(ctx).Table("tokenhub_model_price_versions").Select("COALESCE(MAX(pool_revision),0)").
		Where("pool_id=? AND definition->'scope'->>'seller_id'=?", pool, seller).Scan(&version).Error
	return version, err
}

func (s CommerceCatalog) PricingModelsPage(ctx context.Context, operator, pool, model, search, after string, limit int) ([]PublicModel, error) {
	query, err := s.withPoolAuthorization(ctx, s.publicModelRows(ctx), operator, "m.pool_id")
	if err != nil {
		return nil, err
	}
	query = query.Where("m.archived_at IS NULL")
	if pool != "" {
		query = query.Where("m.pool_id=?", pool)
	}
	if model != "" {
		query = query.Where("m.id=?", model)
	}
	if search = strings.ToLower(strings.TrimSpace(search)); search != "" {
		query = query.Where("strpos(lower(m.call_name),?)>0 OR lower(m.id)=?", search, search)
	}
	if after != "" {
		query = query.Where("m.id>?", after)
	}
	var rows []catalogJSONRow
	if err := query.Order("m.id").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	models := make([]PublicModel, 0, len(rows))
	for _, row := range rows {
		model, err := row.publicModel()
		if err != nil {
			return nil, err
		}
		models = append(models, model)
	}
	return models, nil
}

type PoolPriceState struct {
	Version uint64
	Current map[string]PriceVersion
	Next    map[string]PriceVersion
}

func (s CommerceCatalog) PoolPriceStates(ctx context.Context, seller string, pools []string, at time.Time) (map[string]PoolPriceState, error) {
	out := make(map[string]PoolPriceState, len(pools))
	if len(pools) == 0 {
		return out, nil
	}
	var rows []struct {
		PoolID, ScopeKey string
		Timing           int
		Revision         uint64
		Definition       json.RawMessage
	}
	err := s.DB.WithContext(ctx).Raw(`
WITH versions AS (
 SELECT pool_id,scope_key,definition,effective_at,id,MAX(pool_revision) OVER(PARTITION BY pool_id) AS revision,
 CASE WHEN effective_at>? THEN 1 WHEN ends_at IS NULL OR ends_at>? THEN 0 ELSE 2 END AS timing
 FROM tokenhub_model_price_versions
 WHERE pool_id IN ? AND definition->'scope'->>'seller_id'=? AND definition->>'published'='true'
)
SELECT DISTINCT ON (pool_id,scope_key,timing) pool_id,scope_key,timing,revision,definition FROM versions
ORDER BY pool_id,scope_key,timing,CASE WHEN timing=1 THEN effective_at END,effective_at DESC,id DESC`, at, at, pools, seller).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		state, exists := out[row.PoolID]
		if !exists {
			state = PoolPriceState{Version: row.Revision, Current: map[string]PriceVersion{}, Next: map[string]PriceVersion{}}
			out[row.PoolID] = state
		}
		if row.Timing == 2 {
			continue
		}
		var v PriceVersion
		if err := json.Unmarshal(row.Definition, &v); err != nil {
			return nil, err
		}
		if row.Timing == 0 {
			state.Current[row.ScopeKey] = v
		} else {
			state.Next[row.ScopeKey] = v
		}
	}
	return out, nil
}

func (s CommerceCatalog) poolPriceRule(ctx context.Context, pool string, scope PriceScope, at time.Time, exclude string) (PriceVersion, error) {
	var row catalogJSONRow
	err := s.DB.WithContext(ctx).Table("tokenhub_model_price_versions").
		Where("pool_id=? AND scope_key=? AND effective_at<=? AND (ends_at IS NULL OR ends_at>?) AND id<>? AND definition->>'published'='true'", pool, scope.Key(), at, at, exclude).
		Order("effective_at DESC").Limit(1).Find(&row).Error
	if err != nil {
		return PriceVersion{}, err
	}
	if row.ID != "" {
		var version PriceVersion
		err = json.Unmarshal(row.Definition, &version)
		version.PoolID = pool
		return version, err
	}
	return defaultPoolPriceRule(pool, scope), nil
}

func defaultPoolPriceRule(pool string, scope PriceScope) PriceVersion {
	return PriceVersion{ID: "pool:" + pool + ":" + scope.Key(), ModelID: "*", Scope: scope, PoolID: pool,
		Layer: "regular", EffectiveAt: time.Unix(0, 0).UTC(), Rule: PriceRule{Multiplier: "1"}, Published: true}
}

func (v PriceVersion) withOfficialPoolBase(official OfficialModelPrice, model string) PriceVersion {
	v.ModelID, v.poolMultiplier = model, v.Rule.Multiplier
	v.Rule, v.officialBase = official.Rule, &official
	return v
}

func (v PriceVersion) withProcurementPoolBase(scope PriceScope) PriceVersion {
	v.Rule.Mode, v.Rule.Follow = "follow", &scope
	return v
}

func (s CommerceCatalog) officialModelPrice(ctx context.Context, model string, at time.Time, exclude string) (OfficialModelPrice, error) {
	var row catalogJSONRow
	err := s.DB.WithContext(ctx).Table("tokenhub_official_model_prices").
		Where("public_model_id=? AND effective_at<=? AND id<>?", model, at, exclude).Order("effective_at DESC").Limit(1).Find(&row).Error
	var price OfficialModelPrice
	if err == nil && row.ID != "" {
		err = json.Unmarshal(row.Definition, &price)
	}
	return price, err
}

func (s CommerceCatalog) inheritedPoolVersion(ctx context.Context, scope PriceScope, model string, at time.Time, exclude string) (PriceVersion, error) {
	pool, err := s.PoolIDForModel(ctx, model)
	if errors.Is(err, gorm.ErrRecordNotFound) || pool == "" && err == nil {
		return PriceVersion{}, nil
	}
	if err != nil {
		return PriceVersion{}, err
	}
	version, err := s.poolPriceRule(ctx, pool, scope, at, exclude)
	if err != nil {
		return PriceVersion{}, err
	}
	if s.platform(scope.SellerID) {
		official, err := s.officialModelPrice(ctx, model, at, exclude)
		if err != nil || official.ID == "" {
			return PriceVersion{}, err
		}
		return version.withOfficialPoolBase(official, model), nil
	}
	if s.Operators == nil {
		return PriceVersion{}, nil
	}
	seller, err := s.Operators.CatalogOperator(ctx, scope.SellerID)
	if err != nil {
		return PriceVersion{}, err
	}
	if seller.ParentID == "" {
		return PriceVersion{}, nil
	}
	return version.withProcurementPoolBase(PriceScope{Kind: "supply", SellerID: seller.ParentID, BuyerID: scope.SellerID}), nil
}

// ResolveInheritedPoolPrice excludes the current scope's own exceptions but
// uses the actual, potentially overridden, book at every upstream scope.
func (s CommerceCatalog) ResolveInheritedPoolPrice(ctx context.Context, scope PriceScope, model string, at time.Time) (ResolvedPrice, error) {
	return (PriceResolver{Source: inheritedPoolSource{s, scope}}).Resolve(ctx, scope, model, at)
}

func (p ResolvedPrice) CoversModel(model PublicModel) bool {
	for _, meter := range model.BillingComponents() {
		if !modelruntime.IsCacheWriteComponent(meter.Key) && !componentCovers(p.Components, meter.Key, meter.Unit) {
			return false
		}
	}
	return len(p.Components) > 0
}

// DisplayRule converts the accepted rational scale to decimal unit prices for
// display. Runtime keeps the unscaled rates and exact factor for settlement.
func (p ResolvedPrice) DisplayRule() (PriceRule, error) {
	factor, err := p.Factor()
	if err != nil {
		return PriceRule{}, err
	}
	convert := func(raw string) (string, error) {
		rate, err := PriceDecimal(raw)
		if err != nil {
			return "", err
		}
		return exactPublicDecimal(rate.Mul(rate, factor))
	}
	rule := PriceRule{Mode: "manual", Components: slices.Clone(p.Components), ContextTiers: cloneContextPriceTiers(p.ContextTiers)}
	for i, component := range rule.Components {
		rule.Components[i].Rate, err = convert(component.Rate)
		if err != nil {
			return PriceRule{}, err
		}
	}
	for _, tier := range rule.ContextTiers {
		for key, value := range tier.Rates {
			tier.Rates[key], err = convert(value)
			if err != nil {
				return PriceRule{}, err
			}
		}
	}
	return rule, nil
}

type inheritedPoolSource struct {
	CommerceCatalog
	scope PriceScope
}

func (s inheritedPoolSource) EffectivePriceVersions(ctx context.Context, scope PriceScope, model string, at time.Time) ([]PriceVersion, error) {
	if scope != s.scope {
		return s.CommerceCatalog.EffectivePriceVersions(ctx, scope, model, at)
	}
	version, err := s.inheritedPoolVersion(ctx, scope, model, at, "")
	if err != nil || version.ID == "" {
		return nil, err
	}
	return []PriceVersion{version}, nil
}

func (s CommerceCatalog) scopeFollowsPool(ctx context.Context, seller, pool string) error {
	if _, err := s.ModelPool(ctx, pool); err != nil {
		return err
	}
	return s.RequirePoolAuthorization(ctx, seller, pool)
}

func (c ChangeController) PublishPoolPricing(ctx context.Context, actor, pool string, expected uint64, targets []PoolPriceTarget, effective time.Time) (string, bool, error) {
	if actor == "" || pool == "" || len(targets) == 0 || len(targets) > 200 || c.ValidateCoverage == nil {
		return "", false, ErrInvalidInput
	}
	now := c.now().Truncate(time.Microsecond)
	chosenTime := !effective.IsZero()
	if effective.IsZero() {
		effective = now
	} else {
		effective = effective.UTC().Truncate(time.Microsecond)
	}
	var versions []PriceVersion
	err := c.Catalog.mutateIfChanged(ctx, func(store CommerceCatalog) (bool, error) {
		if err := store.scopeFollowsPool(ctx, actor, pool); err != nil {
			return false, err
		}
		currentVersion, err := store.PoolPriceRevision(ctx, actor, pool)
		if err != nil {
			return false, err
		}
		if currentVersion != expected {
			return false, ErrCatalogVersion
		}
		seen := make(map[PriceScope]bool, len(targets))
		for _, target := range targets {
			scope := poolPriceScope(actor, target.BuyerID)
			multiplier, err := PriceDecimal(target.Multiplier)
			if err != nil || multiplier.Sign() <= 0 || scope.Validate() != nil || seen[scope] {
				return false, ErrInvalidInput
			}
			seen[scope] = true
			current, err := store.poolPriceRule(ctx, pool, scope, effective, "")
			if err != nil {
				return false, err
			}
			v := PriceVersion{ID: uuid.NewString(), ModelID: "*", PoolID: pool, Scope: scope, Layer: "regular",
				EffectiveAt: effective, Published: true, Rule: PriceRule{Mode: "official", Multiplier: target.Multiplier}}
			if !store.platform(actor) {
				if store.Operators == nil {
					return false, ErrCatalogForbidden
				}
				seller, err := store.Operators.CatalogOperator(ctx, actor)
				if err != nil {
					return false, err
				}
				v.Rule.Mode, v.Rule.Follow = "follow", &PriceScope{Kind: "supply", SellerID: seller.ParentID, BuyerID: actor}
				v.Rule.ModelMultipliers = current.Rule.ModelMultipliers
			}
			if err = store.validatePriceScope(ctx, actor, v); err != nil {
				return false, err
			}
			previous, err := PriceDecimal(current.Rule.Multiplier)
			if err != nil {
				return false, err
			}
			if previous.Cmp(multiplier) == 0 {
				continue
			}
			if !chosenTime {
				priced, err := store.poolHasPrice(ctx, pool, scope, now)
				if err != nil {
					return false, err
				}
				if priced {
					return false, ErrEffectiveTimeRequired
				}
			}
			versions = append(versions, v)
		}
		if len(versions) == 0 {
			return false, nil
		}
		for _, version := range versions {
			if err := store.insertPoolPriceRule(ctx, version, currentVersion+1); err != nil {
				return false, err
			}
		}
		for _, version := range versions {
			if err := c.recordDerivedPriceChange(ctx, store, version, false); err != nil {
				return false, err
			}
		}
		return true, c.ValidateCoverage(ctx, store.DB, versions[0])
	})
	if err != nil || len(versions) == 0 {
		return pool, false, err
	}
	return versions[0].ID, true, nil
}

func (s CommerceCatalog) poolHasPrice(ctx context.Context, pool string, scope PriceScope, at time.Time) (bool, error) {
	var models []string
	if err := s.DB.WithContext(ctx).Table("tokenhub_public_models").Where("pool_id=? AND archived_at IS NULL", pool).Order("id").Pluck("id", &models).Error; err != nil {
		return false, err
	}
	for _, model := range models {
		if _, err := s.ResolveInheritedPoolPrice(ctx, scope, model, at); !errors.Is(err, ErrPriceUnavailable) {
			return err == nil, err
		}
	}
	return false, nil
}

func (s CommerceCatalog) insertPoolPriceRule(ctx context.Context, version PriceVersion, revision uint64) error {
	raw, err := json.Marshal(version)
	if err != nil {
		return err
	}
	return s.DB.WithContext(ctx).Table("tokenhub_model_price_versions").Create(map[string]any{
		"id": version.ID, "scope_key": version.Scope.Key(), "public_model_id": "pool:" + version.PoolID, "pool_id": version.PoolID,
		"pool_revision": revision, "layer": version.Layer, "effective_at": version.EffectiveAt, "ends_at": version.EndsAt, "definition": string(raw),
	}).Error
}

func (c ChangeController) InheritPoolPricing(ctx context.Context, actor, modelID string, expected uint64, buyers []string, effective time.Time) (string, bool, error) {
	if len(buyers) == 0 || len(buyers) > 200 || modelID == "" || modelID == "*" || c.ValidateCoverage == nil {
		return modelID, false, ErrInvalidInput
	}
	now := c.now().Truncate(time.Microsecond)
	effective = effective.UTC().Truncate(time.Microsecond)
	var versions []PriceVersion
	err := c.Catalog.mutateIfChanged(ctx, func(store CommerceCatalog) (bool, error) {
		model, err := store.activePublicModel(ctx, modelID)
		if err != nil {
			return false, err
		}
		if expected != model.Version {
			return false, ErrCatalogVersion
		}
		if err = store.scopeFollowsPool(ctx, actor, model.PoolID); err != nil {
			return false, err
		}
		at := effective
		if at.IsZero() {
			at = now
		}
		seen := make(map[string]bool, len(buyers))
		for _, buyer := range buyers {
			scope := poolPriceScope(actor, buyer)
			if seen[buyer] || scope.Validate() != nil {
				return false, ErrInvalidInput
			}
			seen[buyer] = true
			version := PriceVersion{ID: uuid.NewString(), Scope: scope, ModelID: modelID, Layer: "regular",
				EffectiveAt: at, Published: true, Rule: PriceRule{Mode: "inherit"}}
			if err := store.validatePriceScope(ctx, actor, version); err != nil {
				return false, err
			}
			if err := store.requireUnpairedPrice(ctx, model, version); err != nil {
				return false, err
			}
			prices, err := store.EffectivePriceVersions(ctx, scope, modelID, at)
			if err != nil {
				return false, err
			}
			if !slices.ContainsFunc(prices, func(p PriceVersion) bool {
				return p.ModelID == modelID && p.PoolID == "" && p.Layer == "regular" && p.Rule.Mode != "inherit"
			}) {
				continue
			}
			if effective.IsZero() {
				return false, ErrEffectiveTimeRequired
			}
			inherited, err := store.ResolveInheritedPoolPrice(ctx, scope, modelID, at)
			if err != nil {
				return false, err
			}
			if !inherited.CoversModel(model) {
				preserved, err := store.inheritancePreservesPricedRoutes(ctx, model, inherited, prices)
				if err != nil {
					return false, err
				}
				if !preserved {
					return false, ErrPriceUnavailable
				}
			}
			versions = append(versions, version)
		}
		for _, version := range versions {
			if err := store.insertPriceVersion(ctx, version); err != nil {
				return false, err
			}
		}
		for _, version := range versions {
			if err := c.recordDerivedPriceChange(ctx, store, version, false); err != nil {
				return false, err
			}
		}
		if len(versions) == 0 {
			return false, nil
		}
		return true, c.ValidateCoverage(ctx, store.DB, versions[0])
	})
	if err != nil || len(versions) == 0 {
		return modelID, false, err
	}
	return versions[0].ID, true, nil
}

func (s CommerceCatalog) inheritancePreservesPricedRoutes(ctx context.Context, model PublicModel, inherited ResolvedPrice, versions []PriceVersion) (bool, error) {
	if !inherited.CoversAnyRoutedOperation(model) {
		return false, nil
	}
	resolver := PriceResolver{Source: s}
	// The regular exception governs once the active promotion expires.
	if i := slices.IndexFunc(versions, func(v PriceVersion) bool { return v.Layer == "promotion" }); i >= 0 {
		resolver.Source = excludedPriceSource{Catalog: s, ID: versions[i].ID}
	}
	current, err := resolver.Resolve(ctx, inherited.Scope, model.ID, inherited.AcceptedAt)
	if errors.Is(err, ErrPriceUnavailable) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	for _, item := range model.Capabilities {
		capability := model.billingProfile(item.Operation).Capability(item.Operation, false)
		if !capabilityPriced(capability, inherited, nil) && capabilityPriced(capability, current, nil) {
			return false, nil
		}
	}
	return true, nil
}

// RefreshOfficialModelPrices reconciles complete rate books against the catalog
// revision used to read model capabilities and route bindings.
func (c ChangeController) RefreshOfficialModelPrices(ctx context.Context, actor string, expectedCatalogRevision uint64, prices []OfficialModelPrice) error {
	if !c.Catalog.platform(actor) || c.ValidateCoverage == nil {
		return ErrCatalogForbidden
	}
	return c.Catalog.mutateIfChanged(ctx, func(store CommerceCatalog) (bool, error) {
		revision, err := store.Revision(ctx)
		if err != nil {
			return false, err
		}
		if revision != expectedCatalogRevision {
			return false, ErrCatalogVersion
		}
		now := c.now().Truncate(time.Microsecond)
		var first, next *PriceVersion
		for _, price := range prices {
			model, err := store.PublicModel(ctx, price.ModelID)
			if err != nil {
				return false, err
			}
			if model.ArchivedAt != nil {
				continue
			}
			if model.Version != price.ModelVersion {
				return false, ErrCatalogVersion
			}
			price.ID, price.EffectiveAt = uuid.NewString(), now
			version := PriceVersion{ID: price.ID, ModelID: model.ID, Scope: poolPriceScope(actor, ""), Official: true, Layer: "regular",
				EffectiveAt: price.EffectiveAt, Published: true, Rule: price.Rule}
			if _, err := price.factor(); err != nil {
				continue
			}
			if err := ValidatePriceVersion(version); err != nil {
				continue
			}
			resolved := ResolvedPrice{Components: price.Rule.Components}
			if !resolved.CoversModel(model) {
				continue
			}
			previous, err := store.officialModelPrice(ctx, model.ID, now.Add(5*time.Minute), "")
			if err != nil {
				return false, err
			}
			changedExistingRates := false
			if previous.ID != "" {
				previousPrice := ResolvedPrice{Components: previous.Rule.Components}
				previousComplete := previousPrice.CoversModel(model)
				pricedModel := model
				if !previousComplete {
					// Newly enabled operations may still be waiting for prices.
					// The operations the old book could serve keep their notice period.
					pricedModel.Capabilities = slices.DeleteFunc(slices.Clone(model.Capabilities), func(cap modelruntime.Capability) bool {
						billing := model.billingProfile(cap.Operation)
						return checkMeterPrices(previousPrice, billing.Capability(cap.Operation, false)) != nil
					})
				}
				if len(pricedModel.Capabilities) != 0 {
					same, err := sameOfficialTerms(pricedModel, previous, price)
					if err != nil {
						return false, err
					}
					if same && previousComplete {
						continue
					}
					changedExistingRates = !same
				}
			}
			if changedExistingRates {
				price.EffectiveAt = now.Add(5 * time.Minute)
				version.EffectiveAt = price.EffectiveAt
			}
			raw, err := json.Marshal(price)
			if err != nil {
				return false, err
			}
			if err := store.DB.WithContext(ctx).Table("tokenhub_official_model_prices").Create(map[string]any{
				"id": price.ID, "public_model_id": model.ID, "effective_at": price.EffectiveAt, "definition": string(raw),
			}).Error; err != nil {
				return false, err
			}
			if changedExistingRates {
				if err := c.recordDerivedPriceChange(ctx, store, version, true); err != nil {
					return false, err
				}
			}
			if version.EffectiveAt.Equal(now) && first == nil {
				first = &version
			}
			if version.EffectiveAt.After(now) && next == nil {
				next = &version
			}
		}
		for _, version := range []*PriceVersion{first, next} {
			if version != nil {
				if err := c.ValidateCoverage(ctx, store.DB, *version); err != nil {
					return false, err
				}
			}
		}
		return first != nil || next != nil, nil
	})
}

func sameOfficialTerms(model PublicModel, old, next OfficialModelPrice) (bool, error) {
	terms := func(p OfficialModelPrice) (map[string]string, error) {
		price := ResolvedPrice{Components: p.Rule.Components, ContextTiers: p.Rule.ContextTiers,
			FactorNumerator: p.FactorNumerator, FactorDenominator: p.FactorDenominator}
		components, err := publicPriceComponents(model, price)
		if err != nil {
			return nil, err
		}
		return priceTerms(model, price, components)
	}
	before, err := terms(old)
	if err != nil {
		return false, err
	}
	after, err := terms(next)
	return maps.Equal(before, after), err
}
