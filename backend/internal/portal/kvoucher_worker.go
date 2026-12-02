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
	OperatorID, MerchantID, OrderID, ProviderID             string
	NextCheckAt, ClaimedAt, PaymentExpiresAt, HoldExpiresAt time.Time
}

const kvoucherIntentCandidates = `FROM payments_intents i
 JOIN payments_merchants m ON m.id=i.merchant_id AND m.driver='kvoucher'
 CROSS JOIN LATERAL (SELECT CASE WHEN pg_input_is_valid(i.order_id,'uuid') THEN i.order_id::uuid END AS id) original
 LEFT JOIN commerce_orders o ON o.id=original.id AND i.operator_id IN (o.operator_id::text,o.original_operator_id::text)
 LEFT JOIN portal_order_checkout c ON c.order_id=o.id
 LEFT JOIN cooperation_purchase_orders p ON p.id=original.id AND p.supplier_id::text=i.operator_id
 LEFT JOIN portal_procurement_checkouts pc ON pc.order_id=p.id
 WHERE i.created_at>statement_timestamp()-interval '1 hour'
 AND i.state IN ('created','outcome_unknown','executing') AND COALESCE(i.provider_id,'')<>''
 AND i.kvoucher_terminal_checked_at IS NULL
 AND COALESCE(o.created_at,p.created_at)>statement_timestamp()-interval '1 hour'
 AND ((o.status<>'closed' AND ((o.status='pending' AND o.external_allocated_money=0) OR c.merchant_id::text<>i.merchant_id))
   OR (p.status<>'closed' AND ((p.status='awaiting_payment' AND p.allocated_money=0) OR pc.merchant_id::text<>i.merchant_id)))`

const kvoucherEffectiveNextCheck = `GREATEST(COALESCE(i.kvoucher_next_check_at,i.updated_at),i.updated_at+
 CASE WHEN i.state='executing' THEN interval '30 seconds' ELSE interval '15 seconds' END)`

func (a *Application) openKVoucherChecks(ctx context.Context, limit int) ([]kvoucherCheckout, error) {
	// A maximum batch needs 50 seconds of lookup and rescheduling time.
	if limit < 1 || limit > 10 {
		limit = 10
	}
	var rows []kvoucherCheckout
	// The one-minute reservation recovers interrupted work. The initial delay
	// also lets the payment page render before the sandbox can return a code.
	err := a.DB.WithContext(ctx).Raw(`WITH due AS (
 SELECT i.merchant_id,i.order_id,COALESCE(o.created_at,p.created_at)+interval '1 hour' AS hold_expires_at,
 LEAST(COALESCE(o.expires_at,p.expires_at),COALESCE(o.created_at,p.created_at)+interval '20 minutes') AS payment_expires_at `+kvoucherIntentCandidates+`
 AND `+kvoucherEffectiveNextCheck+`<=statement_timestamp()
 ORDER BY `+kvoucherEffectiveNextCheck+`,i.merchant_id,i.order_id LIMIT ? FOR UPDATE OF i SKIP LOCKED
) UPDATE payments_intents i SET kvoucher_next_check_at=LEAST(clock_timestamp()+interval '1 minute',due.hold_expires_at) FROM due
 WHERE i.merchant_id=due.merchant_id AND i.order_id=due.order_id
 RETURNING i.operator_id,i.merchant_id,i.order_id,i.provider_id,i.kvoucher_next_check_at AS next_check_at,
 statement_timestamp() AS claimed_at,due.payment_expires_at,due.hold_expires_at`, limit).Scan(&rows).Error
	return rows, err
}

func (a *Application) rescheduleKVoucherCheck(ctx context.Context, row kvoucherCheckout, deadline time.Time, waiting bool) error {
	// Only an ordinary pending result during the payment window shortens the
	// reserved retry delay. Network errors and expired checkouts keep it.
	if deadline.IsZero() || !waiting {
		return nil
	}
	return a.DB.WithContext(ctx).Exec(`UPDATE payments_intents i
 SET kvoucher_next_check_at=statement_timestamp()+interval '15 seconds'
 WHERE i.merchant_id=? AND i.order_id=? AND i.provider_id=? AND i.kvoucher_next_check_at=?
 AND statement_timestamp()<LEAST(?::timestamptz,?::timestamptz)
 AND i.state IN ('created','outcome_unknown','executing') AND i.kvoucher_terminal_checked_at IS NULL`,
		row.MerchantID, row.OrderID, row.ProviderID, row.NextCheckAt, deadline, row.PaymentExpiresAt).Error
}

func (a *Application) reconcileOpenKVoucher(ctx context.Context, limit int) (int, error) {
	started := time.Now()
	rows, err := a.openKVoucherChecks(ctx, limit)
	if err != nil {
		return 0, err
	}
	var reconcileErr error
	for _, row := range rows {
		remaining := row.HoldExpiresAt.Sub(row.ClaimedAt) - time.Since(started)
		if remaining <= 0 {
			continue
		}
		work, cancel := context.WithTimeout(ctx, min(remaining, 4*time.Second))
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
	err := a.DB.WithContext(ctx).Raw(`SELECT MIN(`+kvoucherEffectiveNextCheck+`),statement_timestamp() `+kvoucherIntentCandidates).
		Row().Scan(&next, &now)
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
