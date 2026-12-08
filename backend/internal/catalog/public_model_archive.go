package catalog

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

var ErrPublicModelArchived = errors.New("archived public model cannot be modified")

func (s CommerceCatalog) activePublicModel(ctx context.Context, id string) (PublicModel, error) {
	model, err := s.PublicModel(ctx, id)
	if err == nil && model.ArchivedAt != nil {
		return PublicModel{}, ErrPublicModelArchived
	}
	return model, err
}

func (s CommerceCatalog) ArchivePublicModel(ctx context.Context, actor, id string, expectedArchiveVersion uint64) (PublicModel, error) {
	return s.setPublicModelArchive(ctx, actor, id, expectedArchiveVersion, true)
}

func (s CommerceCatalog) RestorePublicModel(ctx context.Context, actor, id string, expectedArchiveVersion uint64) (PublicModel, error) {
	return s.setPublicModelArchive(ctx, actor, id, expectedArchiveVersion, false)
}

func (s CommerceCatalog) setPublicModelArchive(ctx context.Context, actor, id string, expectedArchiveVersion uint64, archived bool) (PublicModel, error) {
	if !s.platform(actor) {
		return PublicModel{}, ErrCatalogForbidden
	}
	if id == "" {
		return PublicModel{}, ErrInvalidInput
	}
	var out PublicModel
	err := s.mutate(ctx, func(store CommerceCatalog) error {
		current, err := store.PublicModel(ctx, id)
		if err != nil {
			return err
		}
		if current.ArchiveVersion != expectedArchiveVersion || (current.ArchivedAt != nil) == archived {
			return ErrCatalogVersion
		}

		updates := map[string]any{"archive_version": expectedArchiveVersion + 1}
		if archived {
			updates["archived_at"] = gorm.Expr("clock_timestamp()")
		} else {
			// Refresh the ordinary editing revision so previously issued forms
			// cannot re-enable the model with an obsolete confirmation.
			version := current.Version + 1
			updates["archived_at"] = nil
			updates["version"] = version
			updates["definition"] = gorm.Expr("jsonb_set(jsonb_set(definition,'{enabled}','false'::jsonb),'{version}',to_jsonb(?::bigint))", version)

			// Keep the measuring and pricing changes that were already scheduled
			// against this exact configuration. Their terms and dates still apply.
			if err = store.DB.WithContext(ctx).Model(&CatalogChange{}).
				Where("resource_id=? AND expected_version=? AND kind IN ? AND state IN ('announcing','announced')",
					id, current.Version, []string{"model", ModelPricingChangeKind}).
				Update("expected_version", version).Error; err != nil {
				return err
			}
		}
		result := store.DB.WithContext(ctx).Table("tokenhub_public_models").
			Where("id=? AND archive_version=? AND version=?", id, expectedArchiveVersion, current.Version).Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrCatalogVersion
		}
		out, err = store.PublicModel(ctx, id)
		return err
	})
	return out, err
}
