package atg

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type wallet struct {
	Provider                 string `gorm:"primaryKey"`
	Address                  string `gorm:"primaryKey"`
	OperatorID               string
	StartedAt                time.Time
	ThroughAt                time.Time
	BlockNumber              uint64
	NextAt                   time.Time
	RetiredAt                *time.Time
	LeaseUntil               time.Time
	ReviewAt                 time.Time
	ReviewUntil              time.Time
	Failures, ReviewFailures int
}

func (wallet) TableName() string { return "atg_usdt_wallets" }

type USDTReader interface {
	Read(context.Context, string, string, usdt.Cursor) (usdt.Page, error)
}

// Live scanning, index reconciliation and deferred proofs share the existing
// per-chain loop and wallet lease. An idle wallet has no deadlines.
const walletDue = `least(w.next_at, w.review_at, (SELECT min(r.next_at)
 FROM atg_usdt_retries r WHERE r.provider=w.provider AND r.address=w.address))`

func (s *Service) ScanUSDT(ctx context.Context, provider string, reader USDTReader) (time.Duration, error) {
	if !usdt.Supported(provider) {
		return time.Minute, ErrInvalid
	}
	var w wallet
	t := s.DB.WithContext(ctx)
	err := t.Raw(`WITH due AS (
    SELECT provider,address FROM atg_usdt_wallets w
    WHERE provider=? AND `+walletDue+`<=statement_timestamp() AND (lease_until IS NULL OR lease_until<=statement_timestamp())
    ORDER BY `+walletDue+` LIMIT 1 FOR UPDATE SKIP LOCKED)
   UPDATE atg_usdt_wallets w SET lease_until=clock_timestamp()+interval '75 seconds' FROM due
   WHERE w.provider=due.provider AND w.address=due.address RETURNING w.*`, provider).Scan(&w).Error
	if err != nil {
		return 10 * time.Second, err
	}
	if w.Address == "" {
		var next sql.NullTime
		var at time.Time
		err = t.Raw(`SELECT min(greatest(`+walletDue+`,lease_until)),clock_timestamp()
     FROM atg_usdt_wallets w WHERE provider=?`, provider).Row().Scan(&next, &at)
		if err != nil {
			return 10 * time.Second, err
		}
		if !next.Valid {
			return deadlineFallback, nil
		}
		return max(time.Second, min(deadlineFallback, next.Time.Sub(at))), nil
	}
	cursor, err := w.cursor(t)
	if err != nil {
		return 10 * time.Second, err
	}
	call, cancel := context.WithTimeout(ctx, 50*time.Second)
	page, scanErr := reader.Read(call, provider, w.Address, cursor)
	cancel()
	if scanErr == nil {
		scanErr = s.saveProofs(ctx, t, w, cursor, &page)
	}
	var failures int
	err = t.Transaction(func(tx *gorm.DB) error {
		var current wallet
		if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&current, "provider=? AND address=?", provider, w.Address).Error; e != nil {
			return e
		}
		if !current.LeaseUntil.Equal(w.LeaseUntil) {
			return nil
		}
		at, e := now(tx)
		if e != nil {
			return e
		}
		if scanErr == nil {
			// Only advance after every outstanding proof has a durable retry.
			for _, proof := range page.Deferred {
				from, until := cursor.Since(), page.Through
				if !proof.At.Before(from) && !proof.At.After(until) {
					from, until = proof.At, proof.At
				}
				if e = tx.Exec(`INSERT INTO atg_usdt_retries(provider,address,reference,block_number,next_at,protect_from,protect_until,amount)
                VALUES (?,?,?,?,?,?,?,NULLIF(CAST(? AS numeric),0)) ON CONFLICT DO NOTHING`, provider, w.Address, proof.Reference, proof.Block, at.Add(time.Minute), from, until, proof.Amount).Error; e != nil {
					return e
				}
			}
		}
		if scanErr == nil && cursor.Retry == nil && cursor.Until.IsZero() {
			if e = current.observe(tx, at, page); e != nil {
				return e
			}
		}
		changes := map[string]any{"lease_until": nil}
		if scanErr == nil && page.Backoff {
			scanErr = usdt.ErrThrottled
		}
		switch {
		case cursor.Retry != nil:
			failures, e = current.finishRetry(tx, cursor.Retry.Reference, at, scanErr)
		case !cursor.Until.IsZero():
			failures, e = current.finishReview(tx, changes, at, cursor.Until, page, scanErr)
		default:
			failures, e = current.finishLive(tx, changes, at, page, scanErr)
		}
		if e != nil {
			return e
		}
		return tx.Model(&current).Updates(changes).Error
	})
	if err != nil {
		return 10 * time.Second, err
	}
	// An unavailable notification service must never block payments.
	if failures >= 3 && s.USDTAlert != nil {
		if err = s.USDTAlert(ctx, w.OperatorID, provider); err != nil {
			return time.Second, errors.Join(scanErr, err)
		}
	}
	return 100 * time.Millisecond, scanErr
}

