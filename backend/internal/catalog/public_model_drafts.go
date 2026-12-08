package catalog

import (
	"context"
	"time"

	"github.com/google/uuid"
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
		type reservedName struct {
			ID, CallName string
			ArchivedAt   *time.Time
		}
		var existing []reservedName
		if err := cat.DB.WithContext(ctx).Table("tokenhub_public_models").Select("id,call_name,archived_at").
			Where("pool_id=? AND call_name IN ?", poolID, names).Find(&existing).Error; err != nil {
			return false, err
		}
		known := make(map[string]reservedName, len(existing))
		for _, model := range existing {
			known[model.CallName] = model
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
			if old, exists := known[name]; exists {
				status := "existing"
				if old.ArchivedAt != nil {
					status = "archived"
				}
				items = append(items, PublicModelDraftResult{ID: old.ID, CallName: name, Status: status})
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
