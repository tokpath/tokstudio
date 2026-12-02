package portal

import (
	"errors"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (a *Application) overviewTaskCounts(c *gin.Context, tx *gorm.DB, actor, operator string, metrics map[string]ledger.Decimal) error {
	allowed := make([]bool, 3)
	for i, actions := range [][]string{{"sales.manage", "payments.manage"}, {"refunds.manage", "payments.manage"}, {"withdrawals.manage"}} {
		for _, action := range actions {
			err := a.Organization.RequirePermission(c.Request.Context(), tx, actor, operator, action)
			if err == nil {
				allowed[i] = true
				break
			}
			if !errors.Is(err, organization.ErrForbidden) {
				return err
			}
		}
	}
	var counts struct {
		Orders, Refunds, CommissionWithdrawals, BalanceWithdrawals *int64
	}
	err := tx.Raw(`WITH scope AS (SELECT ?::uuid AS operator_id)
	 SELECT CASE WHEN ? THEN
	  (SELECT count(*) FROM commerce_orders WHERE operator_id=scope.operator_id AND status IN ('pending','partial','paid','exception')) +
	  (SELECT count(*) FROM cooperation_purchase_orders WHERE supplier_id=scope.operator_id AND status IN ('awaiting_payment','paid','exception'))
	 END AS orders,
	 CASE WHEN ? THEN (SELECT count(*) FROM remediation_cases WHERE operator_id=scope.operator_id AND state IN ('pending_review','approved','paying','exception')) END AS refunds,
	 CASE WHEN ? THEN (SELECT count(*) FROM incentives_withdrawals WHERE operator_id=scope.operator_id AND wallet='commission' AND status IN ('requested','approved','paying','unknown')) END AS commission_withdrawals,
	 CASE WHEN ? THEN (SELECT count(*) FROM incentives_withdrawals WHERE operator_id=scope.operator_id AND wallet='balance' AND status IN ('requested','approved','paying','unknown')) END AS balance_withdrawals
	 FROM scope`, operator, allowed[0], allowed[1], allowed[2], allowed[2]).Scan(&counts).Error
	if err != nil {
		return err
	}
	for name, count := range map[string]*int64{"pending_order_work": counts.Orders, "pending_refund_work": counts.Refunds, "pending_commission_withdrawal_work": counts.CommissionWithdrawals, "pending_balance_withdrawal_work": counts.BalanceWithdrawals} {
		if count != nil {
			metrics[name] = ledger.FromInt64(*count)
		}
	}
	return nil
}
