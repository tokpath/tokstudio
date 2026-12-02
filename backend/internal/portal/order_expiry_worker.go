package portal

import (
	"context"
	"errors"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
)

func (a *Application) discoverUnpaidOrderWork(ctx context.Context) (bool, error) {
	ready, err := a.hasUnpaidOrderWork(ctx)
	if err != nil || !ready {
		return ready, err
	}
	return true, a.schedule(ctx, "unpaid_orders", "global", workerPayload{}, workerDiscoveryActive)
}

func (a *Application) hasUnpaidOrderWork(ctx context.Context) (bool, error) {
	ready, err := a.workerCandidate(ctx, `SELECT EXISTS (?) OR EXISTS (SELECT 1 `+expiredOnlinePayments+`)`, a.dueCustomerOrders(ctx).Select("1"))
	if err != nil || ready {
		return ready, err
	}
	if ready, err = a.hasExpiredProcurementWork(ctx); err != nil || ready {
		return ready, err
	}
	return a.Incentives.HasExpiredCampaignReservations(ctx)
}

func (a *Application) dueCustomerOrders(ctx context.Context) *gorm.DB {
	return a.DB.WithContext(ctx).Table("commerce_orders o").
		Where(customerOrderAwaitingPayment).
		Where(`(o.created_at<=statement_timestamp()-interval '1 hour' AND NOT (` + customerReceiptInDeliverySQL + `))
 OR (o.created_at>statement_timestamp()-interval '1 hour' AND (` + customerPaymentEndedSQL + `))`)
}

// Each order type has its own bounded batch so an older backlog in one cannot
// prevent orders of the other type from reaching their cutoff.
func (a *Application) expireUnpaidOrders(ctx context.Context, limit int) error {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	var customers []struct{ ID, CustomerID string }
	customerErr := a.dueCustomerOrders(ctx).Select("o.id,o.customer_id").
		Order("o.created_at,o.id").Limit(limit).Scan(&customers).Error
	procurement, procurementErr := a.procurementExpiryCandidates(ctx, limit)
	result := errors.Join(customerErr, procurementErr)
	for _, order := range customers {
		err := a.expireCustomerOrder(ctx, order.CustomerID, order.ID)
		if err != nil && !errors.Is(err, commerce.ErrOrderState) && !errors.Is(err, commerce.ErrPaymentUnknown) {
			result = errors.Join(result, err)
		}
	}
	for _, orderID := range procurement {
		err := a.expireProcurementOrder(ctx, orderID)
		if err != nil && !errors.Is(err, commerce.ErrOrderState) {
			result = errors.Join(result, err)
		}
	}
	return result
}

const expiredOnlinePayments = `FROM payments_intents i
 JOIN payments_merchants m ON m.id=i.merchant_id AND m.driver IN ('stripe','wechat')
 JOIN commerce_orders o ON o.id=CASE WHEN pg_input_is_valid(i.order_id,'uuid') THEN i.order_id::uuid END
  AND o.operator_id::text=i.operator_id
 WHERE o.status='pending' AND o.external_allocated_money=0 AND o.expires_at<=statement_timestamp()
 AND o.created_at>statement_timestamp()-interval '1 hour' AND i.created_at>statement_timestamp()-interval '1 hour'
 AND i.state IN ('created','outcome_unknown') AND COALESCE(i.provider_id,'')<>''
 AND i.kvoucher_terminal_checked_at IS NULL AND i.updated_at<=statement_timestamp()-interval '1 minute'`

// Reconcile the original online attempts during the reservation window.
// Signed payment events still enter the receipt workflow after the window.
func (a *Application) reconcileExpiredPayments(ctx context.Context) error {
	started := time.Now()
	var due []struct {
		OperatorID, MerchantID, OrderID string
		ClaimedAt, HoldExpiresAt        time.Time
	}
	err := a.DB.WithContext(ctx).Raw(`WITH due AS (
 SELECT i.merchant_id,i.order_id,o.created_at+interval '1 hour' AS hold_expires_at ` + expiredOnlinePayments + `
 ORDER BY i.updated_at,i.order_id LIMIT 10 FOR UPDATE OF i SKIP LOCKED
) UPDATE payments_intents i SET updated_at=clock_timestamp() FROM due
 WHERE i.merchant_id=due.merchant_id AND i.order_id=due.order_id
 RETURNING i.operator_id,i.merchant_id,i.order_id,statement_timestamp() AS claimed_at,due.hold_expires_at`).Scan(&due).Error
	if err != nil {
		return err
	}
	var reconcileErr error
	for _, intent := range due {
		remaining := intent.HoldExpiresAt.Sub(intent.ClaimedAt) - time.Since(started)
		if remaining <= 0 {
			continue
		}
		work, cancel := context.WithTimeout(ctx, min(remaining, 3*time.Second))
		_, err := a.Payments.Reconcile(work, intent.OperatorID, intent.MerchantID, intent.OrderID)
		cancel()
		if err != nil && !paymentStillWaiting(err) && !errors.Is(err, payments.ErrPaymentClosed) && !errors.Is(err, context.DeadlineExceeded) {
			reconcileErr = errors.Join(reconcileErr, err)
		}
	}
	return reconcileErr
}

func paymentStillWaiting(err error) bool {
	return errors.Is(err, payments.ErrNotFinal) || errors.Is(err, payments.ErrUnpaid) || errors.Is(err, payments.ErrProvider) || errors.Is(err, payments.ErrOutcomeUnknown) || errors.Is(err, payments.ErrNotConfigured) || errors.Is(err, payments.ErrAwaitingSettlement)
}
