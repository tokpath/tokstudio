package portal

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"path"
	"slices"
	"strings"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
)

// RefreshOfficialPoolPrices reconciles complete offers after a directory sync,
// including one whose feed version stayed the same.
func (a *Application) RefreshOfficialPoolPrices(ctx context.Context) error {
	return a.refreshOfficialPoolPrices(ctx, a.DB, false, nil)
}

func (a *Application) refreshOfficialPoolPrices(ctx context.Context, db *gorm.DB, cachedFX bool, ids []string) error {
	if a.CatalogChanges == nil {
		return nil
	}
	store := a.Catalog.WithDB(db)
	revision, err := store.Revision(ctx)
	if err != nil {
		return err
	}
	prices, err := a.officialPoolPrices(ctx, store, cachedFX, ids)
	if err != nil {
		return err
	}
	controller := *a.CatalogChanges
	controller.Catalog = store
	return controller.RefreshOfficialModelPrices(ctx, a.Installation.OperatorID, revision, prices)
}

func (a *Application) officialPoolPrices(ctx context.Context, store catalog.CommerceCatalog, cachedFX bool, ids []string) ([]catalog.OfficialModelPrice, error) {
	var models []catalog.PublicModel
	if ids == nil {
		var err error
		models, err = store.PricingModelsPage(ctx, a.Installation.OperatorID, "", "", "", "", -1)
		if err != nil {
			return nil, err
		}
		ids = make([]string, 0, len(models))
		for _, model := range models {
			ids = append(ids, model.ID)
		}
	} else {
		for _, id := range ids {
			model, err := store.PublicModel(ctx, id)
			if err != nil {
				return nil, err
			}
			models = append(models, model)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	offers, err := officialPricingOffers(ctx, store.DB, ids)
	if err != nil || len(offers) == 0 {
		return nil, err
	}
	settings, err := ledger.GetMonetary(ctx, store.DB)
	if err != nil {
		return nil, err
	}
	if settings.Status != "locked" || settings.AtgPerUnit.Sign() <= 0 || a.Payments == nil {
		return nil, nil
	}
	fx := map[string]ledger.Decimal{}
	prices := make([]catalog.OfficialModelPrice, 0, len(models))
	for _, model := range models {
		offer, exists := offers[model.ID]
		if !exists {
			continue
		}
		rule, complete := officialPriceRule(model, offer)
		if !complete {
			continue
		}
		rate, exists := fx[offer.Pricing.Currency]
		if !exists {
			rate, err = a.Payments.WithDB(store.DB).ReferenceExchangeRate(ctx, offer.Pricing.Currency, settings.Currency, cachedFX)
			if err != nil && !errors.Is(err, payments.ErrQuoteUnavailable) {
				return nil, err
			}
			fx[offer.Pricing.Currency] = rate
		}
		if rate.Sign() <= 0 {
			continue
		}
		factor := new(big.Rat).Mul(rate.Rat(), settings.AtgPerUnit.Rat())
		prices = append(prices, catalog.OfficialModelPrice{
			ModelID: model.ID, ModelVersion: model.Version, Provider: offer.Provider, OfficialModel: offer.ID,
			SourceVersion: offer.Version, Rule: rule, FactorNumerator: factor.Num().String(), FactorDenominator: factor.Denom().String(),
		})
	}
	return prices, nil
}

// Existing models without a saved first-party identity use the same
// unambiguous enabled-route reference as the pricing editor.
func officialPricingOffers(ctx context.Context, db *gorm.DB, ids []string) (map[string]modelpricing.DirectoryModel, error) {
	var rows []struct {
		ID         string
		Definition json.RawMessage
		Version    string
	}
	err := db.WithContext(ctx).Raw(`
WITH bindings AS (
 SELECT u.public_model_id,s.definition->>'reference_provider' AS provider,s.definition->>'reference_model' AS model
 FROM tokenhub_upstreams u LEFT JOIN tokenhub_supplier_models s ON s.id=u.definition->>'supplier_model_id'
 WHERE u.public_model_id IN ? AND u.definition->>'enabled'='true' AND COALESCE(u.definition->>'route_detached','false')='false'
), refs AS (
 SELECT public_model_id,min(provider) AS provider,min(model) AS model FROM bindings GROUP BY public_model_id
 HAVING count(*)=count(NULLIF(provider,'')) AND count(*)=count(NULLIF(model,'')) AND min(provider)=max(provider) AND min(model)=max(model)
)
SELECT m.id,d.definition,settings.version FROM tokenhub_public_models m
LEFT JOIN refs r ON r.public_model_id=m.id
JOIN model_directory_rows d ON d.provider=COALESCE(NULLIF(m.definition->>'official_provider',''),r.provider)
 AND d.model_id=COALESCE(NULLIF(m.definition->>'official_model',''),r.model)
CROSS JOIN model_directory_settings settings
WHERE m.id IN ? AND m.archived_at IS NULL AND settings.id='platform'`, ids, ids).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]modelpricing.DirectoryModel, len(rows))
	for _, row := range rows {
		var offer modelpricing.DirectoryModel
		if err := json.Unmarshal(row.Definition, &offer); err != nil {
			return nil, err
		}
		offer.Version = row.Version
		out[row.ID] = offer
	}
	return out, nil
}

