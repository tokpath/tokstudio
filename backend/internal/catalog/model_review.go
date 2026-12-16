package catalog

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

// Review uses the same published rates, metering and route capabilities as
// admission. It neither takes a route lease nor reads a provider secret.
type ReviewFilter struct {
	PoolID, ModelID, GroupID, Search string
	Archive                          bool
}
type ModelReview struct {
	Model    PublicModel
	Price    PoolModelPriceSummary
	Resolved ResolvedPrice
	Policy   RoutingPolicy
	Routes   []ReviewedRoute
	Ready    map[modelruntime.Operation]bool
	Routed   map[modelruntime.Operation]bool
}
type ReviewedRoute struct {
	ID              string `json:"id"`
	SupplierModelID string `json:"supplier_model_id"`
	Enabled         bool   `json:"enabled"`
	Priority        int    `json:"priority"`
	Available       bool   `json:"available"`
	Version         uint64 `json:"version"`
}

func (s CommerceCatalog) ReviewModels(ctx context.Context, operator string, f ReviewFilter, at time.Time) ([]ModelReview, error) {
	q, e := s.withPoolAuthorization(ctx, s.publicModelRows(ctx), operator, "m.pool_id")
	if e != nil {
		return nil, e
	}
	if !f.Archive || !s.platform(operator) {
		q = q.Where("m.archived_at IS NULL")
	}
	if f.ModelID != "" {
		q = q.Where("m.id=?", f.ModelID)
	}
	if f.PoolID != "" {
		q = q.Where("m.pool_id=?", f.PoolID)
	}
	if f.GroupID != "" {
		q = q.Joins("JOIN tokenhub_model_pools pool ON pool.id=m.pool_id").Where("COALESCE(pool.group_id,'ungrouped')=?", f.GroupID)
	}
	if term := strings.ToLower(strings.TrimSpace(f.Search)); term != "" {
		q = q.Where("(strpos(lower(m.call_name),?)>0 OR m.id=?)", term, term)
	}
	var rows []catalogJSONRow
	if e = q.Order("m.id").Find(&rows).Error; e != nil {
		return nil, e
	}
	models := make([]PublicModel, len(rows))
	ids := make([]string, len(rows))
	for i, row := range rows {
		m, e := row.publicModel()
		if e != nil {
			return nil, e
		}
		models[i], ids[i] = m, m.ID
	}
	results := make([]ModelReview, len(rows))
	if len(ids) == 0 {
		return results, nil
	}
	resolved := map[string]ResolvedPrice{}
	prices, e := s.poolModelPriceSummaries(ctx, s.ServiceScope(), "", models, at, true, resolved)
	if e != nil {
		return nil, e
	}
	byID := make(map[string]*ModelReview, len(rows))
	for i, m := range models {
		results[i] = ModelReview{Model: m, Price: prices[m.ID], Resolved: resolved[m.ID], Policy: RoutingPolicy{ModelID: m.ID, Strategy: "priority"}, Ready: map[modelruntime.Operation]bool{}, Routed: map[modelruntime.Operation]bool{}, Routes: []ReviewedRoute{}}
		byID[m.ID] = &results[i]
	}
	var policies []RoutingPolicy
	if e = s.DB.WithContext(ctx).Where("model_id IN ?", ids).Find(&policies).Error; e != nil {
		return nil, e
	}
	for _, row := range policies {
		byID[row.ModelID].Policy = row
	}
	var routes []struct {
		Definition    json.RawMessage
		PublicModelID string
		Forwarding    string
		Online        bool
		Version       uint64
	}
	if e = s.DB.WithContext(ctx).Table("tokenhub_upstreams u").Select("u.definition,u.public_model_id,u.version,p.forwarding, COALESCE(c.enabled AND (h.open_until IS NULL OR h.open_until<=clock_timestamp()),false) AS online").
		Joins("JOIN tokenhub_public_models m ON m.id=u.public_model_id JOIN tokenhub_model_pools p ON p.id=m.pool_id").
		Joins("LEFT JOIN tokenhub_provider_credentials c ON c.id=u.definition->>'credential_id' AND c.provider_id=u.provider_id").
		Joins("LEFT JOIN tokenhub_route_health h ON h.upstream_id=u.id").
		Where("u.public_model_id IN ? AND COALESCE(u.definition->>'route_detached','false')='false'", ids).
		Order("(u.definition->>'priority')::integer, u.id").Scan(&routes).Error; e != nil {
		return nil, e
	}
	for _, row := range routes {
		var u UpstreamModel
		if e := json.Unmarshal(row.Definition, &u); e != nil {
			return nil, e
		}
		r := byID[row.PublicModelID]
		available := u.Enabled && u.Healthy && u.Identity == r.Model.Identity && row.Online
		if s.platform(operator) {
			r.Routes = append(r.Routes, ReviewedRoute{u.ID, u.SupplierModelID, u.Enabled, u.Priority, available, row.Version})
		}
		if !available {
			continue
		}
		prepareRouteCapabilities(&u, r.Model, row.Forwarding)
		for _, cap := range u.Capabilities {
			r.Routed[cap.Operation] = true
		}
		if r.Price.Status == "missing" {
			continue
		}
		priced, _ := pricedPublicRoutes(r.Model, []UpstreamModel{u}, r.Resolved)
		for _, route := range priced {
			for _, cap := range route.Capabilities {
				r.Ready[cap.Operation] = true
			}
		}
	}
	return results, nil
}
