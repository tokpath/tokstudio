package portal

import (
	"context"
	"encoding/json"
	"maps"
	"math/big"
	"slices"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

func bifrostImagePricingOffers(ctx context.Context, db *gorm.DB, operator string, identities map[string]officialPricingOffer, models []catalog.PublicModel) (map[string]catalog.OfficialModelPrice, error) {
	modelsByName := make(map[string][]catalog.PublicModel)
	for _, model := range models {
		identity := identities[model.ID]
		name := identity.selectedModel
		switch {
		case identity.selectedProvider == "openai":
		case identity.selectedProvider == "":
			name = identity.routeModel
		default:
			continue
		}
		if name != "" && len(model.Capabilities) > 0 && !slices.ContainsFunc(model.Capabilities, func(cap modelruntime.Capability) bool {
			return !cap.Operation.IsImage()
		}) {
			modelsByName[name] = append(modelsByName[name], model)
		}
	}
	if len(modelsByName) == 0 {
		return nil, nil
	}
	var rows []struct {
		Model, SheetVersion string
		Mode                modelruntime.Operation
		Definition          json.RawMessage
	}
	err := db.WithContext(ctx).Raw(`
		SELECT p.model,p.mode,p.definition,s.sheet_version FROM (
			SELECT model,mode,definition,count(*) OVER(PARTITION BY model) AS matches
			FROM model_pricing_rows WHERE provider='openai' AND model IN ?
				AND COALESCE(definition->>'is_deprecated','false')='false'
		) p CROSS JOIN model_pricing_settings s
		WHERE p.matches=1 AND p.mode IN ('image_generation','image_edit') AND s.id='platform' AND s.sheet_version<>''`,
		slices.Collect(maps.Keys(modelsByName))).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	prices := make(map[string]catalog.OfficialModelPrice)
	var adoptingBilling []string
	for _, row := range rows {
		rates := bifrostImageTokenRates(row.Definition)
		if rates == nil {
			continue
		}
		for _, model := range modelsByName[row.Model] {
			// The sheet's generation rate book also prices image edits
			// when no separate edit quote is present.
			if row.Mode == modelruntime.ImageEdit && slices.ContainsFunc(model.Capabilities, func(cap modelruntime.Capability) bool {
				return cap.Operation == modelruntime.Image
			}) {
				continue
			}
			pricedModel, adopt := catalog.BifrostImageBillingModel(model)
			rule, ok := bifrostImagePriceRule(pricedModel, rates)
			if !ok {
				continue
			}
			prices[model.ID] = catalog.OfficialModelPrice{
				ModelID: model.ID, ModelVersion: model.Version, Provider: "openai", OfficialModel: row.Model,
				SourceVersion: catalog.BifrostImagePricePrefix + row.SheetVersion, SourceURL: modelpricing.BifrostSourceURL,
				Currency: "USD", Rule: rule,
			}
			if adopt && len(model.Billing) > 0 {
				adoptingBilling = append(adoptingBilling, model.ID)
			}
		}
	}
	if len(adoptingBilling) > 0 {
		// The stored template from an older immediate edit can be identical
		// to the default. Its pricing command receipt preserves that choice.
		var edited []string
		if err := db.WithContext(ctx).Table("portal_commands").Distinct("response->>'id'").
			Where("starts_with(scope,?) AND response->>'status'='saved' AND response->>'id' IN ?", "operator:"+operator+":pricing:", adoptingBilling).
			Pluck("response->>'id'", &edited).Error; err != nil {
			return nil, err
		}
		for _, id := range edited {
			delete(prices, id)
		}
	}
	return prices, nil
}

func bifrostImageTokenRates(definition json.RawMessage) map[string]string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(definition, &fields) != nil {
		return nil
	}
	rates := make(map[string]string, 6)
	for meter, field := range map[string]string{
		"input_text_tokens":   "input_cost_per_token",
		"cache_text":          "cache_read_input_token_cost",
		"input_image_tokens":  "input_cost_per_image_token",
		"cache_image":         "cache_read_input_image_token_cost",
		"output_image_tokens": "output_cost_per_image_token",
	} {
		amount, ok := new(big.Rat).SetString(string(fields[field]))
		if !ok || amount.Sign() < 0 {
			return nil
		}
		perMillion, remainder := ledger.Quantize(amount.Mul(amount, big.NewRat(1_000_000, 1)))
		if !perMillion.Valid() || remainder.Sign() != 0 {
			return nil
		}
		rates[meter] = perMillion.String()
	}
	// Existing image-only token contracts can use an aggregate output meter.
	rates["output"] = rates["output_image_tokens"]
	return rates
}

func bifrostImagePriceRule(model catalog.PublicModel, rates map[string]string) (catalog.PriceRule, bool) {
	rule := catalog.PriceRule{Mode: "manual"}
	for _, meter := range model.BillingComponents() {
		rate, exists := rates[meter.Key]
		if !exists || meter.Unit != "token" || meter.Per != "1000000" {
			return catalog.PriceRule{}, false
		}
		rule.Components = append(rule.Components, catalog.ComponentRate{Key: meter.Key, Unit: meter.Unit, Per: meter.Per, Rate: rate})
	}
	return rule, len(rule.Components) != 0
}