func officialPriceRule(model catalog.PublicModel, offer modelpricing.DirectoryModel) (catalog.PriceRule, bool) {
	if offer.Pricing.Currency == "" || len(offer.Pricing.Base) == 0 || len(model.Capabilities) == 0 {
		return catalog.PriceRule{}, false
	}
	operations := supplierDirectoryOperations(offer, supplierDirectoryAdapter(offer.Provider), path.Base(strings.ToLower(offer.ID)))
	text := slices.Contains(operations, modelruntime.Chat) || slices.Contains(operations, modelruntime.Responses)
	for _, capability := range model.Capabilities {
		operation := capability.Operation
		if !slices.Contains(operations, operation) && !(text && (operation == modelruntime.Chat || operation == modelruntime.Responses)) {
			return catalog.PriceRule{}, false
		}
	}
	rule := catalog.PriceRule{Mode: "manual"}
	ratesByKey := make(map[string]ledger.Decimal)
	meters := model.BillingComponents()
	for _, meter := range meters {
		// The v1 directory only quotes per-million-token dimensions. A media
		// unit needs a matching published rate before it can be inherited.
		if meter.Unit != "token" || meter.Per != "1000000" {
			return catalog.PriceRule{}, false
		}
		rate, known := directoryRateForMeter(offer.Pricing.Base, meter)
		if !known {
			if modelruntime.IsCacheWriteComponent(meter.Key) {
				continue
			}
			return catalog.PriceRule{}, false
		}
		ratesByKey[meter.Key] = rate
		rule.Components = append(rule.Components, catalog.ComponentRate{Key: meter.Key, Unit: meter.Unit, Per: meter.Per, Rate: rate.String()})
	}
	var previous map[string]string
	for _, source := range offer.Pricing.Tiers {
		fields := maps.Clone(offer.Pricing.Base)
		maps.Copy(fields, source.Rates)
		tier := catalog.ContextPriceTier{AboveInputTokens: source.AboveInputTokens, Rates: map[string]string{}}
		for _, meter := range meters {
			base, priced := ratesByKey[meter.Key]
			rate, known := directoryRateForMeter(fields, meter)
			if !priced {
				if known {
					return catalog.PriceRule{}, false
				}
				continue
			}
			if !known {
				return catalog.PriceRule{}, false
			}
			if rate.Cmp(base) != 0 {
				tier.Rates[meter.Key] = rate.String()
			}
		}
		if !maps.Equal(previous, tier.Rates) {
			rule.ContextTiers = append(rule.ContextTiers, tier)
			previous = tier.Rates
		}
	}
	return rule, len(rule.Components) > 0
}
