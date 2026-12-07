package catalog

import (
	"context"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

type PublicModelDraftResult struct {
	ID       string `json:"id"`
	CallName string `json:"call_name"`
	Status   string `json:"status"`
}

// CreatePublicModelDrafts reserves call names in the selected pool. Older
// callers that omit the pool keep the default-pool ID convention.
func (s CommerceCatalog) CreatePublicModelDrafts(ctx context.Context, actor, poolID string, names []string) ([]PublicModelDraftResult, error) {
	if !s.platform(actor) {
		return nil, ErrCatalogForbidden
	}
	if len(names) == 0 || len(names) > 200 {
		return nil, ErrInvalidInput
	}
	legacy := poolID == ""
	if legacy {
		poolID = DefaultModelPoolID
	}
	items := make([]PublicModelDraftResult, 0, len(names))
	err := s.mutateIfChanged(ctx, func(cat CommerceCatalog) (bool, error) {
		if _, err := cat.ModelPool(ctx, poolID); err != nil {
			return false, err
		}
		var existing []struct{ ID, CallName string }
		if err := cat.DB.WithContext(ctx).Table("tokenhub_public_models").Select("id,call_name").
			Where("pool_id=? AND call_name IN ?", poolID, names).Find(&existing).Error; err != nil {
			return false, err
		}
		known := make(map[string]string, len(existing))
		for _, model := range existing {
			known[model.CallName] = model.ID
		}
		seen := make(map[string]bool, len(names))
		changed := false
		for _, name := range names {
			if !ValidModelCallName(name) {
				return false, ErrInvalidInput
			}
			if seen[name] {
				continue
			}
			seen[name] = true
			if id := known[name]; id != "" {
				items = append(items, PublicModelDraftResult{ID: id, CallName: name, Status: "existing"})
				continue
			}
			id := uuid.NewString()
			if legacy {
				var count int64
				if err := cat.DB.WithContext(ctx).Table("tokenhub_public_models").Where("id=?", name).Count(&count).Error; err != nil {
					return false, err
				}
				if count == 0 {
					id = name
				}
			}
			if err := cat.savePublicModel(ctx, actor, PublicModel{ID: id, PoolID: poolID, CallName: name}, 0); err != nil {
				return false, err
			}
			items = append(items, PublicModelDraftResult{ID: id, CallName: name, Status: "created"})
			changed = true
		}
		return changed, nil
	})
	return items, err
}

// A name-only model may be bound before anyone has selected its public capabilities.
func (m PublicModel) AwaitingCapabilities() bool {
	return !m.Enabled && len(m.Capabilities) == 0
}

// Use only selected active bindings, so a name alone never advertises a capability.
func (s CommerceCatalog) configureDraftCapabilities(ctx context.Context, actor string, model *PublicModel, bindings []RouteBinding) error {
	seen := make(map[modelruntime.Operation]bool)
	for _, binding := range bindings {
		if !binding.Enabled {
			continue
		}
		supplier, err := s.SupplierModel(ctx, binding.SupplierModelID)
		if err != nil || !supplier.Enabled {
			return ErrInvalidInput
		}
		for _, cap := range supplier.Capabilities {
			if !seen[cap.Operation] {
				seen[cap.Operation] = true
				model.Capabilities = append(model.Capabilities, modelruntime.Capability{Operation: cap.Operation})
			}
		}
	}
	if len(model.Capabilities) == 0 {
		return nil
	}
	return s.savePublicModel(ctx, actor, *model, model.Version)
}
