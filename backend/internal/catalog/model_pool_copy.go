package catalog

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
)

// CopyModelPool seeds a new pool with the source's current technical settings.
// The single catalog write lock keeps the source configuration consistent.
func (s CommerceCatalog) CopyModelPool(ctx context.Context, actor, sourcePoolID, name, description string) (ModelPoolSummary, error) {
	if !s.platform(actor) {
		return ModelPoolSummary{}, ErrCatalogForbidden
	}
	pool := ModelPool{ID: uuid.NewString(), Name: name, Description: description, Version: 1}
	if err := pool.normalize(); err != nil {
		return ModelPoolSummary{}, err
	}
	var count int
	err := s.mutate(ctx, func(store CommerceCatalog) error {
		source, err := store.ModelPool(ctx, sourcePoolID)
		if err != nil {
			return err
		}
		pool.Forwarding, pool.GroupName = source.Forwarding, source.GroupName
		models, err := store.AdminModelsInPoolPage(ctx, actor, sourcePoolID, "", "", 0, false)
		if err != nil {
			return err
		}
		if err := store.DB.WithContext(ctx).Create(&pool).Error; err != nil {
			return err
		}
		if pool.Description == source.Description {
			if e := store.DB.WithContext(ctx).Exec("UPDATE tokenhub_model_pools dst SET descriptions=src.descriptions,review_descriptions=src.review_descriptions FROM tokenhub_model_pools src WHERE src.id=? AND dst.id=?", source.ID, pool.ID).Error; e != nil {
				return e
			}
		}
		pool, err = store.ModelPool(ctx, pool.ID)
		if err != nil {
			return err
		}
		asOf := time.Now().UTC().Truncate(time.Microsecond)
		for _, model := range models {
			if err := store.copyPoolModel(ctx, actor, pool.ID, model, asOf); err != nil {
				return err
			}
		}
		count = len(models)
		return nil
	})
	if err != nil {
		return ModelPoolSummary{}, err
	}
	return ModelPoolSummary{ModelPool: pool, ModelCount: int64(count)}, nil
}

func (s CommerceCatalog) copyPoolModel(ctx context.Context, actor, poolID string, model PublicModel, asOf time.Time) error {
	sourceID := model.ID
	if model.OfficialProvider == "" || model.OfficialModel == "" {
		provider, officialModel, err := s.verifiedOfficialIdentity(ctx, sourceID, asOf)
		if err != nil {
			return err
		}
		if provider != "" {
			model.OfficialProvider, model.OfficialModel = provider, officialModel
		}
	}
	model.ID, model.PoolID, model.Version = uuid.NewString(), poolID, 1
	model.ArchiveVersion = 0
	model.RouteCapabilities = nil
	if model.CapabilityMode == PublicCapabilitiesFromRoute {
		model.Capabilities = nil
	}
	// Save the current definition so an enabled model and its routes can be
	// created together. Admission still requires the new pool to be listed.
	if err := s.saveDefinition(ctx, "tokenhub_public_models", model.ID, model, 0, map[string]any{
		"pool_id": model.PoolID, "call_name": model.CallName,
	}); err != nil {
		return err
	}
	if err := s.copyPoolModelRoutes(ctx, actor, sourceID, model.ID); err != nil {
		return err
	}
	price, err := s.officialModelPrice(ctx, sourceID, asOf, "")
	if err != nil || price.ID == "" {
		return err
	}
	price.ID, price.ModelID, price.EffectiveAt = uuid.NewString(), model.ID, asOf
	return s.insertOfficialModelPrice(ctx, price)
}

func (s CommerceCatalog) copyPoolModelRoutes(ctx context.Context, actor, sourceID, modelID string) error {
	policy, err := s.RoutingPolicy(ctx, sourceID)
	if err != nil {
		return err
	}
	if policy.Version != 0 {
		policy.ModelID, policy.Version = modelID, 1
		if err := s.DB.WithContext(ctx).Create(&policy).Error; err != nil {
			return err
		}
	}
	routes, err := s.AdminUpstreams(ctx, actor, sourceID)
	if err != nil {
		return err
	}
	ids := make([]string, len(routes))
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	// Preserve route order for legacy bindings with the same priority.
	slices.Sort(ids)
	for i, route := range routes {
		route.ID, route.PublicModelID, route.Version = ids[i], modelID, 1
		if err := s.saveDefinition(ctx, "tokenhub_upstreams", route.ID, route, 0, map[string]any{
			"public_model_id": modelID, "provider_id": route.ProviderID,
		}); err != nil {
			return err
		}
	}
	return nil
}
