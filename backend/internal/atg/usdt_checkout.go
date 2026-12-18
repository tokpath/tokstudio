package atg

import (
	"crypto/rand"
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
	usdtGrace       = 15 * time.Minute
	amountIsolation = 24 * time.Hour
	tailSQL         = "mod(trunc(amount * 1000000), 10000)::int"
	usdtWalletSQL   = "snapshot->>'address' IS NOT NULL AND snapshot->'quote'->>'provider'=? AND snapshot->>'address'=?"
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

// Quotes have no persistent allocation. Pick a random amount strictly less
// than one cent above the base, and credit the whole amount at the same tiers.
// At acceptance we either honor the exact signed price or request a new quote.
func usdtPrice(t *gorm.DB, m PaymentMethod, tiers []Tier, q *Quote) error {
	const choices = 9999
	start, err := rand.Int(rand.Reader, big.NewInt(choices))
	if err != nil {
		return err
	}
	base := q.Amount
	var recent []int
	if err = t.Model(&Order{}).Select(tailSQL).
		Where(usdtWalletSQL, m.Provider, m.Address).
		Where("created_at >= statement_timestamp()-? * interval '1 second' AND expires_at >= statement_timestamp()-? * interval '1 second'",
			(paymentWindow + amountIsolation).Seconds(), amountIsolation.Seconds()).Scan(&recent).Error; err != nil {
		return err
	}
	var seen [10000]bool
	for _, tail := range recent {
		seen[tail] = true
	}
	baseTail := paymentTail(base)
	if baseTail < 0 {
		return ErrQuote
	}
	var due Amount
	for i := 0; i < choices; i++ {
		micros := 1 + (int(start.Int64())+i)%choices
		tail := (baseTail + micros) % 10000
		if tail%10 == 0 || seen[tail] {
			continue
		}
		due = base.Add(quant(big.NewRat(int64(micros), 1_000_000)))
		break
	}
	if due.IsZero() {
		return ErrQuote
	}
	price, err := calculate(tiers, q.Conversion, ledger.Zero(), due, q.Concession)
	if err != nil {
		return err
	}
	q.Price = price
	q.MatchIncrement = due.Sub(base).String()
	return nil
}

func reserveUSDT(t *gorm.DB, o Order) error {
	provider, address := o.Snapshot.Quote.Provider, o.Snapshot.Address
	tail := paymentTail(o.Amount)
	if tail < 0 || tail%10 == 0 {
		return ErrQuote
	}
	// Two previews, even for different amounts, can race for the same tail.
	if err := lock(t, "usdt:"+provider+":"+address+":"+strconv.Itoa(tail)); err != nil {
		return err
	}
	var count int64
	if err := t.Model(&Order{}).Where(usdtWalletSQL, provider, address).
		Where(tailSQL+"=? AND created_at>=? AND expires_at>=?", tail, o.CreatedAt.Add(-paymentWindow-amountIsolation), o.CreatedAt.Add(-amountIsolation)).
		Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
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
