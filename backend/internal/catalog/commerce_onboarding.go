package catalog

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
)

// ConnectionModelBindings includes legacy routes made before supplier model
// records existed, and detached routes that an operator removed.
func (s CommerceCatalog) ConnectionModelBindings(ctx context.Context, actor, credentialID, upstreamModel string) ([]SupplierModel, []UpstreamModel, error) {
	if !s.platform(actor) {
		return nil, nil, ErrCatalogForbidden
	}
	var suppliers, routes []catalogJSONRow
	connectionModels := "definition->>'credential_id'=? AND definition->>'model'=?"
	db := s.DB.WithContext(ctx)
	if err := db.Table("tokenhub_supplier_models").Where(connectionModels, credentialID, upstreamModel).Order("id").Find(&suppliers).Error; err != nil {
		return nil, nil, err
	}
	if err := db.Table("tokenhub_upstreams").Where(connectionModels, credentialID, upstreamModel).Order("id").Find(&routes).Error; err != nil {
		return nil, nil, err
	}
	models := make([]SupplierModel, len(suppliers))
	for i, row := range suppliers {
		if err := json.Unmarshal(row.Definition, &models[i]); err != nil {
			return nil, nil, err
		}
	}
	upstreams := make([]UpstreamModel, len(routes))
	for i, row := range routes {
		if err := json.Unmarshal(row.Definition, &upstreams[i]); err != nil {
			return nil, nil, err
		}
	}
	return models, upstreams, nil
}

// AppendSupplierRoute preserves both the routing policy and all existing
// route definitions, including manual priorities and disabled lines.
func (s CommerceCatalog) AppendSupplierRoute(ctx context.Context, actor, modelID, supplierModelID string) (string, error) {
	if !s.platform(actor) {
		return "", ErrCatalogForbidden
	}
	var id string
	err := s.mutate(ctx, func(store CommerceCatalog) error {
		model, err := store.PublicModel(ctx, modelID)
		if err != nil {
			return err
		}
		supplier, err := store.SupplierModel(ctx, supplierModelID)
		if err != nil {
			return err
		}
		if !supplier.Enabled || !SupplierSupportsModel(supplier, model) {
			return ErrPublicRoute
		}
		routes, err := store.upstreams(ctx, modelID)
		if err != nil {
			return err
		}
		priority := 0
		for _, route := range routes {
			if route.SupplierModelID == supplier.ID ||
				route.CredentialID == supplier.CredentialID && route.Model == supplier.Model && route.Provider == supplier.Provider {
				return ErrCatalogVersion
			}
			if !route.Detached {
				priority = max(priority, route.Priority+1)
			}
		}
		id = uuid.NewString()
		route := UpstreamModel{ID: id, PublicModelID: model.ID, Priority: priority, Enabled: true, Healthy: true}
		applySupplierModel(&route, supplier, model.Identity)
		return store.saveUpstream(ctx, actor, route, 0)
	})
	return id, err
}
