package catalog

import (
	"cmp"
	"context"
	"encoding/json"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

const VerifiedFirstPartyPricePrefix = "verified:first_party:"

// OfficialDirectoryRates records what the feed actually quotes for the current
// billing profile, before filling any missing prices from other meters.
type OfficialDirectoryRates struct {
	Fingerprint string
	Base        map[string]bool
	Tiers       map[int64]map[string]bool
}

func (p OfficialModelPrice) isVerifiedOffer(candidate OfficialModelPrice) bool {
	return p.Provider == candidate.Provider && p.OfficialModel == candidate.OfficialModel && p.hasVerifiedSource()
}

func (p OfficialModelPrice) hasVerifiedSource() bool {
	return strings.HasPrefix(p.SourceVersion, VerifiedFirstPartyPricePrefix)
}

func (s CommerceCatalog) hasVerifiedOfficialPrice(ctx context.Context, model PublicModel, price OfficialModelPrice) (bool, error) {
	var row catalogJSONRow
	err := s.DB.WithContext(ctx).Table("tokenhub_official_model_prices").
		Where(`public_model_id=? AND definition->>'provider'=? AND definition->>'official_model'=?
			AND definition->>'source_version'=? AND COALESCE(definition->>'source_url','')=?
			AND COALESCE(definition->>'currency','')=? AND COALESCE(definition->>'directory_baseline_fingerprint','')=?`,
			price.ModelID, price.Provider, price.OfficialModel, price.SourceVersion, price.SourceURL, price.Currency, price.DirectoryBaselineFingerprint).
		Order("effective_at DESC").Limit(1).Find(&row).Error
	if err != nil || row.ID == "" {
		return false, err
	}
	var previous OfficialModelPrice
	if err := json.Unmarshal(row.Definition, &previous); err != nil {
		return false, err
	}
	return sameOfficialTerms(model, previous, price)
}

func (s CommerceCatalog) insertVerifiedPriceSnapshot(ctx context.Context, model PublicModel, price OfficialModelPrice, previous OfficialModelPrice) error {
	// Never move already announced terms ahead of their original start time.
	if !previous.EffectiveAt.Before(price.EffectiveAt) {
		price.EffectiveAt = previous.EffectiveAt.Add(time.Microsecond)
	}
	for {
		at, err := s.officialModelPrice(ctx, price.ModelID, price.EffectiveAt, "")
		if err != nil {
			return err
		}
		if !at.EffectiveAt.Equal(price.EffectiveAt) {
			return s.insertOfficialModelPrice(ctx, price)
		}
		same, err := sameOfficialTerms(model, at, price)
		if err != nil {
			return err
		}
		if !same {
			return ErrCatalogVersion
		}
		price.EffectiveAt = price.EffectiveAt.Add(time.Microsecond)
	}
}

func (s CommerceCatalog) verifiedOfficialIdentity(ctx context.Context, modelID string, at time.Time) (string, string, error) {
	var identity struct{ Provider, Model string }
	err := s.DB.WithContext(ctx).Raw(`SELECT definition->>'provider' AS provider,definition->>'official_model' AS model
		FROM tokenhub_official_model_prices WHERE public_model_id=? AND effective_at<=? AND starts_with(definition->>'source_version',?)
		AND NULLIF(definition->>'provider','') IS NOT NULL AND NULLIF(definition->>'official_model','') IS NOT NULL
		ORDER BY effective_at DESC LIMIT 1`, modelID, at, VerifiedFirstPartyPricePrefix).
		Scan(&identity).Error
	return identity.Provider, identity.Model, err
}

func (s CommerceCatalog) verifiedOfficialPrice(ctx context.Context, offer OfficialModelPrice, at time.Time) (OfficialModelPrice, error) {
	var row catalogJSONRow
	err := s.DB.WithContext(ctx).Table("tokenhub_official_model_prices").
		Where(`public_model_id=? AND effective_at<=? AND definition->>'provider'=?
			AND definition->>'official_model'=? AND starts_with(definition->>'source_version', ?)`,
			offer.ModelID, at, offer.Provider, offer.OfficialModel, VerifiedFirstPartyPricePrefix).
		Order("effective_at DESC").Limit(1).Find(&row).Error
	var price OfficialModelPrice
	if err == nil && row.ID != "" {
		err = json.Unmarshal(row.Definition, &price)
	}
	return price, err
}

func (p OfficialModelPrice) directoryPreservesVerifiedPrice(model PublicModel, verified OfficialModelPrice) bool {
	if verified.Provider == "deepseek" && (verified.OfficialModel == "deepseek-flash" || verified.OfficialModel == "deepseek-v4-pro") {
		// The verified rates use DeepSeek's off-peak tariff. The v1 directory
		// carries no time-of-day basis, so these rates require another verification.
		return false
	}
	if verified.Currency != "" && p.Currency != verified.Currency || !p.Directory.coversVerifiedPrice(model, verified) {
		return false
	}
	if verified.Provider == "alibaba-cn" && (verified.OfficialModel == "qwen3.5-plus" || verified.OfficialModel == "qwen3.7-max") {
		return hasQwenAutomaticCachePrice(p.Rule)
	}
	return true
}

func hasQwenAutomaticCachePrice(rule PriceRule) bool {
	inputs := make(map[string]string)
	for _, meter := range rule.Components {
		if meter.Key == "cache" {
			inputs[meter.Key] = "input"
		} else if modality, ok := strings.CutPrefix(meter.Key, "cache_"); ok && !modelruntime.IsCacheWriteComponent(meter.Key) {
			inputs[meter.Key] = "input_" + modality + "_tokens"
		}
	}
	if len(inputs) == 0 {
		return false
	}
	price := ResolvedPrice{Components: rule.Components, ContextTiers: rule.ContextTiers}
	five := big.NewRat(5, 1)
	for _, threshold := range append([]int64{0}, contextPriceThresholds(rule.ContextTiers)...) {
		tier := price.aboveContextThreshold(threshold)
		for cacheKey, inputKey := range inputs {
			input, hasInput := tier.matchingRate(inputKey)
			cache, hasCache := tier.matchingRate(cacheKey)
			if !hasInput || !hasCache || input.Unit != "token" || cache.Unit != "token" {
				return false
			}
			inputRate, inputErr := extremeRate(input, false)
			cacheRate, cacheErr := extremeRate(cache, false)
			if inputErr != nil || cacheErr != nil || cacheRate.Mul(cacheRate, five).Cmp(inputRate) != 0 {
				return false
			}
		}
	}
	return true
}

func (source OfficialDirectoryRates) coversVerifiedPrice(model PublicModel, verified OfficialModelPrice) bool {
	if verified.DirectoryBaselineFingerprint != "" && source.Fingerprint == verified.DirectoryBaselineFingerprint {
		return false
	}
	meters := make(map[string]string)
	for _, meter := range model.BillingComponents() {
		meters[meter.Key] = meter.Unit
	}
	retained := make(map[string]bool)
	for _, rate := range verified.Rule.Components {
		if meters[rate.Key] != rate.Unit {
			continue
		}
		if !source.Base[rate.Key] {
			return false
		}
		retained[rate.Key] = true
	}
	tiers := slices.Clone(verified.Rule.ContextTiers)
	slices.SortFunc(tiers, func(a, b ContextPriceTier) int { return cmp.Compare(a.AboveInputTokens, b.AboveInputTokens) })
	previousTierApplies := false
	for _, tier := range tiers {
		rates, quoted := source.Tiers[tier.AboveInputTokens]
		applies := false
		for key := range tier.Rates {
			if retained[key] {
				if !rates[key] {
					return false
				}
				applies = true
			}
		}
		// A tier may restore base rates beyond a previous override.
		if (applies || previousTierApplies) && !quoted {
			return false
		}
		previousTierApplies = applies
	}
	return true
}
