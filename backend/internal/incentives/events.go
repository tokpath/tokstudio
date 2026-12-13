package incentives

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type EventEnqueuer interface {
	EnqueueIncentiveEvent(context.Context, *gorm.DB, Event) error
}
type EventEnqueuerFunc func(context.Context, *gorm.DB, Event) error

func (f EventEnqueuerFunc) EnqueueIncentiveEvent(ctx context.Context, tx *gorm.DB, e Event) error {
	return f(ctx, tx, e)
}

// PublishEvent commits one notification and its acknowledgement together.
// The durable worker retries each event independently using its original ID.
func (s *Service) PublishEvent(ctx context.Context, tx *gorm.DB, id string, sink EventEnqueuer) error {
	if sink == nil || !validID(id) {
		return ErrInvalidInput
	}
	return s.within(ctx, tx, func(tx *gorm.DB) error {
		var event Event
		result := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND published_at IS NULL", id).Limit(1).Find(&event)
		if result.Error != nil || result.RowsAffected == 0 {
			return result.Error
		}
		if err := sink.EnqueueIncentiveEvent(ctx, tx, event); err != nil {
			return err
		}
		return tx.Model(&event).Update("published_at", gorm.Expr("clock_timestamp()")).Error
	})
}
