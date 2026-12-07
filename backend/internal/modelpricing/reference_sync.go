package modelpricing

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

func (s *Service) SetSyncInterval(ctx context.Context, hours int, expected uint64) error {
	return s.setSyncInterval(ctx, &Settings{}, hours, expected)
}

func (s *Service) SetDirectorySyncInterval(ctx context.Context, hours int, expected uint64) error {
	return s.setSyncInterval(ctx, &DirectorySettings{}, hours, expected)
}

func (s *Service) setSyncInterval(ctx context.Context, settings any, hours int, expected uint64) error {
	if hours < 1 || hours > 720 {
		return ErrInput
	}
	result := s.DB.WithContext(ctx).Model(settings).Where("id='platform' AND sync_settings_version=?", expected).
		Updates(map[string]any{"sync_interval_hours": hours, "sync_settings_version": gorm.Expr("sync_settings_version + 1")})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrVersion
	}
	return nil
}

func (s DirectorySettings) nextPriceProjectionAt() (time.Time, bool) {
	if s.PriceProjectionRequestedVersion == s.PriceProjectionCompletedVersion {
		return time.Time{}, false
	}
	if s.PriceProjectionAttemptedAt != nil {
		return s.PriceProjectionAttemptedAt.Add(modelReferenceRetryDelay), true
	}
	return time.Time{}, true
}

func (s *Service) NextDirectoryWorkAt(ctx context.Context) (time.Time, error) {
	settings, err := s.DirectorySettings(ctx)
	if err != nil {
		return time.Time{}, err
	}
	next := settings.nextSyncAt()
	if projection, pending := settings.nextPriceProjectionAt(); pending && projection.Before(next) {
		next = projection
	}
	return next, nil
}

// Refresh the last accepted directory after a successful sync, including a
// successful read of the same feed version. A failed projection stays queued.
func (s *Service) RunDirectoryWork(ctx context.Context, refresh func(context.Context) error) error {
	syncErr := s.RunDirectorySync(ctx)
	var refreshErr error
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var locked bool
		if err := tx.Raw("SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema() || ':model-directory-prices',0))").Scan(&locked).Error; err != nil || !locked {
			return err
		}
		scoped := *s
		scoped.DB = tx
		settings, err := scoped.DirectorySettings(ctx)
		if err != nil {
			return err
		}
		next, pending := settings.nextPriceProjectionAt()
		if !pending || time.Now().Before(next) {
			return nil
		}
		refreshErr = refresh(ctx)
		updates := map[string]any{"price_projection_attempted_at": time.Now().UTC()}
		if refreshErr == nil {
			updates["price_projection_completed_version"] = settings.PriceProjectionRequestedVersion
			updates["price_projection_attempted_at"] = nil
		}
		return tx.Model(&DirectorySettings{}).Where("id='platform'").Updates(updates).Error
	})
	return errors.Join(syncErr, err, refreshErr)
}
