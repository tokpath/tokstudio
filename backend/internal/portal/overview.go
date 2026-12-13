package portal

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (a *Application) overviewTaskCounts(c *gin.Context, tx *gorm.DB, actor, operator string, metrics map[string]ledger.Decimal) error {
	actions := []struct{ permission, name, query string }{
		{"payments.manage", "pending_order_work", "SELECT count(*) FROM atg_orders WHERE operator_id=? AND status='pending' AND expires_at>statement_timestamp()"},
		{"payments.manage", "pending_receipt_exceptions", "SELECT count(*) FROM atg_payment_exceptions WHERE operator_id=? AND resolved_at IS NULL"},
		{"withdrawals.manage", "pending_commission_withdrawal_work", "SELECT count(*) FROM atg_payouts WHERE operator_id=? AND status='pending'"},
	}
	for _, v := range actions {
		if err := a.Organization.RequirePermission(c.Request.Context(), tx, actor, operator, v.permission); err != nil {
			if errors.Is(err, organization.ErrForbidden) {
				continue
			}
			return err
		}
		var n int64
		if err := tx.Raw(v.query, operator).Row().Scan(&n); err != nil {
			return err
		}
		metrics[v.name] = ledger.FromInt64(n)
	}
	return nil
}
