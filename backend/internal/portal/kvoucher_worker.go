package portal

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/tokpath/tokstudio/backend/internal/payments"
)

const kvoucherFallbackInterval = time.Minute

type kvoucherCheckout struct {
	OperatorID, MerchantID, OrderID, ProviderID string
	NextCheckAt                                 time.Time
}

const kvoucherIntentCandidates = `FROM payments_intents i
 JOIN payments_merchants m ON m.id=i.merchant_id AND m.driver='kvoucher'
 WHERE i.state IN ('created','outcome_unknown','executing') AND COALESCE(i.provider_id,'')<>''
 AND i.kvoucher_terminal_checked_at IS NULL
 AND (EXISTS(SELECT 1 FROM commerce_orders o LEFT JOIN portal_order_checkout c ON c.order_id=o.id WHERE o.id::text=i.order_id AND ((o.status='pending' AND o.external_allocated_money=0) OR c.merchant_id::text<>i.merchant_id))
 OR EXISTS(SELECT 1 FROM cooperation_purchase_orders p LEFT JOIN portal_procurement_checkouts c ON c.order_id=p.id WHERE p.id::text=i.order_id AND ((p.status='awaiting_payment' AND p.allocated_money=0) OR c.merchant_id::text<>i.merchant_id)))`

func (a *Application) openKVoucherChecks(ctx context.Context, limit int) ([]kvoucherCheckout, error) {
	// A maximum batch needs 50 seconds of lookup and rescheduling time.
	if limit < 1 || limit > 10 {
		limit = 10
	}
	var rows []kvoucherCheckout
	// The one-minute reservation recovers interrupted work. The initial delay
	// also lets the payment page render before the sandbox can return a code.
	err := a.DB.WithContext(ctx).Raw(`WITH due AS (
 SELECT i.merchant_id,i.order_id `+kvoucherIntentCandidates+`
 AND COALESCE(i.kvoucher_next_check_at,i.updated_at)<=statement_timestamp()
 AND i.updated_at<=statement_timestamp()-CASE WHEN i.state='executing' THEN interval '30 seconds' ELSE interval '15 seconds' END
 ORDER BY COALESCE(i.kvoucher_next_check_at,i.updated_at),i.merchant_id,i.order_id LIMIT ? FOR UPDATE OF i SKIP LOCKED
) UPDATE payments_intents i SET kvoucher_next_check_at=clock_timestamp()+interval '1 minute' FROM due
 WHERE i.merchant_id=due.merchant_id AND i.order_id=due.order_id
 RETURNING i.operator_id,i.merchant_id,i.order_id,i.provider_id,i.kvoucher_next_check_at AS next_check_at`, limit).Scan(&rows).Error
	return rows, err
}

func (a *Application) rescheduleKVoucherCheck(ctx context.Context, row kvoucherCheckout, deadline time.Time, waiting bool) error {
	// If the snapshot could not be read, the reservation remains the retry time.
	if deadline.IsZero() {
		return nil
	}
	return a.DB.WithContext(ctx).Exec(`WITH timing AS (
 SELECT statement_timestamp()-?::timestamptz AS overdue, ?::boolean AS waiting
) UPDATE payments_intents i SET kvoucher_next_check_at=CASE
 WHEN overdue<interval '0 seconds' THEN statement_timestamp()+interval '15 seconds'
 WHEN overdue<interval '1 hour' THEN statement_timestamp()+interval '1 minute'
 WHEN overdue<interval '6 hours' THEN statement_timestamp()+interval '5 minutes'
 WHEN overdue<interval '24 hours' THEN statement_timestamp()+interval '30 minutes'
 WHEN overdue<interval '168 hours' THEN statement_timestamp()+interval '2 hours'
 ELSE statement_timestamp()+interval '12 hours' END
 FROM timing WHERE i.merchant_id=? AND i.order_id=? AND i.provider_id=? AND i.kvoucher_next_check_at=?
 AND (waiting OR overdue>=interval '0 seconds')
 AND i.state IN ('created','outcome_unknown','executing') AND i.kvoucher_terminal_checked_at IS NULL`,
		deadline, waiting, row.MerchantID, row.OrderID, row.ProviderID, row.NextCheckAt).Error
}

func (a *Application) reconcileOpenKVoucher(ctx context.Context, limit int) (int, error) {
	rows, err := a.openKVoucherChecks(ctx, limit)
	if err != nil {
		return 0, err
	}
	var reconcileErr error
	for _, row := range rows {
		work, cancel := context.WithTimeout(ctx, 4*time.Second)
		deadline, err := a.Payments.ReconcileKVoucher(work, row.OperatorID, row.MerchantID, row.OrderID)
		cancel()
		if err == nil || errors.Is(err, payments.ErrPaymentClosed) {
			continue
		}
		waiting := errors.Is(err, payments.ErrNotFinal)
		schedule, cancelSchedule := context.WithTimeout(ctx, time.Second)
		scheduleErr := a.rescheduleKVoucherCheck(schedule, row, deadline, waiting)
		cancelSchedule()
		reconcileErr = errors.Join(reconcileErr, scheduleErr)
		if !paymentStillWaiting(err) && !errors.Is(err, context.DeadlineExceeded) {
			reconcileErr = errors.Join(reconcileErr, err)
		}
	}
	return len(rows), reconcileErr
}

func (a *Application) nextKVoucherCheck(ctx context.Context) (time.Duration, error) {
	var next *time.Time
	var now time.Time
	err := a.DB.WithContext(ctx).Raw(`SELECT MIN(GREATEST(i.kvoucher_next_check_at,i.updated_at+
 CASE WHEN i.state='executing' THEN interval '30 seconds' ELSE interval '15 seconds' END)),
 statement_timestamp() `+kvoucherIntentCandidates).Row().Scan(&next, &now)
	if err != nil || next == nil {
		return kvoucherFallbackInterval, err
	}
	return min(kvoucherFallbackInterval, next.Sub(now)), nil
}

func (a *Application) runKVoucherChecks(ctx context.Context, wake <-chan struct{}, report func(string, error)) {
	for ctx.Err() == nil {
		wait, err := a.nextKVoucherCheck(ctx)
		if err == nil && wait <= 0 {
			_, err = a.reconcileOpenKVoucher(ctx, 10)
			wait = time.Second
		}
		report("kvoucher_payments", a.recordWorkerScan(ctx, "kvoucher_payments", "global", workerPayload{}, err))
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// Notifications only wake a read of the durable intent. Startup and the
// fallback deadline also find orders created while the listener was offline.
func (a *Application) listenKVoucherChecks(ctx context.Context, wake chan<- struct{}) error {
	pool, err := a.DB.DB()
	if err != nil {
		return err
	}
	connection, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer connection.Close()
	return connection.Raw(func(connection any) error {
		adapter, ok := connection.(*stdlib.Conn)
		if !ok {
			return errors.New("KVoucher notifications require a PostgreSQL connection")
		}
		client := adapter.Conn()
		var channel string
		if err := client.QueryRow(ctx, `SELECT 'tokenhub_kvoucher_'||md5(current_schema())`).Scan(&channel); err != nil {
			return err
		}
		identifier := pgx.Identifier{channel}.Sanitize()
		if _, err := client.Exec(ctx, "LISTEN "+identifier); err != nil {
			return err
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, _ = client.Exec(cleanup, "UNLISTEN "+identifier)
		}()
		for {
			select {
			case wake <- struct{}{}:
			default:
			}
			if _, err := client.WaitForNotification(ctx); err != nil {
				return err
			}
		}
	})
}
