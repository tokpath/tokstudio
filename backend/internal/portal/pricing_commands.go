package portal

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (a *Application) publishModelPricing(ctx context.Context, tx *gorm.DB, op organization.Operator, actor string, controller catalog.ChangeController, in catalog.ModelPricingPublication, billing *modelruntime.BillingProfile, book *catalog.PriceVersion) (any, error) {
	if in.ModelID == "" || in.ExpectedVersion == 0 || billing == nil && (book == nil || in.Operations != nil) ||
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
	if book == nil {
		return publishBillingTemplates(ctx, op.ID, controller, in)
	}
	if book.ModelID != "" && book.ModelID != in.ModelID || !book.EffectiveAt.IsZero() && !book.EffectiveAt.Equal(in.EffectiveAt) {
		return nil, catalog.ErrInvalidInput
	}
	if book.ID != "" {
		if _, err := uuid.Parse(book.ID); err != nil {
			return nil, catalog.ErrInvalidInput
		}
	}
	price, err := operatorPrice(op, *book)
	if err != nil {
		return nil, err
	}
	price.ModelID, price.EffectiveAt = in.ModelID, in.EffectiveAt
	if billing != nil {
		in.Price = price
		change, err := controller.PublishModelPricing(ctx, op.ID, in)
		return commandResult(change.ID, change.State), err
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
			return a.publishModelPrice(ctx, op.ID, controller, price, in.Evidence)
		}
	}
	return nil, catalog.ErrCatalogForbidden
}

func publishBillingTemplates(ctx context.Context, operator string, controller catalog.ChangeController, in catalog.ModelPricingPublication) (any, error) {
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
		return commandResult(model.ID, "saved"), err
	}
	change, err := controller.SchedulePublicModel(ctx, operator, model, in.ExpectedVersion, in.EffectiveAt, in.Evidence)
	return commandResult(change.ID, change.State), err
}

func operatorPrice(op organization.Operator, price catalog.PriceVersion) (catalog.PriceVersion, error) {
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
