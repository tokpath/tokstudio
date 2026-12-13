package incentives

import (
	"context"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

// RecordPurchase is called once by the transaction moving an order to completed.
// External allocations, gifts, conversions and actual token usage never enter it.
func (s *Service) RecordPurchase(ctx context.Context, tx *gorm.DB, operator, customer string, paid ledger.Decimal, at time.Time) error {
	if tx == nil || paid.Sign() <= 0 {
		return ErrInvalidInput
	}
	if err := s.LockBusiness(ctx, tx, operator); err != nil {
		return err
	}
	q, err := s.ensureQualification(tx, operator, customer)
	if err != nil {
		return err
	}
	total := q.PaidATG.Add(paid)
	if !total.Valid() {
		return ledger.ErrAmount
	}
	policy, err := s.policyAt(tx, operator, at)
	if err != nil {
		return err
	}
	threshold := policy.QualificationThreshold()
	updates := map[string]any{"paid_atg": total}
	qualifies := q.AcquiredAt == nil && threshold != nil && total.Cmp(*threshold) >= 0
	if qualifies {
		updates["acquired_at"], updates["acquired_policy_id"], updates["acquisition_source"] = at, policy.ID, "automatic"
	}
	if err = tx.Model(&qualificationRow{}).Where("operator_id=? AND customer_id=?", operator, customer).Updates(updates).Error; err != nil {
		return err
	}
	if !qualifies {
		return nil
	}
	return s.event(tx, operator, customer, "qualification.acquired", map[string]any{"customer_id": customer, "policy_id": policy.ID, "acquired_at": at})
}

func (s *Service) PromotionStatus(ctx context.Context, tx *gorm.DB, operator, customer string, at time.Time) (Qualification, FunctionState, error) {
	db := s.dbFor(ctx, tx)
	var q qualificationRow
	if err := db.Where("operator_id=? AND customer_id=?", operator, customer).Limit(1).Find(&q).Error; err != nil {
		return Qualification{}, FunctionState{}, err
	}
	state, err := s.stateAt(db, operator, customer, at)
	return Qualification(q), state, err
}
