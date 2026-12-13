package portal

import (
	"context"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

func (a *Application) validateCatalogChange(ctx context.Context, tx *gorm.DB, change catalog.CatalogChange) error {
	validatePrices := change.Kind == "model" || change.Kind == catalog.ModelPricingChangeKind
	var plannedOperations map[modelruntime.Operation]bool
	if change.Kind == "model" || change.Kind == catalog.ModelPricingChangeKind {
		if !change.PublishesOfficialModelPrice() {
			if err := a.refreshOfficialPoolPrices(ctx, tx, true, []string{change.ResourceID}); err != nil {
				return err
			}
		}
		planned, err := change.PlannedBillingModel()
		if err != nil {
			return err
		}
		if planned.CapabilityMode == catalog.PublicCapabilitiesFromRoute {
			// A capability-only change keeps the measuring contract. A separate
			// billing plan validates the operations recorded when it was announced.
			validatePrices = change.Kind != "model" || planned.Billing != nil
			plannedOperations = make(map[modelruntime.Operation]bool, len(planned.Capabilities))
			for _, capability := range planned.Capabilities {
				plannedOperations[capability.Operation] = true
			}
		}
	}
	if !validatePrices {
		return nil
	}
	return a.validateServingModelPrices(ctx, tx, change.ResourceID, change.EffectiveAt, plannedOperations)
}

// Preserve the last billable template until the new price can cover the same enabled operations.
func (a *Application) validateServingModelPrices(ctx context.Context, tx *gorm.DB, modelID string, at time.Time, operations map[modelruntime.Operation]bool) error {
	cat := a.Catalog.WithDB(tx)
	model, err := cat.PublicModel(ctx, modelID)
	if err != nil {
		return err
	}
	if !model.Enabled || model.ArchivedAt != nil {
		return nil
	}
	var live bool
	if err := tx.WithContext(ctx).Raw("SELECT EXISTS (SELECT 1 FROM tokenhub_model_pool_listings WHERE pool_id=? AND enabled)", model.PoolID).Scan(&live).Error; err != nil || !live {
		return err
	}
	if operations != nil {
		var planned []modelruntime.Capability
		for _, capability := range model.Capabilities {
			if operations[capability.Operation] {
				planned = append(planned, capability)
			}
		}
		model.Capabilities = planned
		if len(planned) == 0 {
			return nil
		}
	}
	scope := cat.ServiceScope()
	price, err := (catalog.PriceResolver{Source: cat}).Resolve(ctx, scope, modelID, at)
	if err != nil {
		return err
	}
	units := map[string]string{}
	for _, rate := range price.Components {
		units[rate.Key] = rate.Unit
	}
	for _, meter := range model.BillingComponents() {
		if modelruntime.IsCacheWriteComponent(meter.Key) {
			if unit, exists := units[meter.Key]; exists && unit != meter.Unit {
				return catalog.ErrPriceUnavailable
			}
			continue
		}
		if strings.HasPrefix(meter.Key, "cache") {
			continue
		}
		key, _, _ := strings.Cut(meter.Key, ":")
		if units[meter.Key] != meter.Unit && units[key] != meter.Unit {
			return catalog.ErrPriceUnavailable
		}
	}
	return nil
}
