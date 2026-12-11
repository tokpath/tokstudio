package catalog

import (
	"context"
	"maps"
	"strings"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

const BifrostImagePricePrefix = "bifrost-image:"

// BifrostImageBillingModel replaces the system's count-based image default
// for the first quote. An explicit measuring contract remains authoritative.
func BifrostImageBillingModel(model PublicModel) (PublicModel, bool) {
	if model.BillingCustomized {
		return model, false
	}
	profile := modelruntime.BillingProfile{
		Input: []modelruntime.BillingItem{
			{Modality: "text", Template: "tokens"},
			{Modality: "image", Template: "tokens"},
		},
		Output: []modelruntime.BillingItem{{Modality: "image", Template: "tokens"}},
	}
	var billing map[modelruntime.Operation]modelruntime.BillingProfile
	for _, capability := range model.Capabilities {
		op := capability.Operation
		if op != modelruntime.Image && op != modelruntime.ImageEdit {
			continue
		}
		current := model.billingProfile(op)
		if len(current.Input) != 0 || len(current.Output) != 1 {
			continue
		}
		output := current.Output[0]
		if output.Modality != "image" || output.Template != "images" || len(output.Variants) != 0 || len(output.CacheWrite) != 0 {
			continue
		}
		if billing == nil {
			billing = maps.Clone(model.Billing)
			if billing == nil {
				billing = make(map[modelruntime.Operation]modelruntime.BillingProfile)
			}
		}
		billing[op] = profile
	}
	if billing == nil {
		return model, false
	}
	model.Billing = billing
	return model, true
}

func (p OfficialModelPrice) fromBifrostImage() bool {
	return strings.HasPrefix(p.SourceVersion, BifrostImagePricePrefix)
}

// A sheet fallback must never replace another official source or introduce a
// new measuring contract after a model has had a price or a template override.
func (s CommerceCatalog) canRefreshBifrostImagePrice(ctx context.Context, model PublicModel, price OfficialModelPrice, adoptingBilling bool) (bool, error) {
	var blocked bool
	err := s.DB.WithContext(ctx).Raw(`SELECT
		EXISTS(SELECT 1 FROM tokenhub_official_model_prices p WHERE p.public_model_id=? AND
			(? OR NOT COALESCE(starts_with(p.definition->>'source_version',?),false)
			 OR p.definition->>'provider' IS DISTINCT FROM ? OR p.definition->>'official_model' IS DISTINCT FROM ?))
		OR EXISTS(SELECT 1 FROM tokenhub_catalog_changes c WHERE c.resource_id=? AND (
			(c.state IN ('announcing','announced') AND (c.kind='price' OR (c.kind IN ('model','model_pricing') AND c.expected_version=?)))
			OR (? AND c.kind='model' AND c.state='applied' AND jsonb_typeof(c.payload->'billing')='object' AND c.payload->'billing'<>'{}'::jsonb)))
		OR (? AND EXISTS(SELECT 1 FROM tokenhub_model_price_versions p WHERE p.public_model_id=?))`,
		model.ID, adoptingBilling, BifrostImagePricePrefix, price.Provider, price.OfficialModel,
		model.ID, model.Version, adoptingBilling, adoptingBilling, model.ID).Scan(&blocked).Error
	return !blocked, err
}
