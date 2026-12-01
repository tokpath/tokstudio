package incentives

import (
	"context"
	"strings"

	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

const manualQualificationEvent = "qualification.manually_granted"

// GrantQualification records a first-time qualification for one customer after
// settling any automatic acquisition already due at the current business time.
func (s *Service) GrantQualification(ctx context.Context, tx *gorm.DB, actor, operator, customer, evidence string) (out Qualification, err error) {
	evidence = strings.TrimSpace(evidence)
	if !validID(operator) || !validID(customer) || evidence == "" {
		return out, ErrInvalidInput
	}
	err = s.within(ctx, tx, func(tx *gorm.DB) error {
		if err := s.org.RequirePermission(ctx, tx, actor, operator, "marketing.manage"); err != nil {
			return err
		}
		own, err := s.org.CurrentOwnership(ctx, tx, customer)
		if err != nil {
			return err
		}
		if own.OperatorID != operator {
			return organization.ErrForbidden
		}
		if _, err = s.org.LockOwnership(ctx, tx, customer, operator, own.Version); err != nil {
			return err
		}
		if err = s.org.RequireNoTakeover(ctx, tx, operator); err != nil {
			return err
		}
		if err = s.org.LockCustomerResponsibility(ctx, tx, customer); err != nil {
			return err
		}
		account, err := s.org.GetCustomer(ctx, tx, customer)
		if err != nil {
			return err
		}
		if account.Status != "active" {
			return organization.ErrBusinessClosed
		}
		if err = s.LockBusiness(ctx, tx, operator); err != nil {
			return err
		}
		out, err = s.ensureQualification(tx, operator, customer)
		if err != nil || out.AcquiredAt != nil {
			return err
		}
		instant, err := s.BusinessInstant(ctx, tx)
		if err != nil {
			return err
		}
		if err = s.advance(ctx, tx, operator, customer, instant.At); err != nil {
			return err
		}
		out, err = s.ensureQualification(tx, operator, customer)
		if err != nil || out.AcquiredAt != nil {
			return err
		}
		policy, err := s.policyAt(tx, operator, instant.At)
		if err != nil {
			return err
		}
		update := tx.Model(&qualificationRow{}).Where("operator_id=? AND customer_id=? AND acquired_at IS NULL", operator, customer).Updates(map[string]any{
			"acquired_at": instant.At, "acquired_policy_id": policy.ID, "acquisition_source": "manual",
		})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return ErrConflict
		}
		before := out
		out.AcquiredAt, out.AcquiredPolicyID, out.AcquisitionSource = &instant.At, &policy.ID, "manual"
		return s.event(tx, operator, customer, manualQualificationEvent, map[string]any{
			"actor_id": actor, "customer_id": customer, "evidence": evidence, "acquired_at": instant.At,
			"business_sequence": instant.Sequence, "before": before, "after": out,
		})
	})
	return
}
