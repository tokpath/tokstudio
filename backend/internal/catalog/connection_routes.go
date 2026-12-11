package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

func (s CommerceCatalog) legacySupplierDefinitions(ctx context.Context, credential string) ([]SupplierModel, []UpstreamModel, error) {
	var supplierRows, routeRows []catalogJSONRow
	if err := s.DB.WithContext(ctx).Table("tokenhub_supplier_models").
		Where("definition->>'credential_id'=?", credential).Order("id").Find(&supplierRows).Error; err != nil {
		return nil, nil, err
	}
	if err := s.DB.WithContext(ctx).Table("tokenhub_upstreams").
		Where("definition->>'credential_id'=? AND COALESCE(definition->>'route_detached','false')='false'", credential).
		Order("id").Find(&routeRows).Error; err != nil {
		return nil, nil, err
	}
	suppliers, routes := make([]SupplierModel, 0, len(supplierRows)), make([]UpstreamModel, 0, len(routeRows))
	for _, row := range supplierRows {
		var model SupplierModel
		if err := json.Unmarshal(row.Definition, &model); err != nil {
			return nil, nil, err
		}
		suppliers = append(suppliers, model)
	}
	for _, row := range routeRows {
		var route UpstreamModel
		if err := json.Unmarshal(row.Definition, &route); err != nil {
			return nil, nil, err
		}
		routes = append(routes, route)
	}
	return suppliers, routes, nil
}

func supplierRouteBase(raw, adapter string) string {
	if raw == "" {
		return modelruntime.DefaultProviderBaseURL(adapter)
	}
	u, err := parseSupplierBaseURL(raw)
	if err != nil {
		return ""
	}
	if modelruntime.UsesNativeBaseURL(adapter) && modelruntime.ProviderAPIVersion(u.Path) == "" {
		base, _, err := NormalizeSupplierConnectionURL(raw, adapter)
		if err != nil {
			return ""
		}
		return base
	}
	return u.String()
}

func legacyUpstreamBase(route UpstreamModel) string {
	if modelruntime.UsesNativeBaseURL(route.Provider) {
		if len(route.Endpoints) > 0 {
			return ""
		}
		return supplierRouteBase(route.ProviderBaseURL, route.Provider)
	}
	if route.ProviderBaseURL != "" {
		return ""
	}
	if len(route.Endpoints) == 0 {
		return modelruntime.DefaultProviderBaseURL(route.Provider)
	}
	paths := supplierEndpoints(SupplierModel{Provider: route.Provider, BaseURL: "base"})
	var base string
	for op, endpoint := range route.Endpoints {
		suffix := strings.TrimPrefix(paths[op], "base")
		if suffix == "" || !strings.HasSuffix(endpoint, suffix) {
			return ""
		}
		current := supplierRouteBase(strings.TrimSuffix(endpoint, suffix), route.Provider)
		if current == "" || base != "" && base != current {
			return ""
		}
		base = current
	}
	return base
}

func (s CommerceCatalog) resolveLegacySupplierEndpoint(ctx context.Context, connection *SupplierConnection) error {
	if connection.Version != 0 {
		return nil
	}
	connection.Legacy = true
	models, routes, err := s.legacySupplierDefinitions(ctx, connection.CredentialID)
	if err != nil {
		return err
	}
	var base, adapter string
	merge := func(currentBase, currentAdapter string) bool {
		if currentBase == "" || base != "" && (base != currentBase || adapter != currentAdapter) {
			return false
		}
		base, adapter = currentBase, currentAdapter
		return true
	}
	for _, model := range models {
		if !merge(supplierRouteBase(model.BaseURL, model.Provider), model.Provider) {
			return nil
		}
	}
	for _, route := range routes {
		if !merge(legacyUpstreamBase(route), route.Provider) || !supplierConnectionRouteAllowed(base, route) {
			return nil
		}
	}
	connection.BaseURL, connection.Adapter = base, adapter
	return nil
}

func (s CommerceCatalog) checkLegacySupplierDestination(ctx context.Context, id, base string) error {
	models, routes, err := s.legacySupplierDefinitions(ctx, id)
	if err != nil {
		return err
	}
	for _, model := range models {
		if !modelruntime.SameProviderOrigin(base, supplierRouteBase(model.BaseURL, model.Provider)) {
			return ErrSupplierConnectionEndpoint
		}
	}
	for _, route := range routes {
		if !supplierConnectionRouteAllowed(base, route) {
			return ErrSupplierConnectionEndpoint
		}
	}
	return nil
}

func (s CommerceCatalog) checkSupplierConnectionModel(ctx context.Context, model SupplierModel) error {
	var connection SupplierConnection
	if err := s.DB.WithContext(ctx).Table("tokenhub_supplier_connections").Select("base_url").
		Where("credential_id=?", model.CredentialID).Find(&connection).Error; err != nil {
		return err
	}
	if connection.BaseURL != "" &&
		!modelruntime.SameProviderOrigin(connection.BaseURL, supplierRouteBase(model.BaseURL, model.Provider)) {
		return ErrSupplierConnectionEndpoint
	}
	return nil
}

func (s CommerceCatalog) checkSupplierConnectionRoute(ctx context.Context, route UpstreamModel) error {
	var connection SupplierConnection
	if err := s.DB.WithContext(ctx).Table("tokenhub_provider_credentials c").Select("COALESCE(sc.base_url,'') AS base_url").
		Joins("LEFT JOIN tokenhub_supplier_connections sc ON sc.credential_id=c.id").Where("c.id=?", route.CredentialID).Take(&connection).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			if route.Detached && !route.Enabled {
				return nil
			}
			return ErrInvalidInput
		}
		return err
	}
	if connection.BaseURL != "" && !supplierConnectionRouteAllowed(connection.BaseURL, route) {
		return ErrSupplierConnectionEndpoint
	}
	return nil
}

func supplierConnectionRouteAllowed(base string, route UpstreamModel) bool {
	if route.SubscriptionKind != "" || !modelruntime.SameProviderOrigin(base, legacyUpstreamBase(route)) {
		return false
	}
	if modelruntime.UsesNativeBaseURL(route.Provider) {
		return true
	}
	// Runtime uses provider defaults when an operation has no exact endpoint.
	// Cover all configured capabilities (including retrieval for video tasks).
	if !modelruntime.SameProviderOrigin(base, modelruntime.DefaultProviderBaseURL(route.Provider)) {
		for _, cap := range route.Capabilities {
			if route.Endpoints[cap.Operation] == "" ||
				cap.Operation == modelruntime.Video && (route.Endpoints[modelruntime.VideoRetrieve] == "" || route.Endpoints[modelruntime.VideoDownload] == "") {
				return false
			}
		}
	}
	return true
}
