package atg

import (
	"errors"
	"math/big"
	"strconv"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

var ErrWallet = errors.New("invalid or unavailable USDT receiving address")

const (
	usdtGrace     = 15 * time.Minute
	tailIsolation = time.Hour
	// Preserve the previous horizon for reconciliation and wallet retirement.
	lateLookup    = 24*time.Hour + paymentWindow
	tailSQL       = "mod(trunc(amount * 1000000), 10000)::int"
	usdtWalletSQL = "snapshot->>'address' IS NOT NULL AND snapshot->'quote'->>'provider'=? AND snapshot->>'address'=?"
)

func syncWallets(t *gorm.DB, op string, before, after []PaymentMethod) error {
	// Retiring a method never redirects or stops monitoring an outstanding order.
	enabled := func(list []PaymentMethod, m PaymentMethod) bool {
		for _, v := range list {
			if v.Enabled && v.Provider == m.Provider && m.Address == v.Address {
				return true
			}
		}
		return false
	}
	for _, m := range before {
		if m.Enabled && usdt.Supported(m.Provider) && !enabled(after, m) {
			// A never-used address has no orders or history to reconcile.
			if err := t.Exec(`DELETE FROM atg_usdt_wallets WHERE operator_id=? AND provider=? AND address=? AND started_at IS NULL
				AND NOT EXISTS (SELECT 1 FROM atg_orders WHERE `+usdtWalletSQL+`)`, op, m.Provider, m.Address, m.Provider, m.Address).Error; err != nil {
				return err
			}
			if err := t.Exec("UPDATE atg_usdt_wallets SET retired_at=clock_timestamp() WHERE operator_id=? AND provider=? AND address=?", op, m.Provider, m.Address).Error; err != nil {
				return err
			}
		}
	}
	for _, m := range after {
		if !m.Enabled || !usdt.Supported(m.Provider) || enabled(before, m) {
			continue
		}
		q := t.Exec(`INSERT INTO atg_usdt_wallets(provider,address,operator_id) VALUES (?,?,?)
    ON CONFLICT(provider,address) DO UPDATE SET retired_at=NULL
    WHERE atg_usdt_wallets.operator_id=excluded.operator_id`, m.Provider, m.Address, op)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 {
			return ErrWallet
		}
		// Do not reset the lower bound while a delayed proof or review is
		// still pending for this wallet, even if the live scan has ended.
		if err := t.Exec(`UPDATE atg_usdt_wallets w SET started_at=NULL,through_at=NULL,block_number=0
			WHERE provider=? AND address=? AND next_at IS NULL AND review_at IS NULL AND started_at IS NOT NULL
			AND NOT EXISTS (SELECT 1 FROM atg_usdt_retries r WHERE r.provider=w.provider AND r.address=w.address)`,
			m.Provider, m.Address).Error; err != nil {
			return err
		}
	}
	return nil
}

// The four digits after cents identify a payment even if a sender deducts
// a whole-cent fee. Always match the full amount, never the tail alone.
func paymentTail(amount Amount) int {
	micros := new(big.Rat).Mul(amount.Rat(), big.NewRat(1_000_000, 1))
	if !micros.IsInt() {
		return -1
	}
	return int(new(big.Int).Mod(micros.Num(), big.NewInt(10_000)).Int64())
}

// All amounts use integer micro-USDT for comparison, regardless of display
// precision. A full amount cannot be reused while its four-digit tail is held.
type tailUse struct {
	Tail int
	Held bool
	Last time.Time
}
type allocation map[int]tailUse

// Live progress and outstanding proof ranges have independent lifetimes. A
// healthy address releases normal orders one hour after creation. An outage
// extends only the affected interval. Yesterday's history is a preference,
// never an extra lock.
func tailUsage(t *gorm.DB, provider, address string, at time.Time) (allocation, error) {
	var rows []tailUse
	err := t.Raw(`WITH w AS (
      SELECT provider,address,operator_id, coalesce(through_at,started_at,?) AS scanned
      FROM atg_usdt_wallets WHERE provider=? AND address=? AND retired_at IS NULL
    ), uses AS (
      SELECT o.amount,o.created_at, o.created_at>? OR
        (o.receipt_id IS NULL AND o.expires_at+interval '15 minutes'>w.scanned) AS held
      FROM w JOIN atg_orders o ON o.snapshot->>'address'=w.address AND o.snapshot->'quote'->>'provider'=w.provider
      WHERE o.snapshot->>'address' IS NOT NULL AND o.created_at>=least(?,w.scanned-interval '30 minutes')
      UNION ALL
      SELECT o.amount,o.created_at,true FROM w JOIN atg_orders o ON o.snapshot->>'address'=w.address AND o.snapshot->'quote'->>'provider'=w.provider
      WHERE o.chain_seen_at IS NOT NULL AND o.receipt_id IS NULL
      UNION ALL
      SELECT o.amount,o.created_at,true FROM w
      JOIN atg_usdt_retries r ON r.provider=w.provider AND r.address=w.address
      JOIN atg_orders o ON o.snapshot->>'address'=w.address AND o.snapshot->'quote'->>'provider'=w.provider
        AND o.created_at>=r.protect_from-interval '30 minutes' AND o.created_at<=r.protect_until
        AND (r.amount IS NULL OR r.amount=o.amount)
      WHERE o.snapshot->>'address' IS NOT NULL AND o.receipt_id IS NULL
      UNION ALL
      SELECT p.amount,p.created_at,true FROM w JOIN atg_receipts p
        ON p.operator_id=w.operator_id AND p.provider=w.provider AND p.receiving_address=w.address
      WHERE p.exception_code<>'' AND p.resolved_at IS NULL AND p.order_id IS NOT NULL
    )
    SELECT `+tailSQL+` AS tail,bool_or(held) AS held,max(created_at) AS last FROM uses GROUP BY 1`,
		at, provider, address, at.Add(-tailIsolation), at.Add(-24*time.Hour)).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	uses := make(allocation, len(rows))
	for _, r := range rows {
		uses[r.Tail] = r
	}
	return uses, nil
}

// Within each precision prefer the smallest positive addition that has not
// been used recently. Recycle the oldest free tail before adding a digit.
// Never adjust downwards, even if the base already has six fractional digits.
func (a allocation) increment(base int) int {
	if base < 0 {
		return 0
	}
	for _, step := range []int{100, 10, 1} {
		var oldest time.Time
		best := 0
		for add := step - base%step; add < 10000; add += step {
			tail := (base + add) % 10000
			if tail%(10*step) == 0 {
				continue
			}
			usage := a[tail]
			if usage.Held {
				continue
			}
			if usage.Last.IsZero() {
				return add
			}
			if best == 0 || usage.Last.Before(oldest) {
				oldest, best = usage.Last, add
			}
		}
		if best > 0 {
			return best
		}
	}
	return 0
}

func usdtPrice(t *gorm.DB, m PaymentMethod, tiers []Tier, q *Quote) error {
	at, err := now(t)
	if err != nil {
		return err
	}
	usage, err := tailUsage(t, m.Provider, m.Address, at)
	if err != nil {
		return err
	}
	micros := usage.increment(paymentTail(q.Amount))
	if micros == 0 {
		return ErrQuote
	}
	extra := quant(big.NewRat(int64(micros), 1_000_000))
	price, err := calculate(tiers, q.Conversion, ledger.Zero(), q.Amount.Add(extra), q.Concession)
	if err != nil {
		return err
	}
	q.Price = price
	q.MatchIncrement = extra.String()
	return nil
}

func reserveUSDT(t *gorm.DB, o Order) error {
	provider, address := o.Snapshot.Quote.Provider, o.Snapshot.Address
	tail := paymentTail(o.Amount)
	if tail <= 0 || tail%1000 == 0 {
		return ErrQuote
	}
	if err := lock(t, "usdt:"+provider+":"+address+":"+strconv.Itoa(tail)); err != nil {
		return err
	}
	usage, err := tailUsage(t, provider, address, o.CreatedAt)
	if err != nil {
		return err
	}
	if usage[tail].Held {
		return ErrQuote
	}
	q := t.Exec(`UPDATE atg_usdt_wallets SET
   started_at=COALESCE(started_at,?), next_at=LEAST(next_at,clock_timestamp()+interval '10 seconds'),
   review_at=CASE WHEN provider='usdt_trc20' THEN COALESCE(review_at,clock_timestamp()+interval '1 hour') END
   WHERE operator_id=? AND provider=? AND address=? AND retired_at IS NULL`, o.CreatedAt, o.OperatorID, provider, address)
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected != 1 {
		return ErrQuote
	}
	return nil
}
