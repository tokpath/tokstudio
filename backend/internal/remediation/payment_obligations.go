package remediation

import (
	"context"
	"fmt"

	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

// Exit is blocked only by live obligations. Issued credits and commission are
// moved with the customer in the takeover transaction.
func (s *Service) CheckOperatorExit(ctx context.Context, tx *gorm.DB, operator string) ([]organization.Requirement, error) {
	if tx == nil {
		return nil, ErrNotReady
	}
	checks := []organization.Requirement{}
	for _, v := range []struct{ table, predicate, code, title string }{
		{"atg_orders", "status='pending'", "atg-orders", "还有待完成或关闭的购买订单。"},
		{"atg_receipts", "exception_code<>'' AND resolved_at IS NULL", "atg-receipts", "请先处理异常收款。"},
		{"atg_payouts", "status='pending'", "atg-payouts", "请先完成佣金提现处理。"},
		{"usage_requests", "status IN ('accepted','executing','submitted','awaiting_usage')", "calls", "请等待已受理调用结束。"},
		{"incentives_registration_promises", "status='reserved'", "customers", "请等待已受理的注册完成。"},
	} {
		var open bool
		if err := tx.WithContext(ctx).Raw("SELECT EXISTS(SELECT 1 FROM "+v.table+" WHERE operator_id=? AND "+v.predicate+")", operator).Scan(&open).Error; err != nil {
			return nil, err
		}
		checks = append(checks, organization.Requirement{Code: v.code, Description: v.title, Ready: !open})
	}
	return checks, nil
}

func (s *Service) requireTakeoverReceiptSettlement(ctx context.Context, tx *gorm.DB, operator string) error {
	checks, e := s.CheckOperatorExit(ctx, tx, operator)
	if e != nil {
		return e
	}
	for _, check := range checks {
		if !check.Ready {
			return fmt.Errorf("%w: %s: %s", ErrTakeoverBlocked, check.Code, check.Description)
		}
	}
	return nil
}
