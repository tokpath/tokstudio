package organization

import (
	"context"
	"sort"

	"gorm.io/gorm"
)

type StaffWorkspace struct {
	Membership  Membership `json:"membership"`
	Operator    Operator   `json:"operator"`
	Brand       Brand      `json:"brand"`
	Permissions []string   `json:"permissions"`
}

// MembershipsForStaff is an authenticated staff self-query. Callers must use
// the staff ID from their verified session, never a request-selected identity.
func (s *Service) MembershipsForStaff(ctx context.Context, tx *gorm.DB, staffID string) ([]StaffWorkspace, error) {
	if !validID(staffID) {
		return nil, ErrInvalidInput
	}
	var rows []membershipRow
	if err := s.dbFor(ctx, tx).Where("staff_id=? AND status='active'", staffID).Order("created_at,id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]StaffWorkspace, 0, len(rows))
	for _, r := range rows {
		operator, err := s.GetOperator(ctx, tx, r.OperatorID)
		if err != nil {
			return nil, err
		}
		brand, err := s.GetBrand(ctx, tx, operator.BrandID)
		if err != nil {
			return nil, err
		}
		actions, err := s.MembershipActions(ctx, tx, Membership(r))
		if err != nil {
			return nil, err
		}
		out = append(out, StaffWorkspace{Membership: Membership(r), Operator: operator, Brand: brand, Permissions: actions})
	}
	return out, nil
}

// MembershipActions expands a membership loaded by the caller, using the same
// policy as RequirePermission. It never unions roles across workspaces.
func (s *Service) MembershipActions(ctx context.Context, tx *gorm.DB, member Membership) ([]string, error) {
	if member.Status != "active" {
		return nil, ErrForbidden
	}
	permissions := map[string]bool{}
	for _, a := range rolePermissions[member.Role] {
		permissions[a] = true
	}
	var grants []string
	if err := s.dbFor(ctx, tx).Table("organization_staff_grants").Where("membership_id=?", member.ID).Pluck("action", &grants).Error; err != nil {
		return nil, err
	}
	for _, a := range grants {
		permissions[a] = true
	}
	actions := make([]string, 0, len(permissions))
	for a := range permissions {
		actions = append(actions, a)
	}
	sort.Strings(actions)
	return actions, nil
}

func (s *Service) CustomerEmail(ctx context.Context, tx *gorm.DB, customerID string) (string, error) {
	if !validID(customerID) {
		return "", ErrInvalidInput
	}
	var row struct{ EmailNormalized string }
	err := s.dbFor(ctx, tx).Table("organization_customer_identities").Select("email_normalized").Where("customer_id=? AND is_current=true", customerID).Take(&row).Error
	return row.EmailNormalized, classify(err)
}
func (s *Service) CustomerInvite(ctx context.Context, tx *gorm.DB, customerID string) (string, error) {
	if !validID(customerID) {
		return "", ErrInvalidInput
	}
	var row codeRow
	err := s.dbFor(ctx, tx).Where("customer_id=? AND kind='user'", customerID).Take(&row).Error
	return row.Code, classify(err)
}

// ChannelInvite returns the permanent code created with this channel. Reading
// it requires customer access in the exact channel, never just its parent.
func (s *Service) ChannelInvite(ctx context.Context, tx *gorm.DB, actor, operator string) (string, bool, error) {
	if err := s.RequirePermission(ctx, tx, actor, operator, "customers.read"); err != nil {
		return "", false, err
	}
	op, err := s.GetOperator(ctx, tx, operator)
	if err != nil {
		return "", false, err
	}
	if op.Kind != Channel {
		return "", false, ErrInvalidInput
	}
	var row codeRow
	err = s.dbFor(ctx, tx).Where("operator_id=? AND brand_id=? AND kind='channel'", operator, op.BrandID).Take(&row).Error
	return row.Code, row.Enabled, classify(err)
}
