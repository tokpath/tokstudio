package catalog

import (
	"context"
	"strings"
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
