package portal

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

const kvoucherFallbackInterval = time.Minute

func (a *Application) nextKVoucherCheck(ctx context.Context) (time.Duration, error) {
	var next *time.Time
	var now time.Time
	err := a.DB.WithContext(ctx).Raw(`SELECT MIN(GREATEST(i.kvoucher_next_check_at,i.updated_at+interval '15 seconds')),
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
