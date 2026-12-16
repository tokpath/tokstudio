package portal

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

type directoryCustomer struct {
	ID             string
	DisplayName    string
	Status         string
	Email          string
	EmailVerified  bool
	ExternalUserID string
	RegisteredAt   time.Time
	Version        int64
}

// The workbench and party pickers search the same current ownership. Joining
// the external mapping on both operator and customer prevents a new owner
// from learning an external identifier held by a prior owner.
func (a *Application) customerDirectory(ctx context.Context, actor, op, term, status, cursor string, limit int, picker bool, filter ...opParams) ([]directoryCustomer, string, error) {
	if limit < 1 || limit > 100 || len(term) > 200 {
		return nil, "", organization.ErrInvalidInput
	}
	if cursor != "" {
		if _, err := uuid.Parse(cursor); err != nil {
			return nil, "", organization.ErrInvalidInput
		}
	}
	allowed := []string{"customers.read"}
	if picker {
		allowed = append(allowed, "withdrawals.manage", "marketing.manage", "security.manage", "payments.manage", "sales.manage")
	}
	var access string
	for _, permission := range allowed {
		err := a.Organization.RequirePermission(ctx, nil, actor, op, permission)
		if err == nil {
			access = permission
			break
		}
		if !errors.Is(err, organization.ErrForbidden) {
			return nil, "", err
		}
	}
	if access == "" {
		return nil, "", organization.ErrForbidden
	}
	columns := "c.id,c.display_name,c.status,c.registered_at,own.version"
	search := "c.display_name ILIKE @like OR c.id::text=@id"
	q := a.DB.WithContext(ctx).Table("organization_service_ownerships own").
		Joins("JOIN organization_customers c ON c.id=own.customer_id").
		Where("own.operator_id=? AND own.ended_at IS NULL", op)
	if access == "customers.read" || access == "withdrawals.manage" {
		columns += ",coalesce(i.email_normalized,c.contact_email,'') AS email,i.customer_id IS NOT NULL AS email_verified"
		q = q.Joins("LEFT JOIN organization_customer_identities i ON i.customer_id=c.id AND i.is_current")
		search += " OR i.email_normalized ILIKE @like OR c.contact_email ILIKE @like"
	}
	if access == "customers.read" {
		columns += ",coalesce(b.external_user_id,'') AS external_user_id"
		q = q.Joins("LEFT JOIN portal_partner_customer_bindings b ON b.operator_id=own.operator_id AND b.customer_id=c.id")
		search += " OR b.external_user_id ILIKE @like"
	}
	if len(filter) > 0 && access == "customers.read" {
		p := filter[0]
		if p.has("email") {
			q = q.Where("coalesce(i.email_normalized,c.contact_email,'')=lower(?)", p.str("email"))
		}
		if p.has("customer_id") {
			q = q.Where("c.id=?", p.str("customer_id"))
		}
		if p.has("external_user_id") {
			q = q.Where("b.external_user_id=?", p.str("external_user_id"))
		}
	}
	if cursor != "" {
		q = q.Where("c.id>?", cursor)
	}
	if status = strings.TrimSpace(status); status != "" {
		q = q.Where("c.status=?", status)
	}
	if term = strings.TrimSpace(term); term != "" {
		like := strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(term)
		q = q.Where("("+search+")", map[string]any{"like": "%" + like + "%", "id": term})
	}
	rows := []directoryCustomer{}
	if err := q.Select(columns).Order("c.id").Limit(limit + 1).Scan(&rows).Error; err != nil {
		return nil, "", err
	}
	if len(rows) > limit {
		return rows[:limit], rows[limit-1].ID, nil
	}
	return rows, "", nil
}

func (row directoryCustomer) label() string {
	label := humanJoin(row.DisplayName, row.Email)
	if row.ExternalUserID != "" && row.ExternalUserID != row.DisplayName {
		label = humanJoin(label, row.ExternalUserID)
	}
	if row.Email == "" && row.ExternalUserID == "" {
		label = humanJoin(label, row.ID[:8])
	}
	return label
}
