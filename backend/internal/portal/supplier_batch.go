package portal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

type supplierModelBatchRow struct {
	Model             string   `json:"model"`
	Adapter           string   `json:"adapter"`
	Operations        []string `json:"operations"`
	Streaming         []string `json:"streaming_operations"`
	ReferenceProvider string   `json:"reference_provider"`
	ReferenceModel    string   `json:"reference_model"`
}

type supplierModelBatchInput struct {
	ConnectionID    string                  `json:"connection_id"`
	Name            string                  `json:"name"`
	BaseURL         string                  `json:"base_url"`
	APIKey          string                  `json:"api_key"`
	Adapter         string                  `json:"adapter"`
	ExpectedVersion *uint64                 `json:"expected_version"`
	Models          []supplierModelBatchRow `json:"models"`
}

func (a *Application) saveSupplierModelBatch(c *gin.Context) {
	operator, _, ok := a.staffScope(c, "providers")
	if !ok {
		return
	}
	var in supplierModelBatchInput
	if !body(c, &in) {
		return
	}
	ctx := c.Request.Context()
	raw, err := a.command(c, "save-supplier-model-batch:"+operator.ID, in, func(tx *gorm.DB) (any, error) {
		if len(in.Models) == 0 || len(in.Models) > catalog.MaxSupplierModelBatch {
			return nil, catalog.ErrInvalidInput
		}
		if strings.TrimSpace(in.BaseURL) != "" {
			adapter := in.Adapter
			if adapter == "" {
				adapter = in.Models[0].Adapter
			}
			base, _, err := catalog.NormalizeSupplierConnectionURL(in.BaseURL, adapter)
			if err != nil {
				return nil, err
			}
			checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			if err := a.guardEndpoint(checkCtx, base); err != nil {
				return nil, errSupplierDestination
			}
		}
		models := make([]catalog.SupplierModel, 0, len(in.Models))
		pricing := *a.ModelPricing
		pricing.DB = tx
		for _, row := range in.Models {
			model, err := prepareSupplierBatchModel(ctx, &pricing, row)
			if err != nil {
				return nil, err
			}
			models = append(models, model)
		}
		return a.Catalog.WithDB(tx).SaveSupplierModelBatch(ctx, operator.ID, catalog.SupplierModelBatchOptions{
			ConnectionID: strings.TrimSpace(in.ConnectionID), Name: in.Name, BaseURL: in.BaseURL, APIKey: in.APIKey,
			Adapter: strings.TrimSpace(in.Adapter), ExpectedVersion: in.ExpectedVersion, Models: models,
		})
	})
	supplierConnectionResponse(c, raw, err)
}

func prepareSupplierBatchModel(ctx context.Context, pricing *modelpricing.Service, row supplierModelBatchRow) (catalog.SupplierModel, error) {
	var model catalog.SupplierModel
	model.Provider = strings.TrimSpace(row.Adapter)
	row.ReferenceProvider, row.ReferenceModel = strings.TrimSpace(row.ReferenceProvider), strings.TrimSpace(row.ReferenceModel)
	if (row.ReferenceProvider == "") != (row.ReferenceModel == "") {
		return model, catalog.ErrInvalidInput
	}
	upstream := strings.TrimSpace(row.Model)
	if upstream == "" {
		upstream = row.ReferenceModel
	}
	model.Model = catalog.SupplierRuntimeModel(model.Provider, upstream)
	model.SourceModel = upstream
	if model.Model == "" || len(row.Operations) == 0 || len(row.Operations) > 10 || len(row.Streaming) > 10 {
		return model, catalog.ErrInvalidInput
	}
	streaming := make(map[modelruntime.Operation]bool, len(row.Streaming))
	for _, value := range row.Streaming {
		operation := supplierOperation(value)
		if !catalog.SupplierAdapterSupportsStreaming(model.Provider, operation) ||
			strings.EqualFold(strings.TrimSpace(value), "messages") && model.Provider != "anthropic" {
			return model, catalog.ErrInvalidInput
		}
		streaming[operation] = true
	}
	for _, value := range row.Operations {
		operation := supplierOperation(value)
		if !catalog.SupplierAdapterSupports(model.Provider, operation) ||
			strings.EqualFold(strings.TrimSpace(value), "messages") && model.Provider != "anthropic" {
			return model, catalog.ErrInvalidInput
		}
		model.Capabilities = append(model.Capabilities, modelruntime.Capability{Operation: operation, Streaming: streaming[operation]})
	}
	for operation := range streaming {
		if !slices.ContainsFunc(model.Capabilities, func(capability modelruntime.Capability) bool { return capability.Operation == operation }) {
			return model, catalog.ErrInvalidInput
		}
	}
	if row.ReferenceModel == "" {
		return model, nil
	}
	ref, err := pricing.DirectoryModel(ctx, row.ReferenceProvider, row.ReferenceModel)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return model, catalog.ErrInvalidInput
	}
	if err != nil {
		return model, err
	}
	model.ReferenceProvider, model.ReferenceModel = ref.Provider, ref.ID
	costProvider, costModel := ref.Provider, ref.ID
	if costProvider == "google" {
		costProvider = "gemini"
	}
	if costProvider == "gemini" {
		costModel = strings.TrimPrefix(strings.TrimPrefix(costModel, "google/"), "models/")
	}
	var price modelpricing.Row
	err = pricing.DB.WithContext(ctx).Select("id").Where("provider=? AND model=? AND COALESCE(definition->>'is_deprecated','false')='false'", costProvider, costModel).
		Order("mode,id").Take(&price).Error
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return model, err
	}
	model.PricingReference = price.ID
	return model, nil
}
