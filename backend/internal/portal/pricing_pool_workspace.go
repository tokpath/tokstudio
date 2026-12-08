package portal

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

const pricingModelPageSize = 30

func (a *Application) pricingPoolWorkspace(c *gin.Context, op organization.Operator, canEditBilling bool, page gin.H) ([]any, error) {
	ctx := c.Request.Context()
	pool, model, cursor := c.Query("pool_id"), c.Query("model_id"), c.Query("cursor")
	poolCursor, search := c.Query("pool_cursor"), strings.TrimSpace(c.Query("q"))
	if (pool != "" && !validModelPoolID(pool)) || (poolCursor != "" && !validModelPoolID(poolCursor)) ||
		len(search) > 200 || strings.ContainsRune(search, 0) || len(model) > 255 || len(cursor) > 255 ||
		strings.ContainsRune(model, 0) || strings.ContainsRune(cursor, 0) {
		return nil, catalog.ErrInvalidInput
	}
	summaryOnly, _ := strconv.ParseBool(c.Query("summary_only"))
	poolSearch := search
	if pool != "" || model != "" {
		poolSearch = ""
	}
	summaries, err := a.pricingPoolSummaries(ctx, op, pool, poolSearch, poolCursor)
	if err != nil {
		return nil, err
	}
	page["next_pool_cursor"] = ""
	if len(summaries) > modelPoolPageSize {
		summaries = summaries[:modelPoolPageSize]
		page["next_pool_cursor"] = summaries[len(summaries)-1]["id"]
	}
	page["pricing_pools"] = summaries
	if summaryOnly {
		return []any{}, nil
	}
	models, err := a.Catalog.PricingModelsPage(ctx, op.ID, pool, model, search, cursor, pricingModelPageSize+1)
	if err != nil {
		return nil, err
	}
	if model != "" && len(models) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	page["next_cursor"] = ""
	if len(models) > pricingModelPageSize {
		models = models[:pricingModelPageSize]
		page["next_cursor"] = models[len(models)-1].ID
	}
	if pool != "" && model == "" {
		listing, err := a.Catalog.PoolListing(ctx, op.ID, pool)
		if err != nil {
			return nil, err
		}
		var prices map[string]catalog.PoolModelPriceSummary
		if c.Query("price_summary") == "true" {
			prices, err = a.poolModelPriceSummaries(ctx, op.ID, pool, c.Query("buyer_id"), models)
			if err != nil {
				return nil, err
			}
		}
		items := make([]any, 0, len(models))
		for _, item := range models {
			status := "enabled"
			if !item.Enabled {
				status = "disabled"
			} else if !listing.Enabled {
				status = "not_listed"
			}
			row := gin.H{
				"name": item.CallName, "call_name": item.CallName, "pool_id": item.PoolID,
			}
			if price, ok := prices[item.ID]; ok {
				row["price_summary"] = price
			}
			items = append(items, entity(item.ID, status, int64(item.Version), row))
		}
		return items, nil
	}
	return a.pricingWorkspaceModels(ctx, op, models, canEditBilling, model != "")
}

func (a *Application) poolModelPriceSummaries(ctx context.Context, operator, pool, buyer string, models []catalog.PublicModel) (map[string]catalog.PoolModelPriceSummary, error) {
	scope := catalog.PriceScope{Kind: "retail", SellerID: operator}
	if buyer != "" {
		id, err := uuid.Parse(buyer)
		if err != nil {
			return nil, catalog.ErrInvalidInput
		}
		allowed, err := modelFlagBuyers(a.DB.WithContext(ctx), operator, []string{id.String()})
		if err != nil {
			return nil, err
		}
		if !allowed[id.String()] {
			return nil, catalog.ErrCatalogForbidden
		}
		scope.Kind, scope.BuyerID = "supply", id.String()
	}
	return a.Catalog.PoolModelPriceSummaries(ctx, scope, pool, models, time.Now().UTC())
}

