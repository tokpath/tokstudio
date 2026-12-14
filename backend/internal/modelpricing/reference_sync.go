package modelpricing

import (
	"context"
	"errors"
	"net/url"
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
	next := settings.NextSyncAt()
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

var (
	errFeedRate = errors.New("model feed rate limited")
	errFeedHTTP = errors.New("model feed HTTP response failed")
	errFeedRead = errors.New("model feed read failed")
	errFeedSize = errors.New("model feed exceeded the payload limit")
)

// Only display known failure categories. The underlying errors can include
// the service URL, remote response body or temporary file path.
func feedFailureNote(err error) string {
	var transport *url.Error
	switch {
	case errors.Is(err, errFeedRate):
		return "数据源限制请求频率，稍后自动重试。"
	case errors.Is(err, errFeedHTTP):
		return "数据源返回异常状态，稍后自动重试。"
	case errors.Is(err, errFeedSize):
		return "数据超过 32 MiB，暂未更新。"
	case errors.As(err, &transport), errors.Is(err, errFeedRead), errors.Is(err, context.DeadlineExceeded):
		return "无法读取数据源，稍后自动重试。"
	default:
		return "未能解析有效数据，已保留原配置。"
	}
}
