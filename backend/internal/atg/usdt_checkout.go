package atg

import (
	"crypto/rand"
	"errors"
	"math/big"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

var ErrWallet = errors.New("invalid or unavailable USDT receiving address")

const (
	usdtGrace       = 15 * time.Minute
	amountIsolation = 2 * time.Hour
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
    ON CONFLICT(provider,address) DO UPDATE SET retired_at=NULL,
     started_at=CASE WHEN atg_usdt_wallets.next_at IS NOT NULL THEN atg_usdt_wallets.started_at END,
     through_at=CASE WHEN atg_usdt_wallets.next_at IS NOT NULL THEN atg_usdt_wallets.through_at END,
     block_number=CASE WHEN atg_usdt_wallets.next_at IS NOT NULL THEN atg_usdt_wallets.block_number ELSE 0 END
    WHERE atg_usdt_wallets.operator_id=excluded.operator_id`, m.Provider, m.Address, op)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 {
			return ErrWallet
		}
	}
	return nil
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
	var recent []struct {
		Amount Amount
		Last   time.Time
	}
	if err = t.Model(&Order{}).Select("amount,MAX(expires_at) AS last").
		Where(usdtWalletSQL, m.Provider, m.Address).
		Where("created_at >= statement_timestamp()-interval '24 hours' AND amount>? AND amount<?", base, base.Add(ledger.MustDecimal("0.01"))).
		Group("amount").Scan(&recent).Error; err != nil {
		return err
	}
	seen := make(map[string]time.Time, len(recent))
	for _, r := range recent {
		seen[r.Amount.String()] = r.Last
	}
	var due Amount
	oldest := time.Now().UTC().Add(-amountIsolation)
	for i := 0; i < choices; i++ {
		micros := 1 + (int(start.Int64())+i)%choices
		candidate := base.Add(quant(big.NewRat(int64(micros), 1_000_000)))
		// Never assign a round payment another buyer could send by dropping
		// the distinguishing tail on a different order.
		if fiat(candidate.Rat(), "USD", false).Cmp(candidate) == 0 {
			continue
		}
		last := seen[candidate.String()]
		if last.Before(oldest) {
			due, oldest = candidate, last
			if last.IsZero() {
				break
			}
		}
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
	// Serialize buyers of this exact amount across customer sessions. The signed
	// quote may have been generated concurrently or accepted under a second key.
	if err := lock(t, "usdt:"+provider+":"+address+":"+o.Amount.String()); err != nil {
		return err
	}
	var count int64
	if err := t.Model(&Order{}).Where(usdtWalletSQL, provider, address).
		Where("amount=? AND created_at>=? AND expires_at>=?", o.Amount, o.CreatedAt.Add(-paymentWindow-amountIsolation), o.CreatedAt.Add(-amountIsolation)).
		Count(&count).Error; err != nil {
		return err
	}
	if count != 0 {
		return ErrQuote
	}
	q := t.Exec(`UPDATE atg_usdt_wallets SET
   started_at=COALESCE(started_at,?), next_at=LEAST(next_at,clock_timestamp()+interval '10 seconds')
   WHERE operator_id=? AND provider=? AND address=? AND retired_at IS NULL`, o.CreatedAt, o.OperatorID, provider, address)
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected != 1 {
		return ErrQuote
	}
	return nil
}
