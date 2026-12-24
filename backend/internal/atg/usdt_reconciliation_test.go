package atg

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
)

func TestUSDTIsolateFractionAcrossPricesAndExpiredOrders(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "20000")
	cfg := f.enableWallets(t)
	trc, bep := cfg.Methods[1], cfg.Methods[2]
	a := f.register(t, "precision-a@example.test", "").Customer.ID
	b := f.register(t, "precision-b@example.test", "").Customer.ID
	// Simulate concurrent signed quotes and the previous software's quotes.
	signed := func(customer string, method PaymentMethod, due string) string {
		p, err := f.Preview(ctx, f.op, customer, QuoteInput{MethodID: method.ID, Currency: "USDT", Amount: amt("9.000009")})
		check(t, err)
		if paymentTail(p.Amount)%100 != 0 || paymentTail(p.Amount)%1000 == 0 || p.Amount.Sub(amt("9.000009")).Cmp(amt("0.01")) >= 0 {
			t.Fatal("unusable final amount", p.Amount)
		}
		p.Price, err = calculate(cfg.Tiers, p.Conversion, ledger.Zero(), amt(due), p.Concession)
		check(t, err)
		token, err := f.sign(p.Quote)
		check(t, err)
		return token
	}
	tokA, tokB := signed(a, trc, "10.003217"), signed(b, trc, "9.003217")
	if _, err := f.Accept(ctx, nil, f.op, b, "truncated", signed(b, trc, "10.003000")); !errors.Is(err, ErrQuote) {
		t.Fatal("accepted truncated quote", err)
	}
	age := f.orderClock(t)
	age(4 * time.Hour)
	original, err := f.Accept(ctx, nil, f.op, a, "original", tokA)
	check(t, err)
	_, err = f.Expire(ctx, 20)
	check(t, err)
	age(0)
	// Simulate lost node access from the original (backdated) creation.
	check(t, f.DB.Exec("UPDATE atg_usdt_wallets SET started_at=? WHERE provider=?", original.CreatedAt, usdt.TRON).Error)
	for _, token := range []string{tokB, signed(b, trc, "10.003217")} {
		if _, err = f.Accept(ctx, nil, f.op, b, uuid.NewString(), token); !errors.Is(err, ErrQuote) {
			t.Fatal("reused protected tail", err)
		}
	}
	// The same tail on a different chain cannot affect TRC20 matching.
	other, err := f.Accept(ctx, nil, f.op, b, "other", signed(b, bep, "9.003217"))
	check(t, err)
	for i, value := range []string{"10.0032", "9.003217", "10.003217"} {
		w, d := proof(original, time.Now().UTC(), i)
		d.Amount = amt(value)
		check(t, f.observeDeposit(ctx, w, d))
		var p Payment
		check(t, f.DB.Take(&p, "provider=? AND reference=?", w.Provider, d.Reference).Error)
		if i == 2 && p.ExceptionCode != "late" || i != 2 && p.ExceptionCode != "unmatched" {
			t.Fatal("misassigned", p)
		}
	}
	if f.readUSDT(t, other.ID).ReceiptID != nil || f.readUSDT(t, original.ID).CompletedAt != nil {
		t.Fatal("credited wrong owner")
	}
	f.stock(t, "20000", other.Quantity.String())
}