func (w wallet) cursor(t *gorm.DB) (usdt.Cursor, error) {
	var retry struct {
		Reference   string
		BlockNumber uint64
		NextAt      time.Time
	}
	if e := t.Raw(`SELECT reference,block_number,next_at FROM atg_usdt_retries
	WHERE provider=? AND address=? ORDER BY next_at LIMIT 1`, w.Provider, w.Address).Scan(&retry).Error; e != nil {
		return usdt.Cursor{}, e
	}
	c := usdt.Cursor{Started: w.StartedAt, Through: w.ThroughAt, Block: w.BlockNumber}
	if !w.ReviewAt.IsZero() && (w.NextAt.IsZero() || w.ReviewAt.Before(w.NextAt)) {
		// Freeze the window through pagination and restarts. Leave the most
		// recent five minutes to the live overlap until the next review.
		end := w.ReviewUntil
		if end.IsZero() {
			end = w.ReviewAt.Add(-5 * time.Minute)
		}
		start := end.Add(-24 * time.Hour)
		if start.Before(w.StartedAt) {
			start = w.StartedAt
		}
		c = usdt.Cursor{Started: start, Until: end}
		w.NextAt = w.ReviewAt
	}
	if retry.Reference != "" && (w.NextAt.IsZero() || retry.NextAt.Before(w.NextAt)) {
		return usdt.Cursor{Started: w.StartedAt, Retry: &usdt.Proof{Reference: retry.Reference, Block: retry.BlockNumber}}, nil
	}
	if c.Until.IsZero() {
		if err := t.Raw(`SELECT EXISTS (SELECT 1 FROM atg_orders WHERE `+usdtWalletSQL+`
            AND receipt_id IS NULL AND created_at>=statement_timestamp()-interval '30 minutes')`, w.Provider, w.Address).Row().Scan(&c.Watch); err != nil {
			return c, err
		}
		if w.Provider == usdt.TRON {
			if err := t.Raw(`SELECT chain_reference AS reference,chain_seen_at AS at FROM atg_orders WHERE `+usdtWalletSQL+`
                AND chain_seen_at IS NOT NULL AND receipt_id IS NULL ORDER BY chain_seen_at`, w.Provider, w.Address).Scan(&c.Expected).Error; err != nil {
				return c, err
			}
		}
	}
	var refs []string
	if e := t.Raw(`SELECT reference FROM atg_receipts WHERE receiving_address<>'' AND operator_id=? AND provider=? AND receiving_address=? AND paid_at>=?
	UNION ALL SELECT reference FROM atg_usdt_retries WHERE provider=? AND address=?`, w.OperatorID, w.Provider, w.Address, c.Since(), w.Provider, w.Address).Scan(&refs).Error; e != nil {
		return c, e
	}
	c.Recorded = make(map[string]bool, len(refs))
	for _, ref := range refs {
		c.Recorded[usdt.ProofKey(w.Provider, ref)] = true
	}
	return c, nil
}

// Persist each TRON transaction atomically (a single receipt can contain
// multiple transfers). A failed posting can be re-read independently.
// A crash before cursor commit replays already recorded deposits harmlessly.
func (s *Service) saveProofs(ctx context.Context, t *gorm.DB, w wallet, c usdt.Cursor, page *usdt.Page) error {
	if page.Through.IsZero() || page.Through.Before(c.Through) || page.Block < c.Block || page.Through.After(time.Now().Add(10*time.Second)) ||
		!c.Until.IsZero() && !page.Through.Equal(c.Until) {
		return errors.New("USDT cursor outside valid range")
	}
	if c.Retry != nil && (len(page.Deposits) == 0 || len(page.Deferred) != 0) {
		return ErrReceipt
	}
	groups := make(map[string][]usdt.Deposit)
	var keys []string
	for _, d := range page.Deposits {
		key := usdt.ProofKey(w.Provider, d.Reference)
		if c.Retry != nil && (key != c.Retry.Reference || d.Block != c.Retry.Block) {
			return ErrReceipt
		}
		if _, ok := groups[key]; !ok {
			keys = append(keys, key)
		}
		groups[key] = append(groups[key], d)
	}
	for _, key := range keys {
		deposits := groups[key]
		err := t.Transaction(func(tx *gorm.DB) error {
			for _, d := range deposits {
				if d.PaidAt.Before(w.StartedAt) || d.PaidAt.After(page.Through) {
					return ErrReceipt
				}
				if e := s.recordDeposit(ctx, tx, w, d); e != nil {
					return e
				}
			}
			return nil
		})
		if err != nil {
			if ctx.Err() != nil || c.Retry != nil {
				return err
			}
			proof := usdt.Proof{Reference: key, Block: deposits[0].Block, At: deposits[0].PaidAt}
			if len(deposits) == 1 {
				proof.Amount = deposits[0].Amount
			}
			page.Deferred = append(page.Deferred, proof)
		}
	}
	return nil
}

