package atg

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type wallet struct {
	Provider    string `gorm:"primaryKey"`
	Address     string `gorm:"primaryKey"`
	OperatorID  string
	StartedAt   time.Time
	ThroughAt   time.Time
	BlockNumber uint64
	NextAt      time.Time
	RetiredAt   *time.Time
	LeaseUntil  time.Time
}

func (wallet) TableName() string { return "atg_usdt_wallets" }

type USDTReader interface {
	Read(context.Context, string, string, usdt.Cursor) (usdt.Page, error)
}

// One loop per chain, one durable cursor per address. A lease spans the HTTP
// calls, without holding a database connection. On a crash the next worker
// replays the uncommitted range, never skipping ahead of a missing receipt.
func (s *Service) ScanUSDT(ctx context.Context, provider string, reader USDTReader) (time.Duration, error) {
	if !usdt.Supported(provider) {
		return time.Minute, ErrInvalid
	}
	var w wallet
	t := s.DB.WithContext(ctx)
	err := t.Raw(`WITH due AS (
    SELECT provider,address FROM atg_usdt_wallets
    WHERE provider=? AND next_at<=statement_timestamp() AND (lease_until IS NULL OR lease_until<=statement_timestamp())
    ORDER BY next_at LIMIT 1 FOR UPDATE SKIP LOCKED)
   UPDATE atg_usdt_wallets w SET lease_until=clock_timestamp()+interval '75 seconds' FROM due
   WHERE w.provider=due.provider AND w.address=due.address RETURNING w.*`, provider).Scan(&w).Error
	if err != nil {
		return 10 * time.Second, err
	}
	if w.Address == "" {
		var next sql.NullTime
		var at time.Time
		err = t.Raw(`SELECT min(greatest(next_at,lease_until)),clock_timestamp()
     FROM atg_usdt_wallets WHERE provider=? AND next_at IS NOT NULL`, provider).Row().Scan(&next, &at)
		if err != nil {
			return 10 * time.Second, err
		}
		if !next.Valid {
			return deadlineFallback, nil
		}
		return max(time.Second, min(deadlineFallback, next.Time.Sub(at))), nil
	}
	cursor := usdt.Cursor{Started: w.StartedAt, Through: w.ThroughAt, Block: w.BlockNumber}
	var refs []string
	if err = t.Model(&Payment{}).Where("receiving_address<>'' AND operator_id=? AND provider=? AND receiving_address=? AND paid_at>=?", w.OperatorID, w.Provider, w.Address, cursor.Since()).Pluck("reference", &refs).Error; err != nil {
		return 10 * time.Second, err
	}
	cursor.Recorded = make(map[string]bool, len(refs))
	for _, ref := range refs {
		if i := strings.LastIndexByte(ref, ':'); w.Provider == usdt.TRON && i > 0 {
			ref = ref[:i]
		}
		cursor.Recorded[ref] = true
	}
	call, cancel := context.WithTimeout(ctx, 50*time.Second)
	page, scanErr := reader.Read(call, w.Provider, w.Address, cursor)
	cancel()
	if scanErr == nil && (page.Through.IsZero() || page.Through.Before(w.ThroughAt) || page.Block < w.BlockNumber || page.Through.After(time.Now().Add(10*time.Second))) {
		scanErr = errors.New("USDT cursor outside valid range")
	}
	if scanErr == nil && len(page.Deposits) > 0 {
		// All logs from one TRON transaction commit together. Seeing one
		// persisted log then proves that this wallet's whole receipt was read.
		scanErr = t.Transaction(func(tx *gorm.DB) error {
			for _, d := range page.Deposits {
				if d.PaidAt.Before(w.StartedAt) || d.PaidAt.After(page.Through) {
					return ErrReceipt
				}
				if err := s.recordDeposit(ctx, tx, w, d); err != nil {
					return err
				}
			}
			return nil
		})
	}
	err = t.Transaction(func(tx *gorm.DB) error {
		var current wallet
		e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&current, "provider=? AND address=?", w.Provider, w.Address).Error
		if e != nil {
			return e
		}
		if !current.LeaseUntil.Equal(w.LeaseUntil) {
			return nil
		}
		if scanErr != nil {
			return tx.Model(&current).Updates(map[string]any{"lease_until": nil, "next_at": gorm.Expr("clock_timestamp()+interval '20 seconds'")}).Error
		}
		if page.Partial {
			return tx.Model(&current).Updates(map[string]any{"lease_until": nil, "next_at": gorm.Expr("clock_timestamp()+interval '1 second'")}).Error
		}
		at, e := now(tx)
		if e != nil {
			return e
		}
		var next *time.Time
		if current.RetiredAt == nil || page.Through.Before(current.RetiredAt.Add(paymentWindow+amountIsolation)) {
			var last sql.NullTime
			if e = tx.Model(&Order{}).Where(usdtWalletSQL, w.Provider, w.Address).
				Where("created_at>=? AND status IN ('pending','expired') AND receipt_id IS NULL", page.Through.Add(-paymentWindow-usdtGrace)).
				Select("max(expires_at)").Row().Scan(&last); e != nil {
				return e
			}
			// Keep checking until the confirmed chain cursor actually crosses the
			// grace boundary, even if our last poll ran just before it.
			delay := deadlineFallback
			switch {
			case page.More:
				delay = time.Second
			case last.Valid && at.Before(last.Time):
				delay = 10 * time.Second
			case last.Valid:
				delay = time.Minute
			}
			when := at.Add(delay)
			next = &when
		}
		return tx.Model(&current).Updates(map[string]any{"lease_until": nil, "next_at": next, "block_number": page.Block, "through_at": page.Through}).Error
	})
	if err != nil {
		return 10 * time.Second, err
	}
	// Another address may be ready. The next iteration parks on the earliest
	// deadline and wakes immediately on a new order.
	return 100 * time.Millisecond, scanErr
}
