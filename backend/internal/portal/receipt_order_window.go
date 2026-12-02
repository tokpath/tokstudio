package portal

import (
	"context"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"gorm.io/gorm"
)

type receiptOrderWindow struct {
	ID                              string
	PaymentExpiresAt, HoldExpiresAt time.Time
	ReservationClosed, HoldElapsed  bool
}

func (w receiptOrderWindow) needsLatePaymentReview(receipt commerce.Receipt) bool {
	if w.ID == "" || !receipt.AllocatedMoney.IsZero() {
		return false
	}
	if w.ReservationClosed || (receipt.PaidAt != nil && receipt.PaidAt.After(w.PaymentExpiresAt)) {
		return true
	}
	if receipt.AllocationReadyAt == nil {
		return w.HoldElapsed
	}
	return !receipt.AllocationReadyAt.Before(w.HoldExpiresAt)
}

func (a *Application) operatorReceiptOrderWindows(ctx context.Context, operator string, receipts []commerce.Receipt) (map[string]receiptOrderWindow, error) {
	var ids []string
	for _, receipt := range receipts {
		if receipt.VerifiedOrderID != nil && receipt.AllocatedMoney.IsZero() {
			ids = append(ids, *receipt.VerifiedOrderID)
		}
	}
	return receiptOrderWindows(ctx, a.DB, operator, ids)
}

func receiptOrderWindows(ctx context.Context, db *gorm.DB, operator string, ids []string) (map[string]receiptOrderWindow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var windows []receiptOrderWindow
	err := db.WithContext(ctx).Raw(`SELECT orders.*,hold_expires_at<=statement_timestamp() AS hold_elapsed FROM (
 SELECT id,expires_at AS payment_expires_at,created_at+interval '1 hour' AS hold_expires_at,
 status='closed' AND (closed_for_payment_expiry OR closed_for_reservation_expiry OR closed_for_payment_terminal) AS reservation_closed
 FROM commerce_orders WHERE operator_id=? AND id IN ?
 UNION ALL
 SELECT id,expires_at,hold_expires_at,status='closed' AND closure_reason IN ('reservation_expired','provider_closed')
 FROM cooperation_purchase_orders WHERE supplier_id=? AND id IN ?
) orders`, operator, ids, operator, ids).Scan(&windows).Error
	if err != nil {
		return nil, err
	}
	byID := make(map[string]receiptOrderWindow, len(windows))
	for _, window := range windows {
		byID[window.ID] = window
	}
	return byID, nil
}