func scanBackoff(failures int, err error) time.Duration {
	start := 20 * time.Second
	if errors.Is(err, usdt.ErrThrottled) {
		start = time.Minute
	}
	return min(10*time.Minute, start<<min(failures-1, 5))
}

func (w wallet) finishLive(t *gorm.DB, changes map[string]any, at time.Time, page usdt.Page, scanErr error) (int, error) {
	if scanErr != nil {
		n := w.Failures + 1
		changes["failures"], changes["next_at"] = n, at.Add(scanBackoff(n, scanErr))
		return n, nil
	}
	changes["failures"] = 0
	if page.Partial {
		changes["next_at"] = at.Add(time.Second)
		return 0, nil
	}
	changes["block_number"], changes["through_at"] = page.Block, page.Through
	if w.RetiredAt != nil && !page.Through.Before(w.RetiredAt.Add(lateLookup)) {
		changes["next_at"] = nil
		return 0, nil
	}
	var last sql.NullTime
	if e := t.Model(&Order{}).Where(usdtWalletSQL, w.Provider, w.Address).
		Where("created_at>=? AND status IN ('pending','expired','closed') AND receipt_id IS NULL", page.Through.Add(-paymentWindow-usdtGrace)).
		Select("max(expires_at)").Row().Scan(&last); e != nil {
		return 0, e
	}
	delay := deadlineFallback
	switch {
	case page.More:
		delay = time.Second
	case last.Valid && at.Before(last.Time):
		delay = 10 * time.Second
	case last.Valid:
		delay = time.Minute
	}
	changes["next_at"] = at.Add(delay)
	return 0, nil
}

func (w wallet) finishReview(t *gorm.DB, changes map[string]any, at, end time.Time, page usdt.Page, scanErr error) (int, error) {
	changes["review_until"] = end
	if scanErr != nil {
		n := w.ReviewFailures + 1
		changes["review_failures"], changes["review_at"] = n, at.Add(scanBackoff(n, scanErr))
		return n, nil
	}
	changes["review_failures"] = 0
	if page.Partial {
		changes["review_at"] = at.Add(time.Second)
		return 0, nil
	}
	changes["review_until"], changes["review_at"] = nil, nil
	var recent bool
	if e := t.Raw("SELECT EXISTS (SELECT 1 FROM atg_orders WHERE "+usdtWalletSQL+" AND created_at>=?)",
		w.Provider, w.Address, end.Add(-24*time.Hour-paymentWindow-usdtGrace)).Row().Scan(&recent); e != nil {
		return 0, e
	}
	if recent {
		// After a long outage, skip redundant hourly overlaps but never
		// leave a gap between two completed windows.
		next := at.Add(time.Hour)
		if catchup := end.Add(24*time.Hour + 5*time.Minute); catchup.Before(next) {
			next = catchup
		}
		changes["review_at"] = next
	}
	return 0, nil
}

func (w wallet) finishRetry(t *gorm.DB, ref string, at time.Time, err error) (int, error) {
	if err == nil {
		return 0, t.Exec("DELETE FROM atg_usdt_retries WHERE provider=? AND address=? AND reference=?", w.Provider, w.Address, ref).Error
	}
	var attempts int
	e := t.Raw(`UPDATE atg_usdt_retries SET attempts=attempts+1,
	next_at=?::timestamptz + CASE WHEN attempts=1 THEN interval '2 minutes' WHEN attempts=2 THEN interval '10 minutes' ELSE interval '1 hour' END
	WHERE provider=? AND address=? AND reference=? RETURNING attempts`, at, w.Provider, w.Address, ref).Row().Scan(&attempts)
	return attempts, e
}
