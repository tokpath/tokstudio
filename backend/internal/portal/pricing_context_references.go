package portal

import (
	"context"
	"encoding/json"
	"maps"
	"strings"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

// A public model can route to different supplier models. A price suggestion
// is only meaningful when all enabled routes identify the same official offer.
func (a *Application) pricingContextReferences(ctx context.Context, models []string) (map[string]modelpricing.DirectoryPricing, error) {
	var rows []struct {
		ID      string
		Pricing json.RawMessage
	}
	err := a.DB.WithContext(ctx).Raw(`
WITH bindings AS (
  SELECT u.public_model_id, s.definition->>'reference_provider' AS provider, s.definition->>'reference_model' AS model
  FROM tokenhub_upstreams u
  LEFT JOIN tokenhub_supplier_models s ON s.id=u.definition->>'supplier_model_id'
  WHERE u.public_model_id IN ? AND u.definition->>'enabled'='true' AND COALESCE(u.definition->>'route_detached','false')='false'
), refs AS (
  SELECT public_model_id,min(provider) AS provider,min(model) AS model FROM bindings GROUP BY public_model_id
  HAVING count(*)=count(NULLIF(provider,'')) AND count(*)=count(NULLIF(model,'')) AND min(provider)=max(provider) AND min(model)=max(model)
)
SELECT r.public_model_id AS id, d.definition->'pricing' AS pricing FROM refs r
JOIN model_directory_rows d ON (d.provider,d.model_id)=(r.provider,r.model)
WHERE jsonb_array_length(d.definition->'pricing'->'tiers')>0`, models).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]modelpricing.DirectoryPricing, len(rows))
	for _, row := range rows {
		var price modelpricing.DirectoryPricing
		if err := json.Unmarshal(row.Pricing, &price); err != nil {
			return nil, err
		}
		out[row.ID] = price
	}
	return out, nil
}

func directoryContextRates(pricing modelpricing.DirectoryPricing, meters []modelruntime.BillingComponent) *modelpricing.DirectoryPricing {
	if len(pricing.Tiers) == 0 {
		return nil
	}
	result := modelpricing.DirectoryPricing{Currency: pricing.Currency, Base: map[string]ledger.Decimal{}}
	for _, tier := range pricing.Tiers {
		fields := maps.Clone(pricing.Base)
		if fields == nil {
			return nil
		}
		maps.Copy(fields, tier.Rates)
		projected := modelpricing.DirectoryPriceTier{AboveInputTokens: tier.AboveInputTokens, Rates: map[string]ledger.Decimal{}}
		for _, meter := range meters {
			if meter.Unit != "token" || meter.Per != "1000000" {
				continue
			}
			base, ok := directoryRateForMeter(pricing.Base, meter)
			if !ok {
				continue
			}
			rate, ok := directoryRateForMeter(fields, meter)
			if ok {
				result.Base[meter.Key] = base
				projected.Rates[meter.Key] = rate
			}
		}
		result.Tiers = append(result.Tiers, projected)
	}
	if len(result.Base) == 0 {
		return nil
	}
	return &result
}

// Directory rates are per million tokens. A missing cache-read rate uses the
// input rate, while an explicitly listed zero remains zero.
func directoryRateForMeter(rates map[string]ledger.Decimal, meter modelruntime.BillingComponent) (ledger.Decimal, bool) {
	var key string
	switch meter.Key {
	case "input", "output", "input_audio_tokens", "output_audio_tokens":
		key = strings.TrimSuffix(meter.Key, "_tokens")
	case "input_text_tokens", "output_text_tokens":
		key, _, _ = strings.Cut(meter.Key, "_")
	case "cache", "cache_text":
		key = "cache_read"
	case "cache_write", "cache_write_text":
		key = "cache_write"
	default:
		return ledger.Zero(), false
	}
	rate, found := rates[key]
	if !found && key == "cache_read" {
		rate, found = rates["input"]
	}
	// An aggregate meter cannot represent distinct prices for its subtypes.
	var separateRates []string
	switch meter.Key {
	case "input":
		separateRates = []string{"input_audio"}
	case "output":
		separateRates = []string{"output_audio", "reasoning"}
	}
	for _, subtype := range separateRates {
		if separate, ok := rates[subtype]; ok && separate.Cmp(rate) != 0 {
			return rate, false
		}
	}
	return rate, found
}
