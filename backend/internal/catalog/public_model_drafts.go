package catalog

import (
	"context"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

// CreatePublicModelDrafts reserves public IDs without enabling them or changing existing models.
func (s CommerceCatalog) CreatePublicModelDrafts(ctx context.Context, actor string, ids []string) (map[string]bool, error) {
	if !s.platform(actor) {
		return nil, ErrCatalogForbidden
	}
	created := make(map[string]bool)
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cat := s.WithDB(tx)
		version, err := cat.LockRevisionForWrite(ctx)
		if err != nil {
			return err
		}
		var existing []string
		if err := tx.Table("tokenhub_public_models").Where("id IN ?", ids).Pluck("id", &existing).Error; err != nil {
			return err
		}
		known := make(map[string]bool, len(existing))
		for _, id := range existing {
			known[id] = true
		}
		for _, id := range ids {
			if known[id] {
				continue
			}
			if err := cat.savePublicModel(ctx, actor, PublicModel{ID: id}, 0); err != nil {
				return err
			}
			known[id], created[id] = true, true
		}
		if len(created) == 0 {
			return nil
		}
		return tx.Table("tokenhub_catalog_revisions").Where("id='global'").Update("version", version+1).Error
	})
	return created, err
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
