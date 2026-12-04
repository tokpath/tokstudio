package organization

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RequirePartnerBusiness keeps the common operating and risk fences while
// allowing an authorized integration to work without storefront switches.
func (s *Service) RequirePartnerBusiness(ctx context.Context, tx *gorm.DB, operatorID string, feature BusinessFeature) error {
	if !validFeature(feature) || feature == Settlement {
		return ErrInvalidInput
	}
	if s.monetaryReady != nil {
		if err := s.monetaryReady(ctx, s.dbFor(ctx, tx)); err != nil {
			return err
		}
	}
	op, err := s.GetOperator(ctx, tx, operatorID)
	if err != nil {
		return err
	}
	if err = s.requireNewBusinessScope(ctx, tx, op); err != nil {
		return err
	}
	return s.RequireUnfrozen(ctx, tx, op.BrandID, op.ID, "", string(feature))
}

// CreatePartnerCustomer creates a customer without login credentials or an
// inviter. Contact email never becomes a verified customer identity.
func (s *Service) CreatePartnerCustomer(ctx context.Context, tx *gorm.DB, operator, actor, reference, name string, email *string, hook RegistrationHook) (RegistrationResult, error) {
	var out RegistrationResult
	if !validID(operator) || !validID(actor) || !validID(reference) || tx == nil {
		return out, ErrInvalidInput
	}
	err := s.withTx(ctx, tx, func(t *gorm.DB) error {
		if err := s.LockOperatorResponsibility(ctx, t, operator); err != nil {
			return err
		}
		if err := s.RequirePartnerBusiness(ctx, t, operator, Registration); err != nil {
			return err
		}
		op, err := s.GetOperator(ctx, t, operator)
		if err != nil {
			return err
		}
		if email != nil {
			normalized, err := NormalizeEmail(*email)
			if err != nil {
				return err
			}
			if err = requireUnregisteredEmail(t, op.BrandID, normalized); err != nil {
				return err
			}
			email = &normalized
		}
		var at time.Time
		if err = t.Raw("SELECT clock_timestamp()").Scan(&at).Error; err != nil {
			return err
		}
		at = at.UTC()
		c := customerRow{ID: newID(), BrandID: op.BrandID, DisplayName: name, ContactEmail: email, Status: "active", RegisteredAt: at, NewCustomerRecordedAt: at}
		if err = t.Create(&c).Error; err != nil {
			return err
		}
		o := ownershipRow{ID: newID(), CustomerID: c.ID, BrandID: op.BrandID, OperatorID: operator, Version: 1, EffectiveAt: at, EvidenceReference: reference}
		if err = t.Create(&o).Error; err != nil {
			return err
		}
		code, err := createInviteCode(ctx, t, op.BrandID, "user", c.ID, at)
		if err != nil {
			return err
		}
		out = RegistrationResult{Customer: Customer(c), Ownership: Ownership(o), InviteCode: code, NewlyRegistered: true}
		if hook != nil {
			if err = hook.OnRegistered(ctx, t, out); err != nil {
				return err
			}
		}
		return s.event(t, operator, actor, "customer.partner_registered", reference, map[string]any{"customer_id": c.ID, "ownership_version": 1})
	})
	return out, err
}

// CustomerContact is for customer management views, never authentication.
func (s *Service) CustomerContact(ctx context.Context, tx *gorm.DB, customer Customer) (string, bool, error) {
	email, err := s.CustomerEmail(ctx, tx, customer.ID)
	if err == nil {
		return email, true, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return "", false, err
	}
	if customer.ContactEmail == nil {
		return "", false, nil
	}
	return *customer.ContactEmail, false, nil
}

func (s *Service) RequireOperatorOwner(ctx context.Context, tx *gorm.DB, actor, operator string) error {
	if !validID(actor) || !validID(operator) {
		return ErrForbidden
	}
	var owner membershipRow
	q := s.dbFor(ctx, tx).Where("staff_id=? AND operator_id=? AND status='active' AND role='owner'", actor, operator)
	if tx != nil {
		q = q.Clauses(clause.Locking{Strength: "SHARE"})
	}
	err := q.Take(&owner).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrForbidden
	}
	return err
}

func (s *Service) RecordPartnerKeyAction(tx *gorm.DB, operator, actor, keyID, action string) error {
	return s.event(tx, operator, actor, "partner_key."+action, keyID, map[string]string{"key_id": keyID})
}
