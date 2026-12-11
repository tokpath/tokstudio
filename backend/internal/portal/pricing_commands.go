package portal

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (a *Application) publishPoolPriceCommand(ctx context.Context, tx *gorm.DB, op organization.Operator, controller catalog.ChangeController, action string, raw json.RawMessage) (any, error) {
	var in struct {
		PoolID      string                    `json:"pool_id"`
		ModelID     string                    `json:"model_id"`
		Expected    *uint64                   `json:"expected_version"`
		Targets     []catalog.PoolPriceTarget `json:"targets"`
		EffectiveAt time.Time                 `json:"effective_at"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Expected == nil || len(in.Targets) == 0 {
		return nil, catalog.ErrInvalidInput
	}
	if action == "pool_pricing" {
		if !validModelPoolID(in.PoolID) || in.ModelID != "" {
			return nil, catalog.ErrInvalidInput
		}
		id, changed, err := controller.PublishPoolPricing(ctx, op.ID, in.PoolID, *in.Expected, in.Targets, in.EffectiveAt)
		if err != nil {
			return nil, err
		}
		models, err := controller.Catalog.PricingModelsPage(ctx, op.ID, in.PoolID, "", "", "", -1)
		if err != nil {
			return nil, err
		}
		ids := make([]string, 0, len(models))
		for _, model := range models {
			ids = append(ids, model.ID)
		}
		if err := a.refreshOfficialPoolPrices(ctx, tx, true, ids); err != nil {
			return nil, err
		}
		if changed {
			return commandResult(id, "published"), nil
		}
		return commandResult(id, "unchanged"), nil
	}
	if in.PoolID != "" || in.ModelID == "" {
		return nil, catalog.ErrInvalidInput
	}
	buyers := make([]string, 0, len(in.Targets))
	for _, target := range in.Targets {
		if target.Multiplier != "" {
			return nil, catalog.ErrInvalidInput
		}
		buyers = append(buyers, target.BuyerID)
	}
	id, changed, err := controller.RestorePoolPricing(ctx, op.ID, in.ModelID, *in.Expected, buyers, in.EffectiveAt)
	if err != nil {
		return nil, err
	}
	if changed {
		return commandResult(id, "published"), nil
	}
	return commandResult(id, "unchanged"), nil
}

func (a *Application) publishModelPricing(ctx context.Context, tx *gorm.DB, op organization.Operator, actor string, controller catalog.ChangeController, in catalog.ModelPricingPublication, billing *modelruntime.BillingProfile, book *catalog.PriceVersion, books []catalog.PriceVersion) (any, error) {
	if in.ModelID == "" || in.ModelID == "*" || in.ExpectedVersion == 0 ||
		book != nil && books != nil || books != nil && len(books) == 0 ||
		billing == nil && (book == nil && books == nil || in.Operations != nil) ||
		billing != nil && len(in.Operations) == 0 {
		return nil, catalog.ErrInvalidInput
	}
	canEditBilling := a.canEditBillingTemplates(ctx, tx, actor, op.ID)
	if billing != nil {
		if !canEditBilling {
			return nil, catalog.ErrCatalogForbidden
		}
		in.Billing = *billing
	}
	if book == nil && books == nil {
		return a.publishBillingTemplates(ctx, op.ID, controller, in)
	}
	if book != nil {
		books = []catalog.PriceVersion{*book}
	}
	prices := make([]catalog.PriceVersion, len(books))
	for i, draft := range books {
		if draft.ModelID != "" && draft.ModelID != in.ModelID || !draft.EffectiveAt.IsZero() && !draft.EffectiveAt.Equal(in.EffectiveAt) {
			return nil, catalog.ErrInvalidInput
		}
		if draft.ID != "" {
			if _, err := uuid.Parse(draft.ID); err != nil {
				return nil, catalog.ErrInvalidInput
			}
		}
		price, err := operatorPrice(op, draft)
		if err != nil {
			return nil, err
		}
		price.ModelID, price.EffectiveAt = in.ModelID, in.EffectiveAt
		prices[i] = price
	}
	if billing != nil {
		in.Prices = prices
		change, err := controller.PublishModelPricing(ctx, op.ID, in)
		return commandResult(change.ID, change.State), err
	}
	if err := catalog.ValidateModelPriceBatch(prices); err != nil {
		return nil, err
	}

	// The outer command transaction keeps the exclusive lock through PublishPrice.
	if _, err := controller.Catalog.LockRevisionForWrite(ctx); err != nil {
		return nil, err
	}
	models, err := controller.Catalog.PricingModels(ctx, op.ID, in.ModelID)
	if err != nil {
		return nil, err
	}
	for _, model := range models {
		if model.ID == in.ModelID {
			if model.Version != in.ExpectedVersion {
				return nil, catalog.ErrCatalogVersion
			}
			if !canEditBilling {
				ctx = catalog.WithoutResolutionChanges(ctx)
			}
			if book != nil {
				return a.publishModelPrice(ctx, op.ID, controller, prices[0], in.Evidence)
			}
			return publishPriceBatch(ctx, tx, op.ID, controller, prices, in.Evidence)
		}
	}
	return nil, catalog.ErrCatalogForbidden
}

func publishPriceBatch(ctx context.Context, tx *gorm.DB, operator string, controller catalog.ChangeController, prices []catalog.PriceVersion, evidence string) (any, error) {
	if controller.ValidateCoverage == nil {
		return nil, catalog.ErrCatalogForbidden
	}
	effective := prices[0].EffectiveAt.UTC().Truncate(time.Microsecond)
	chosenTime := !effective.IsZero()
	if !chosenTime {
		effective = time.Now().UTC().Truncate(time.Microsecond)
	}
	history := make([]bool, len(prices))
	for i, price := range prices {
		exists, err := controller.Catalog.HasPriceHistory(ctx, price.Scope, price.ModelID)
		if err != nil {
			return nil, err
		}
		if !chosenTime && (exists || price.Layer == "promotion") {
			return nil, catalog.ErrEffectiveTimeRequired
		}
		history[i] = exists
	}

	// The command owns the transaction. Check coverage against the full batch
	// after each insertion has passed the normal price and notice checks.
	published := make([]catalog.PriceVersion, 0, len(prices))
	validateCoverage := controller.ValidateCoverage
	controller.ValidateCoverage = func(_ context.Context, _ *gorm.DB, price catalog.PriceVersion) error {
		published = append(published, price)
		return nil
	}
	for i, price := range prices {
		price.EffectiveAt, price.Published, price.NoticeID = effective, true, ""
		if history[i] {
			if _, err := controller.SchedulePrice(ctx, operator, price, evidence); err != nil {
				return nil, err
			}
		} else if err := controller.Catalog.PublishPrice(ctx, operator, price, controller.ValidateCoverage); err != nil {
			return nil, err
		}
	}
	for _, price := range published {
		if err := validateCoverage(ctx, tx, price); err != nil {
			return nil, err
		}
	}
	return commandResult(prices[0].ID, "published"), nil
}

func (a *Application) publishBillingTemplates(ctx context.Context, operator string, controller catalog.ChangeController, in catalog.ModelPricingPublication) (any, error) {
	if _, err := controller.Catalog.LockRevisionForWrite(ctx); err != nil {
		return nil, err
	}
	model, err := controller.Catalog.PublicModel(ctx, in.ModelID)
	if err != nil {
		return nil, err
	}
	if model.Version != in.ExpectedVersion {
		return nil, catalog.ErrCatalogVersion
	}
	model, err = controller.Catalog.PreparedBillingModel(ctx, model)
	if err != nil {
		return nil, err
	}
	if err = catalog.ApplyModelPricingProfile(&model, in.Operations, in.Billing); err != nil {
		return nil, err
	}
	if in.EffectiveAt.IsZero() {
		err = controller.Catalog.SavePublicModel(ctx, operator, model, in.ExpectedVersion)
		if errors.Is(err, catalog.ErrChangeNotice) {
			return nil, catalog.ErrEffectiveTimeRequired
		}
		if err == nil {
			err = a.refreshOfficialPoolPrices(ctx, controller.Catalog.DB, true, []string{model.ID})
		}
		return commandResult(model.ID, "saved"), err
	}
	change, err := controller.SchedulePublicModel(ctx, operator, model, in.ExpectedVersion, in.EffectiveAt, in.Evidence)
	return commandResult(change.ID, change.State), err
}

func operatorPrice(op organization.Operator, price catalog.PriceVersion) (catalog.PriceVersion, error) {
	if price.PoolID != "" || price.Official || price.Rule.Mode != "manual" && price.Rule.Mode != "follow" {
		return price, catalog.ErrInvalidInput
	}
	if price.Scope.SellerID == "" {
		price.Scope.SellerID = op.ID
	}
	if price.Scope.SellerID != op.ID || price.Scope.Kind == "supplier" {
		return price, catalog.ErrCatalogForbidden
	}
	if price.ID == "" {
		price.ID = uuid.NewString()
	}
	if price.Rule.Mode == "follow" {
		if op.ParentOperatorID == nil {
			return price, catalog.ErrCatalogForbidden
		}
		price.Rule.Follow = &catalog.PriceScope{Kind: "supply", SellerID: *op.ParentOperatorID, BuyerID: op.ID}
	}
	return price, nil
}

func (a *Application) publishModelPrice(ctx context.Context, operator string, controller catalog.ChangeController, price catalog.PriceVersion, evidence string) (any, error) {
	chosenTime := !price.EffectiveAt.IsZero()
	if price.Layer == "promotion" && !chosenTime {
		return nil, catalog.ErrEffectiveTimeRequired
	}
	hasPrice, err := controller.Catalog.HasPriceHistory(ctx, price.Scope, price.ModelID)
	if err != nil {
		return nil, err
	}
	if !hasPrice && price.Layer == "regular" {
		price.EffectiveAt = time.Now().UTC()
	} else if !chosenTime {
		return nil, catalog.ErrEffectiveTimeRequired
	}
	price.Published, price.NoticeID = true, ""
	err = controller.Catalog.PublishPrice(ctx, operator, price, a.pricePublished)
	if err == nil || !errors.Is(err, catalog.ErrChangeNotice) {
		return commandResult(price.ID, "published"), err
	}
	if !chosenTime {
		return nil, catalog.ErrEffectiveTimeRequired
	}
	change, err := controller.SchedulePrice(ctx, operator, price, evidence)
	return commandResult(change.ID, change.State), err
}
