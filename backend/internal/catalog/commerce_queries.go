package catalog

import (
	"context"
	"errors"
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
	q, err := s.withPoolAuthorization(ctx, s.publicModelRows(ctx), operator, "m.pool_id")
	if err != nil {
		return nil, err
	}
	q = q.Where("m.archived_at IS NULL")
	if query != "" {
		q = q.Where("strpos(lower(m.call_name),?)>0 OR m.id=?", query, query)
	}
	if retail {
		q = q.Joins("JOIN tokenhub_model_pool_listings l ON l.pool_id=m.pool_id AND l.operator_id=? AND l.enabled", operator)
	}
	if requireEnabled {
		q = q.Where("m.definition->>'enabled'='true'")
	}
	if err = q.Order("m.id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]PublicModel, 0, len(rows))
	for _, row := range rows {
		m, err := row.publicModel()
		if err != nil {
			return nil, err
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
		var factor *big.Rat
		if m.CapabilityMode == PublicCapabilitiesFromRoute {
			// A newly added unpriced route cannot accept calls and does not
			// invalidate coverage for the operations already offered.
			factor, e = routedLiabilityFactor(m, lower, higher)
			if partial && errors.Is(e, ErrPriceUnavailable) {
				complete = false
				continue
			}
		} else {
			profiles := make([]modelruntime.BillingProfile, 0, len(m.Capabilities))
			for _, capability := range m.Capabilities {
				profiles = append(profiles, m.billingProfile(capability.Operation))
			}
			factor, e = coverageFactor(lower, higher, profiles)
		}
		if e != nil {
			return nil, false, e
		}
		if maximum == nil || factor.Cmp(maximum) > 0 {
			maximum = new(big.Rat).Set(factor)
		}
	}
	return maximum, complete, nil
}