func TestUSDTReviewKeepsLiveProgressAndPostsOnce(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "6000")
	cfg := f.enableWallets(t)
	u := f.register(t, "history@example.test", "").Customer.ID
	f.orderClock(t)(15 * time.Hour)
	o := f.stableOrder(t, u, cfg.Methods[1])
	_, err := f.Expire(ctx, 10)
	check(t, err)
	w, d := proof(o, o.CreatedAt.Add(14*time.Minute), 4)
	_, wrong := proof(o, o.CreatedAt.Add(14*time.Minute), 5)
	wrong.Amount = amt("0.000003")
	live := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	check(t, f.DB.Exec("UPDATE atg_usdt_wallets SET started_at=?,through_at=?,next_at=now()+interval '5 minutes',review_at=now() WHERE provider=?", o.CreatedAt, live, w.Provider).Error)
	var cutoff time.Time
	for i := range 3 {
		check(t, f.DB.Exec("UPDATE atg_usdt_wallets SET review_at=now() WHERE provider=?", w.Provider).Error)
		restarted := *f.Service
		fake := fakeChain(func(_, _ string, c usdt.Cursor) (usdt.Page, error) {
			if c.Until.IsZero() || !c.Through.IsZero() || c.Since().After(d.PaidAt) || !c.Until.After(d.PaidAt) {
				t.Fatal("review missed old transfer", c)
			}
			if i == 0 {
				cutoff = c.Until
			}
			if i == 1 && !c.Until.Equal(cutoff) {
				t.Fatal("moved incomplete review window")
			}
			if i > 0 && !c.Recorded[usdt.ProofKey(usdt.TRON, d.Reference)] {
				t.Fatal("lost proof after restart")
			}
			return usdt.Page{Through: c.Until, Deposits: []usdt.Deposit{d, wrong}, Partial: i == 0}, nil
		})
		_, err = restarted.ScanUSDT(ctx, w.Provider, fake)
		check(t, err)
		var after wallet
		check(t, f.DB.Take(&after, "provider=?", w.Provider).Error)
		if !after.ThroughAt.Equal(live) || after.NextAt.Before(live) || i > 0 && time.Until(after.ReviewAt) < 59*time.Minute {
			t.Fatal("moved live cursor or busy loop", after)
		}
	}
	var count int64
	check(t, f.DB.Model(&Payment{}).Where("provider=?", w.Provider).Count(&count).Error)
	if count != 2 || f.readUSDT(t, o.ID).CompletedAt == nil {
		t.Fatal("not reconciled once", count)
	}
	var unknown Payment
	check(t, f.DB.Take(&unknown, "exception_code='unmatched'").Error)
	if unknown.OrderID != "" {
		t.Fatal(unknown)
	}
	f.stock(t, amt("6000").Sub(o.Quantity).String(), "0")
}

func TestUSDTFailedProofRetriesWithoutHoldingLaterPayments(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "10000")
	cfg := f.enableWallets(t)
	u := f.register(t, "pending-proof@example.test", "").Customer.ID
	otherBuyer := f.register(t, "other-chain-buyer@example.test", "").Customer.ID
	a, b := f.stableOrder(t, u, cfg.Methods[2]), f.stableOrder(t, otherBuyer, cfg.Methods[2])
	w, d1 := proof(a, a.CreatedAt, 1)
	_, d2 := proof(b, b.CreatedAt, 2)
	d1.Block, d2.Block = 88, 89
	live := b.CreatedAt.Add(time.Millisecond)
	failure := errors.New("receipt temporarily missing")
	alarm := 0
	f.USDTAlert = func(_ context.Context, op, provider string) error {
		if op != f.op || provider != w.Provider {
			t.Fatal("cross-operator alert")
		}
		alarm++
		return nil
	}
	for i := range 4 {
		if i == 0 {
			check(t, f.DB.Exec("UPDATE atg_usdt_wallets SET next_at=now() WHERE provider=?", w.Provider).Error)
		} else {
			check(t, f.DB.Exec("UPDATE atg_usdt_retries SET next_at=now()-interval '1 minute' WHERE provider=?", w.Provider).Error)
		}
		fake := fakeChain(func(_, _ string, c usdt.Cursor) (usdt.Page, error) {
			if i == 0 {
				return usdt.Page{Through: live, Block: 90, Deposits: []usdt.Deposit{d2}, Deferred: []usdt.Proof{{Reference: d1.Reference, Block: 88}}}, nil
			}
			if c.Retry == nil || c.Retry.Reference != d1.Reference || c.Retry.Block != 88 {
				t.Fatal(c)
			}
			if i < 3 {
				return usdt.Page{}, failure
			}
			return usdt.Page{Through: d1.PaidAt, Block: 88, Deposits: []usdt.Deposit{d1}}, nil
		})
		restarted := *f.Service
		_, err := restarted.ScanUSDT(ctx, w.Provider, fake)
		if i == 1 || i == 2 {
			if !errors.Is(err, failure) {
				t.Fatal(err)
			}
		} else {
			check(t, err)
		}
		var after wallet
		check(t, f.DB.Take(&after, "provider=?", w.Provider).Error)
		if after.BlockNumber != 90 || !after.ThroughAt.Equal(live) || f.readUSDT(t, b.ID).CompletedAt == nil || (f.readUSDT(t, a.ID).CompletedAt == nil) != (i < 3) {
			t.Fatal("unrelated transaction stalled or cursor moved", i, after, live, f.readUSDT(t, a.ID).Status, f.readUSDT(t, b.ID).Status)
		}
	}
	var count int64
	check(t, f.DB.Table("atg_usdt_retries").Count(&count).Error)
	if count != 0 || alarm != 1 {
		t.Fatal("retry not cleared or missing alert", count, alarm)
	}
	f.stock(t, amt("10000").Sub(a.Quantity).Sub(b.Quantity).String(), "0")
}