func (a *Application) pricingPoolSummaries(ctx context.Context, op organization.Operator, pool, search, cursor string) ([]gin.H, error) {
	summaries, err := a.Catalog.ModelPoolSummaries(ctx, op.ID, "", pool, search, cursor, modelPoolPageSize+1)
	if err != nil {
		return nil, err
	}
	out := make([]gin.H, 0, len(summaries))
	if len(summaries) == 0 {
		return out, nil
	}
	children, err := a.Organization.Children(ctx, nil, op.ID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	ids := make([]string, 0, len(summaries))
	for _, summary := range summaries {
		ids = append(ids, summary.ID)
	}
	rules, err := a.Catalog.PoolPriceStates(ctx, op.ID, ids, now)
	if err != nil {
		return nil, err
	}
	priced, err := a.Catalog.PoolsWithInheritedPrice(ctx, op.ID, ids, now)
	if err != nil {
		return nil, err
	}
	var authorizations map[modelFlagKey]modelFlagState
	if len(children) > 0 {
		buyers := make([]string, 0, len(children))
		for _, child := range children {
			buyers = append(buyers, child.ID)
		}
		authorizations, err = (modelFlagScope{operator: op.ID, buyers: buyers, pools: true}).states(a.DB.WithContext(ctx), ids)
		if err != nil {
			return nil, err
		}
	}
	plans, err := a.Catalog.ModelPoolFlagPlans(ctx, op.ID, "", ids)
	if err != nil {
		return nil, err
	}
	listingPlans := make(map[string]catalog.ModelPoolFlagPlan, len(plans))
	for _, plan := range plans {
		listingPlans[plan.PoolID] = plan
	}
	for _, summary := range summaries {
		state := rules[summary.ID]
		retail := pricingPoolTarget(state, catalog.PriceScope{Kind: "retail", SellerID: op.ID}, "客户零售价")
		targets := []gin.H{retail}
		for _, child := range children {
			scope := catalog.PriceScope{Kind: "supply", SellerID: op.ID, BuyerID: child.ID}
			target := pricingPoolTarget(state, scope, child.Name)
			flag := authorizations[modelFlagKey{summary.ID, child.ID}]
			target["authorization_enabled"], target["authorization_version"] = flag.Enabled, flag.Version
			if flag.Plan != nil && flag.Plan.ExpectedVersion == flag.Version {
				target["authorization_pending_enabled"], target["authorization_effective_at"] = flag.Plan.Enabled, flag.Plan.EffectiveAt
			}
			targets = append(targets, target)
		}
		item := gin.H{"id": summary.ID, "name": summary.Name, "description": summary.Description, "model_count": summary.ModelCount,
			"version": state.Version, "pool_version": summary.Version, "listed": summary.ListingEnabled, "authorized": true,
			"listing_version": summary.ListingVersion, "targets": targets, "has_current_inherited_price": priced[summary.ID]}
		if plan, exists := listingPlans[summary.ID]; exists {
			item["listing_pending_enabled"], item["listing_effective_at"] = plan.Enabled, plan.EffectiveAt
		}
		out = append(out, item)
	}
	return out, nil
}

func pricingPoolTarget(state catalog.PoolPriceState, scope catalog.PriceScope, name string) gin.H {
	rule, pending := state.Current[scope.Key()], state.Next[scope.Key()]
	target := gin.H{"name": name, "multiplier": "1"}
	if scope.BuyerID != "" {
		target["buyer_id"] = scope.BuyerID
	}
	if rule.ID != "" {
		target["multiplier"], target["effective_at"] = rule.Rule.Multiplier, rule.EffectiveAt
	}
	if pending.ID != "" {
		target["next_multiplier"], target["next_effective_at"] = pending.Rule.Multiplier, pending.EffectiveAt
	}
	return target
}

func (a *Application) inheritedModelPrices(ctx context.Context, op organization.Operator, model catalog.PublicModel, names map[string]string, overrides map[string]bool, at time.Time, priced map[string]bool) ([]gin.H, error) {
	retail := catalog.PriceScope{Kind: "retail", SellerID: op.ID}
	scopes := []catalog.PriceScope{retail}
	for _, buyer := range slices.Sorted(maps.Keys(names)) {
		scopes = append(scopes, catalog.PriceScope{Kind: "supply", SellerID: op.ID, BuyerID: buyer})
	}
	rules, err := a.Catalog.PoolPriceStates(ctx, op.ID, []string{model.PoolID}, at)
	if err != nil {
		return nil, err
	}
	out := make([]gin.H, 0, len(scopes))
	for _, scope := range scopes {
		name := "客户零售价"
		if scope.BuyerID != "" {
			name = names[scope.BuyerID]
		}
		target := pricingPoolTarget(rules[model.PoolID], scope, name)
		current := rules[model.PoolID].Current[scope.Key()].Rule.ModelMultipliers
		multiplier, adjusted := current[model.ID]
		if adjusted {
			target["multiplier"] = multiplier
		}
		if next, ok := rules[model.PoolID].Next[scope.Key()].Rule.ModelMultipliers[model.ID]; ok {
			target["next_multiplier"] = next
		}
		target["overridden"] = overrides[scope.Key()] || adjusted
		price, err := a.Catalog.ResolveInheritedPoolPrice(ctx, scope, model.ID, at)
		if err != nil && !errors.Is(err, catalog.ErrPriceUnavailable) {
			return nil, err
		}
		available := err == nil && (price.CoversModel(model) || price.CoversAnyRoutedOperation(model))
		target["available"] = available
		if available {
			priced[scope.Key()] = true
			rule, err := price.DisplayRule()
			if err != nil {
				return nil, err
			}
			target["price"] = gin.H{"scope": scope, "model_id": model.ID, "layer": "regular", "rule": rule}
		}
		out = append(out, target)
	}
	return out, nil
}
