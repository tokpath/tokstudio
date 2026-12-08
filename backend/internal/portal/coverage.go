package portal

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type priceCheck struct {
	PriceID, OperatorID, Status string
	Snapshot                    json.RawMessage `gorm:"type:jsonb"`
	ErrorCode                   string
	CheckedAt                   time.Time
}

func (priceCheck) TableName() string { return "portal_price_checks" }

// Price publication must survive a newly discovered coverage gap. Every exact
// affected responsibility gets a persistent result and failed checks have a
// durable retry; no existing grant is rewritten or deleted.
func (a *Application) pricePublished(ctx context.Context, tx *gorm.DB, v catalog.PriceVersion) error {
	if _, e := a.recheckPrice(ctx, tx, v); e != nil {
		return e
	}
	payload, _ := json.Marshal(v)
	_, e := a.Jobs.EnqueueTx(tx, jobs.Input{Queue: "portal-price-check", Kind: "coverage", BusinessKey: v.ID, Payload: payload, MaxAttempts: 20})
	return e
}
func (a *Application) recheckPrice(ctx context.Context, tx *gorm.DB, v catalog.PriceVersion) (bool, error) {
	// Traversal runs as a trusted system task, scoped to each operator's own
	// coverage records. Current sales-space incidents are handled by risk rules.
	pending := []string{a.Installation.OperatorID}
	operators := []string{}
	for len(pending) > 0 {
		id := pending[0]
		pending = pending[1:]
		operators = append(operators, id)
		children, e := a.Organization.Children(ctx, tx, id)
		if e != nil {
			return false, e
		}
		for _, child := range children {
			pending = append(pending, child.ID)
		}
	}
	allReady := true
	for _, operator := range operators {
		point := "coverage_" + strings.ReplaceAll(operator, "-", "")
		if e := tx.SavePoint(point).Error; e != nil {
			return false, e
		}
		snapshot, e := a.Cooperation.Coverage(ctx, tx, operator, v.EffectiveAt)
		status, code := "ready", ""
		if e != nil {
			if rollback := tx.RollbackTo(point).Error; rollback != nil {
				return false, rollback
			}
			status = "recheck_required"
			code = "coverage_dependency_unavailable"
			allReady = false
		} else if snapshot.HasUpstream && snapshot.Space.Sign() < 0 {
			status = "gap"
			code = "insufficient_sales_space"
		}
		raw, _ := json.Marshal(snapshot)
		row := priceCheck{PriceID: v.ID, OperatorID: operator, Status: status, Snapshot: raw, ErrorCode: code, CheckedAt: time.Now().UTC()}
		if e := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "price_id"}, {Name: "operator_id"}}, DoUpdates: clause.AssignmentColumns([]string{"status", "snapshot", "error_code", "checked_at"})}).Create(&row).Error; e != nil {
			return false, e
		}
	}
	return allReady, nil
}
func (a *Application) RunPriceChecks(ctx context.Context, owner string, limit int) error {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	for i := 0; i < limit; i++ {
		claimed, e := a.Jobs.Claim(ctx, "portal-price-check", owner, 30*time.Second, 1)
		if e != nil {
			return e
		}
		if len(claimed) == 0 {
			return nil
		}
		job := claimed[0]
		var v catalog.PriceVersion
		e = json.Unmarshal(job.Payload, &v)
		ready := false
		if e == nil {
			e = a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error { var err error; ready, err = a.recheckPrice(ctx, tx, v); return err })
		}
		if e != nil || !ready {
			_ = a.Jobs.Fail(ctx, job.ID, owner, job.Fence, "coverage recheck requires dependency recovery")
			continue
		}
		if e = a.Jobs.Complete(ctx, job.ID, owner, job.Fence); e != nil {
			return e
		}
	}
	return nil
}

var _ cooperation.CoverageSnapshot

// Changes are applied provisionally in the controller transaction. A retail
// listing belongs only to its operator; it does not change a child's listing or
// authorization. Global model and inherited authorization changes also check
// descendants whose service can be affected.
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
	start := change.OperatorID
	if change.Kind == "authorization" {
		var flag struct {
			BuyerID string `json:"buyer_id"`
		}
		if json.Unmarshal(change.Payload, &flag) != nil || flag.BuyerID == "" {
			return catalog.ErrInvalidInput
		}
		start = flag.BuyerID
	}
	operators := []string{start}
	if change.Kind != "listing" {
		var e error
		operators, e = a.Organization.CatalogNotificationOperators(ctx, tx, start)
		if e != nil {
			return e
		}
	}
	for _, op := range operators {
		if validatePrices {
			if e := a.validateServingModelPrices(ctx, tx, op, change.ResourceID, change.EffectiveAt, plannedOperations); e != nil {
				return e
			}
		}
		_, e := a.Cooperation.Coverage(ctx, tx, op, change.EffectiveAt)
		if e != nil {
			return e
		}
	}
	// Configuration may reveal a coverage gap after stock was purchased. Keep
	// paid rights, allow setup to finish, alert the responsible operator and let
	// admission/new-sale checks enforce real balances and remaining capacity.
	if change.ID != "" && change.Kind != catalog.ModelPricingChangeKind {
		return a.pricePublished(ctx, tx, catalog.PriceVersion{ID: "catalog:" + change.ID, EffectiveAt: change.EffectiveAt})
	}
	return nil
}

// A live retailer keeps its old measuring contract until both its retail book
// and the supply chain can price the replacement. Disabled/unlisted services
// can still be configured freely before opening. Configured cache-write prices
// use the token unit, and omitted prices use the accepted book's fallback.
func (a *Application) validateServingModelPrices(ctx context.Context, tx *gorm.DB, operator, modelID string, at time.Time, operations map[modelruntime.Operation]bool) error {
	state, e := a.Organization.GetBusinessStatus(ctx, tx, operator)
	if e != nil || !state.ModelUsage {
		return e
	}
	cat := a.Catalog.WithDB(tx)
	models, e := cat.AvailableModels(ctx, operator, true)
	if e != nil {
		return e
	}
	for _, model := range models {
		if model.ID != modelID {
			continue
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
				break
			}
		}
		scopes := []catalog.PriceScope{{Kind: "retail", SellerID: operator}}
		current := operator
		for {
			op, err := a.Organization.GetOperator(ctx, tx, current)
			if err != nil {
				return err
			}
			if op.ParentOperatorID == nil {
				break
			}
			scopes = append(scopes, catalog.PriceScope{Kind: "supply", SellerID: *op.ParentOperatorID, BuyerID: current})
			current = *op.ParentOperatorID
		}
		for _, scope := range scopes {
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
		}
		break
	}
	return nil
}
