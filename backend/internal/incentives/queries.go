package incentives

import (
	"context"
	"time"

	"gorm.io/gorm"
)

func (s *Service) FunctionStateForOperator(ctx context.Context, tx *gorm.DB, actor, operator, customer string) (FunctionState, error) {
	if err := s.org.RequirePermission(ctx, tx, actor, operator, "marketing.manage"); err != nil {
		return FunctionState{}, err
	}
	own, err := s.org.CurrentOwnership(ctx, tx, customer)
	if err != nil {
		return FunctionState{}, err
	}
	if own.OperatorID != operator {
		return FunctionState{}, ErrNotEligible
	}
	db := s.dbFor(ctx, tx)
	var at time.Time
	if err := db.Raw("SELECT clock_timestamp()").Scan(&at).Error; err != nil {
		return FunctionState{}, err
	}
	return s.stateAt(db, operator, customer, at)
}
