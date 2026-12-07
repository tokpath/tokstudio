package portal

import (
	"context"
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (a *Application) canEditBillingTemplates(ctx context.Context, tx *gorm.DB, actor, operator string) bool {
	return operator == a.Installation.OperatorID && a.Organization.RequirePermission(ctx, tx, actor, operator, "catalog.manage") == nil
}

// The workspace shows the operator's own retail and direct supply books. It
// never exposes the parent's other prices, supplier costs or credentials.
func (a *Application) pricingBooks(ctx context.Context, operator string, modelIDs []string, at time.Time) ([]catalog.PriceVersion, error) {
	var rows []struct{ Definition json.RawMessage }
	e := a.DB.WithContext(ctx).Raw(`SELECT definition FROM tokenhub_model_price_versions
WHERE definition->'scope'->>'seller_id'=? AND public_model_id IN ? AND (effective_at>? OR id IN (
 SELECT DISTINCT ON (scope_key,public_model_id,layer) id FROM tokenhub_model_price_versions
 WHERE definition->'scope'->>'seller_id'=? AND public_model_id IN ? AND effective_at<=?
 ORDER BY scope_key,public_model_id,layer,effective_at DESC,id DESC))
ORDER BY effective_at DESC,id DESC`, operator, modelIDs, at, operator, modelIDs, at).Scan(&rows).Error
	if e != nil {
		return nil, e
	}
	out := []catalog.PriceVersion{}
	for _, row := range rows {
		var price catalog.PriceVersion
		if e := json.Unmarshal(row.Definition, &price); e != nil {
			return nil, e
		}
		out = append(out, price)
	}
	return out, nil
}

func (a *Application) pricingWorkspaceModels(ctx context.Context, op organization.Operator, models []catalog.PublicModel, canEditTemplates, includeInheritance bool) ([]any, error) {
	now := time.Now().UTC()
	if len(models) == 0 {
		return []any{}, nil
	}
	var e error
	var billingEffectiveAtRequired map[string]bool
	if canEditTemplates {
		billingEffectiveAtRequired, e = a.Catalog.ModelChangeNoticeRequirements(ctx, models)
		if e != nil {
			return nil, e
		}
	}
	modelIDs := make([]string, 0, len(models))
	poolIDs := make([]string, 0, len(models))
	for _, model := range models {
		modelIDs = append(modelIDs, model.ID)
		poolIDs = append(poolIDs, model.PoolID)
	}
	pools, e := a.Catalog.ModelPoolsByID(ctx, poolIDs)
	if e != nil {
		return nil, e
	}
	poolNames := make(map[string]string, len(pools))
	for _, pool := range pools {
		poolNames[pool.ID] = pool.Name
	}
	references, e := a.pricingContextReferences(ctx, modelIDs)
	if e != nil {
		return nil, e
	}
	views, e := a.Catalog.PublicCatalog(ctx, op.ID, now, modelIDs...)
	if e != nil {
		return nil, e
	}
	byModel := map[string]catalog.PublicCatalogModel{}
	for _, view := range views {
		byModel[view.ID] = view
	}
	books, e := a.pricingBooks(ctx, op.ID, modelIDs, now)
	if e != nil {
		return nil, e
	}
	var changes []catalog.CatalogChange
	if e = a.DB.WithContext(ctx).Where("operator_id=? AND resource_id IN ? AND state IN ?",
		op.ID, append(modelIDs, "*"), []string{"announcing", "announced"}).Order("created_at DESC,id").Find(&changes).Error; e != nil {
		return nil, e
	}
	children, e := a.Organization.Children(ctx, nil, op.ID)
	if e != nil {
		return nil, e
	}
	names := map[string]string{}
	for _, child := range children {
		names[child.ID] = child.Name
	}
	items := []any{}
	for _, model := range models {
		view, listed := byModel[model.ID]
		if !listed {
			view = catalog.PublicCatalogModel{ID: model.ID, Name: model.CallName, Status: "not_listed"}
			if !model.Enabled {
				view.Status = "disabled"
			}
		}
		v := values(view)
		v["pool_id"], v["pool_name"], v["call_name"] = model.PoolID, poolNames[model.PoolID], model.CallName
		// Expose the pending measuring contract for price preparation. The
		// runtime still uses its accepted/current model snapshot until activation.
		prepared, e := a.preparedPricingModel(ctx, model)
		if e != nil {
			return nil, e
		}
		v["billing_pending"] = prepared.Version != model.Version
		meters := prepared.BillingComponents()
		v["billing"], v["pricing_components"] = workspaceBilling(prepared), meters
		if ref := directoryContextRates(references[model.ID], meters); ref != nil {
			v["reference_context_prices"] = ref
		}
		v["current_billing"] = workspaceBilling(model)
		v["current_pricing_components"] = model.BillingComponents()
		v["model_version"] = model.Version
		v["can_edit_billing"] = canEditTemplates
		if canEditTemplates {
			v["billing_effective_at_required"] = billingEffectiveAtRequired[model.ID]
		}
		v["capabilities"] = model.Capabilities
		entries, pending := []gin.H{}, []gin.H{}
		pricedScopes := map[string]bool{}
		overrides := map[string]bool{}
		bookEntry := func(price catalog.PriceVersion, status string) gin.H {
			name := "客户零售价"
			if price.Scope.Kind == "supply" {
				name = names[price.Scope.BuyerID]
				if name == "" {
					name = "直属下级"
				}
			}
			return gin.H{"name": name, "status": status, "price": price}
		}
		for _, price := range books {
			if price.ModelID != model.ID {
				continue
			}
			pricedScopes[price.Scope.Key()] = true
			if price.EndsAt != nil && !now.Before(*price.EndsAt) {
				continue
			}
			state := "active"
			if price.EffectiveAt.After(now) {
				state = "scheduled"
			}
			if price.Rule.Mode == "inherit" {
				if state == "scheduled" {
					pending = append(pending, gin.H{"kind": "inherit_pool_pricing", "status": state, "effective_at": price.EffectiveAt, "scope": price.Scope})
				}
				continue
			}
			if state == "active" && price.Layer == "regular" {
				overrides[price.Scope.Key()] = true
			}
			entries = append(entries, bookEntry(price, state))
		}
		for _, change := range changes {
			if change.ResourceID != model.ID && change.ResourceID != "*" {
				continue
			}
			entry := gin.H{"kind": change.Kind, "status": change.State, "effective_at": change.EffectiveAt, "needs_attention": change.ErrorCode != ""}
			switch change.Kind {
			case "listing":
				var flag struct {
					Enabled bool `json:"enabled"`
				}
				if e := json.Unmarshal(change.Payload, &flag); e != nil {
					return nil, e
				}
				entry["enabled"] = flag.Enabled
			case catalog.ModelPricingChangeKind:
				prices, err := change.ModelPricingPrices()
				if err != nil {
					return nil, err
				}
				operations, err := change.ModelPricingOperations()
				if err != nil {
					return nil, err
				}
				for _, price := range prices {
					if price.Scope.SellerID != op.ID {
						continue
					}
					book := bookEntry(price, "scheduled")
					book["change_kind"] = change.Kind
					book["change_id"] = change.ID
					book["operations"] = operations
					entries = append(entries, book)
				}
			}
			pending = append(pending, entry)
		}
		v["price_books"], v["pending_changes"] = entries, pending
		if includeInheritance {
			inherited, err := a.inheritedModelPrices(ctx, op, model, names, overrides, now, pricedScopes)
			if err != nil {
				return nil, err
			}
			v["inherited_prices"] = inherited
		}
		v["priced_scopes"] = pricedScopes
		items = append(items, entity(model.ID, view.Status, int64(model.Version), v))
	}
	return items, nil
}

func (a *Application) preparedPricingModel(ctx context.Context, current catalog.PublicModel) (catalog.PublicModel, error) {
	return a.Catalog.PreparedBillingModel(ctx, current)
}

func workspaceBilling(model catalog.PublicModel) map[modelruntime.Operation]modelruntime.BillingProfile {
	profiles := make(map[modelruntime.Operation]modelruntime.BillingProfile, len(model.Capabilities))
	for _, ability := range model.Capabilities {
		profile, exists := model.Billing[ability.Operation]
		if !exists {
			profile = modelruntime.DefaultBilling(ability.Operation)
		}
		profiles[ability.Operation] = profile
	}
	return profiles
}
