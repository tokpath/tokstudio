package portal

import (
	"context"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

// operatorCalls is a retail view. The platform audit is a separate resource.
// Only the session's authorized operator is passed to the partitioned reader.
func (a *Application) operatorCalls(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "calls")
	if !ok {
		return
	}
	if op.Kind == organization.Platform || op.ID == a.Installation.OperatorID {
		handleError(c, organization.ErrForbidden)
		return
	}
	ctx := c.Request.Context()
	cursor, err := a.readAuditCursor(c, op.ID, actor, "calls")
	if err != nil {
		handleError(c, err)
		return
	}
	f := usage.CallFilter{
		CustomerID: c.Query("customer"), Model: strings.TrimSpace(c.Query("model")),
		KeyName: strings.TrimSpace(c.Query("key")), PoolName: strings.TrimSpace(c.Query("pool")),
		KeyID: c.Query("key_id"), PoolID: c.Query("pool_id"), Status: c.Query("status"), Source: c.Query("source"),
		RequestID: strings.TrimSpace(c.Query("q")),
	}
	detail := c.Query("record")
	if detail != "" {
		f = usage.CallFilter{RequestID: detail}
	}
	for _, s := range []string{f.CustomerID, f.KeyID, f.PoolID} {
		if s != "" {
			if _, e := uuid.Parse(s); e != nil {
				handleError(c, organization.ErrInvalidInput)
				return
			}
		}
	}
	for _, s := range []string{f.Model, f.KeyName, f.PoolName, f.RequestID} {
		if len(s) > 512 || strings.ContainsRune(s, 0) {
			handleError(c, organization.ErrInvalidInput)
			return
		}
	}
	if !validCallStatus(f.Status) || f.Source != "" && f.Source != "api" && f.Source != "playground" {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	from, to, err := auditRange(c, cursor.AsOf, false)
	if err != nil {
		handleError(c, err)
		return
	}
	if f.RequestID != "" {
		from, to = usage.ReviewWindowStart(cursor.AsOf), cursor.AsOf
	}
	if !from.Before(to) {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	rows, err := a.Usage.ReviewCalls(ctx, nil, op.ID, from, to, auditPageSize+1, f, cursor.Before)
	if err != nil {
		handleError(c, err)
		return
	}
	result := gin.H{"from": from, "to": to}
	if len(rows) > auditPageSize {
		rows = rows[:auditPageSize]
		last := rows[len(rows)-1]
		result["next_cursor"] = a.nextAuditCursor(cursor, last.AcceptedAt, last.ID)
	}
	// An ownership transfer must not expose the customer's new contact details.
	ids := make([]string, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.CustomerID)
	}
	names := map[string]string{}
	if len(ids) > 0 {
		var people []struct{ ID, DisplayName string }
		err = a.DB.WithContext(ctx).Table("organization_customers c").Select("c.id,c.display_name").
			Joins("JOIN organization_service_ownerships own ON own.customer_id=c.id AND own.ended_at IS NULL").
			Where("own.operator_id=? AND c.id IN ?", op.ID, ids).Scan(&people).Error
		if err != nil {
			handleError(c, err)
			return
		}
		for _, p := range people {
			names[p.ID] = p.DisplayName
		}
	}
	items := make([]gin.H, 0, len(rows))
	for _, r := range rows {
		r.EstimateATG = nil
		item := opObject(r)
		item["customer_name"] = names[r.CustomerID]
		if detail != "" {
			if err = a.callCharges(ctx, a.DB, r, item); err != nil {
				handleError(c, err)
				return
			}
		}
		items = append(items, item)
	}
	result["items"] = items
	c.JSON(200, result)
}

// The detail response shares the customer's retail calculation, never the
// result URL, raw settlement, supplier route, diagnostic body or credentials.
func (a *Application) callCharges(ctx context.Context, db *gorm.DB, row usage.OperationalUsage, out gin.H) error {
	var r usage.Request
	if err := db.WithContext(ctx).Select("settlement,price_snapshot,actual_atg").
		Where("operator_id=? AND customer_id=? AND id=? AND accepted_at=?", row.OperatorID, row.CustomerID, row.ID, row.AcceptedAt).
		Take(&r).Error; err != nil {
		return err
	}
	details := gin.H{}
	if err := a.billingDetails(ctx, r, details); err != nil {
		return err
	}
	if components, ok := details["components"]; ok {
		out["components"] = components
		omitted, _ := details["unmeasured"].([]string)
		out["unmeasured"] = append([]string{}, omitted...)
	}
	return nil
}