func TestUSDTPostingFailureDoesNotBlockAnotherTRONReceipt(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "9000")
	cfg := f.enableWallets(t)
	u := f.register(t, "isolated@example.test", "").Customer.ID
	otherBuyer := f.register(t, "other-chain-buyer@example.test", "").Customer.ID
	a, b := f.stableOrder(t, u, cfg.Methods[1]), f.stableOrder(t, otherBuyer, cfg.Methods[1])
	w, first := proof(a, a.CreatedAt, 1)
	_, invalid := proof(a, a.CreatedAt, 2)
	invalid.Amount = ledger.Zero()
	_, second := proof(b, b.CreatedAt, 3)
	second.Reference = "trc20:" + strings.Repeat("b", 64) + ":0"
	check(t, f.DB.Exec("UPDATE atg_usdt_wallets SET next_at=now() WHERE provider=?", w.Provider).Error)
	_, err := f.ScanUSDT(ctx, w.Provider, fakeChain(func(_, _ string, c usdt.Cursor) (usdt.Page, error) {
		return usdt.Page{Through: b.CreatedAt.Add(time.Millisecond), Deposits: []usdt.Deposit{first, invalid, second}}, nil
	}))
	check(t, err)
	if f.readUSDT(t, a.ID).CompletedAt != nil || f.readUSDT(t, b.ID).CompletedAt == nil {
		t.Fatal("TRON receipt group was not isolated")
	}
	var key string
	check(t, f.DB.Table("atg_usdt_retries").Select("reference").Row().Scan(&key))
	if key != usdt.ProofKey(w.Provider, first.Reference) {
		t.Fatal(key)
	}
	f.stock(t, amt("9000").Sub(b.Quantity).String(), a.Quantity.String())
}

func TestUSDTUnusedAddressRemovalAndThrottledRecovery(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "1000")
	cfg := f.enableWallets(t)
	u := f.register(t, "throttle@example.test", "").Customer.ID
	p, err := f.Preview(ctx, f.op, u, QuoteInput{MethodID: cfg.Methods[1].ID, Amount: amt("2"), Currency: "USDT"})
	check(t, err)
	cfg.Methods = []PaymentMethod{}
	cfg, err = f.SaveSettings(ctx, nil, f.op, f.owner, cfg)
	check(t, err)
	var count int64
	check(t, f.DB.Model(&wallet{}).Count(&count).Error)
	if count != 0 {
		t.Fatal("unused wallets still registered", count)
	}
	if _, err = f.Accept(ctx, nil, f.op, u, "obsolete", p.Token); !errors.Is(err, ErrQuote) {
		t.Fatal("old quote accepted", err)
	}
	cfg.Methods = []PaymentMethod{{Name: "BNB", Provider: usdt.BSC, Address: bscTestAddress, Enabled: true, Currencies: []string{"USDT"}}}
	cfg, err = f.SaveSettings(ctx, nil, f.op, f.owner, cfg)
	check(t, err)
	o := f.stableOrder(t, u, cfg.Methods[0])
	w, good := proof(o, o.CreatedAt.Add(time.Millisecond), 2)
	_, bad := proof(o, o.CreatedAt, 1)
	good.Block = 30
	for i := range 2 {
		check(t, f.DB.Exec("UPDATE atg_usdt_wallets SET next_at=now() WHERE provider=?", w.Provider).Error)
		_, err = f.ScanUSDT(ctx, w.Provider, fakeChain(func(_, _ string, c usdt.Cursor) (usdt.Page, error) {
			if c.Block != 0 {
				t.Fatal("advanced past a partial page")
			}
			if i == 0 {
				return usdt.Page{Through: good.PaidAt, Block: 30, Deposits: []usdt.Deposit{good}, Deferred: []usdt.Proof{{Reference: bad.Reference, Block: 30}}, Backoff: true, Partial: true}, nil
			}
			if !c.Recorded[bad.Reference] || !c.Recorded[good.Reference] {
				t.Fatal("lost verified or deferred proof")
			}
			return usdt.Page{Through: good.PaidAt, Block: 30}, nil
		}))
		var after wallet
		check(t, f.DB.Take(&after, "provider=?", w.Provider).Error)
		if i == 0 {
			if !errors.Is(err, usdt.ErrThrottled) || time.Until(after.NextAt) < 50*time.Second || f.readUSDT(t, o.ID).CompletedAt == nil {
				t.Fatal("lost work or rate limit ignored", err, after)
			}
		} else if err != nil || after.BlockNumber != 30 || after.Failures != 0 {
			t.Fatal("did not recover", err, after)
		}
	}
}
