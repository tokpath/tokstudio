package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

// AvailableModels respects every ancestor authorization. A retailer additionally
// requires its own listing; a wholesale obligation includes authorized models
// even when the buyer has temporarily taken them off its retail shelf.
func (s CommerceCatalog) AvailableModels(ctx context.Context, operator string, retail bool) ([]PublicModel, error) {
	return s.availableModels(ctx, operator, retail, true, "")
}

// PricingModels also includes unlisted and globally disabled models so an
// operator can prepare prices before opening sales or inspect a paused model.
func (s CommerceCatalog) PricingModels(ctx context.Context, operator string, search ...string) ([]PublicModel, error) {
	query := ""
	if len(search) > 0 {
		query = strings.ToLower(strings.TrimSpace(search[0]))
	}
	return s.availableModels(ctx, operator, false, false, query)
}

func (s CommerceCatalog) availableModels(ctx context.Context, operator string, retail, requireEnabled bool, query string) ([]PublicModel, error) {
	var rows []catalogJSONRow
	q := s.DB.WithContext(ctx).Table("tokenhub_public_models")
	if query != "" {
		q = q.Where("strpos(lower(id),?)>0", query)
	}
	if e := q.Order("id").Find(&rows).Error; e != nil {
		return nil, e
	}
	out := []PublicModel{}
	for _, row := range rows {
		var m PublicModel
		if e := json.Unmarshal(row.Definition, &m); e != nil {
			return nil, e
		}
		e := s.requireModelAuthorization(ctx, operator, m, requireEnabled)
		if errors.Is(e, ErrModelNotVisible) {
			continue
		}
		if e != nil {
			return nil, e
		}
		if retail {
			var count int64
			if e = s.DB.WithContext(ctx).Table("tokenhub_model_listings").Where("operator_id=? AND public_model_id=? AND enabled=true", operator, m.ID).Count(&count).Error; e != nil {
				return nil, e
			}
			if count == 0 {
				continue
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// MaximumLiabilityRate returns nil when no model can fulfill the obligation.
// Retail callers must refuse new commitments in that state. Wholesale callers
// can use PreparedLiabilityRate to reserve stock while configuration is pending.
func (s CommerceCatalog) MaximumLiabilityRate(ctx context.Context, operator string, downstream, upstream PriceScope, at time.Time) (*big.Rat, error) {
	maximum, _, err := s.liabilityRate(ctx, operator, downstream, upstream, at, false)
	return maximum, err
}

// PreparedLiabilityRate retains every known component while distinguishing
// absent models/prices from zero cost. Invalid or unbounded prices still fail.
func (s CommerceCatalog) PreparedLiabilityRate(ctx context.Context, operator string, downstream, upstream PriceScope, at time.Time) (*big.Rat, bool, error) {
	return s.liabilityRate(ctx, operator, downstream, upstream, at, true)
}

func (s CommerceCatalog) liabilityRate(ctx context.Context, operator string, downstream, upstream PriceScope, at time.Time, partial bool) (*big.Rat, bool, error) {
	models, e := s.AvailableModels(ctx, operator, downstream.Kind == "retail")
	if e != nil {
		return nil, false, e
	}
	complete := len(models) > 0
	resolver := PriceResolver{Source: s}
	var maximum *big.Rat
	for _, m := range models {
		lower, e := resolver.Resolve(ctx, downstream, m.ID, at)
		if partial && errors.Is(e, ErrPriceUnavailable) {
			complete = false
			continue
		}
		if e != nil {
			return nil, false, e
		}
		higher, e := resolver.Resolve(ctx, upstream, m.ID, at)
		if partial && errors.Is(e, ErrPriceUnavailable) {
			complete = false
			continue
		}
		if e != nil {
			return nil, false, e
		}
		// A book can include cache-write rates prepared for a pending template.
		// Only live write meters affect coverage, and each needs both book rates.
		cacheWrites := map[string]bool{}
		for _, meter := range m.BillingComponents() {
			if !modelruntime.IsCacheWriteComponent(meter.Key) {
				continue
			}
			lowerRate, lowerPriced := lower.matchingRate(meter.Key)
			higherRate, higherPriced := higher.matchingRate(meter.Key)
			if !lowerPriced || !higherPriced || lowerRate.Unit != meter.Unit || higherRate.Unit != meter.Unit {
				if !partial {
					return nil, false, fmt.Errorf("%w: unpriced metering component %s", ErrPriceUnavailable, meter.Key)
				}
				complete = false
				continue
			}
			cacheWrites[meter.Key] = true
		}
		factor, e := coverageFactor(lower, higher, cacheWrites)
		if e != nil {
			return nil, false, e
		}
		if maximum == nil || factor.Cmp(maximum) > 0 {
			maximum = new(big.Rat).Set(factor)
		}
	}
	return maximum, complete, nil
}
