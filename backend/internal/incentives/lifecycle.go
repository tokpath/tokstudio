package incentives

import (
	"context"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"time"
)

// CloseCustomerPromotion records the customer's confirmed future commission
// cutoff, preserving acquisition, chain, historical earnings and any existing
// release dispute. It is a trusted lifecycle hook, never a raw HTTP command.
func (s *Service) CloseCustomerPromotion(ctx context.Context, tx *gorm.DB, operator, customer, evidence string, at time.Time) error {
	if tx == nil || !validID(operator) || !validID(customer) || evidence == "" || at.IsZero() {
		return ErrInvalidInput
	}
	own, e := s.org.CurrentOwnership(ctx, tx, customer)
	if e != nil {
		return e
	}
	if own.OperatorID != operator {
		return ErrNotEligible
	}
	if e = s.LockBusiness(ctx, tx, operator); e != nil {
		return e
	}
	state, e := s.stateAt(tx, operator, customer, at)
	if e != nil {
		return e
	}
	if state.Status == "terminated" {
		return nil
	}
	instant, e := s.BusinessInstant(ctx, tx)
	if e != nil {
		return e
	}
	r := functionRow{ID: uuid.NewString(), OperatorID: operator, CustomerID: customer, Status: "terminated", ReleaseBlocked: state.ReleaseBlocked, EvidenceReference: evidence, ActorID: customer, EffectiveAt: at.UTC(), BusinessSequence: instant.Sequence}
	if e = tx.Create(&r).Error; e != nil {
		return e
	}
	return s.event(tx, operator, customer, "commission.function_changed", FunctionState(r))
}
