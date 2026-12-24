package atg

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

const (
	tronTestAddress = "TDp4x8kCJ6aHz8wnqZgkaVQAm2ajH1og3L"
	bscTestAddress  = "0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359"
)

func (f fixture) enableWallets(t *testing.T) Settings {
	t.Helper()
	ctx := t.Context()
	cfg, err := f.Settings(ctx, nil, f.op)
	check(t, err)
	cfg.Methods = append(cfg.Methods,
		PaymentMethod{Name: "TRON", Provider: usdt.TRON, Enabled: true, Address: tronTestAddress, Currencies: []string{"USDT"}},
		PaymentMethod{Name: "BSC", Provider: usdt.BSC, Enabled: true, Address: strings.ToLower(bscTestAddress), Currencies: []string{"USDT"}})
	cfg, err = f.SaveSettings(ctx, nil, f.op, f.owner, cfg)
	check(t, err)
	if cfg.Methods[2].Address != bscTestAddress {
		t.Fatal("not canonical")
	}
	return cfg
}
func (f fixture) stableOrder(t *testing.T, user string, m PaymentMethod) Order {
	t.Helper()
	p, err := f.Preview(t.Context(), f.op, user, QuoteInput{MethodID: m.ID, Currency: "USDT", Quantity: amt("100")})
	check(t, err)
	if p.Amount.Cmp(amt("1")) <= 0 || p.Amount.Cmp(amt("1.01")) >= 0 || p.Quantity.Cmp(product(amt("100"), p.Amount)) != 0 || p.MatchIncrement != p.Amount.Sub(amt("1")).String() {
		t.Fatal("wrong payment tail or credit", p.Price)
	}
	order, err := f.Accept(t.Context(), nil, f.op, user, uuid.NewString(), p.Token)
	check(t, err)
	if order.NextCheckAt != nil || order.Snapshot.Address != m.Address || order.ExpiresAt.Sub(order.CreatedAt) != 15*time.Minute {
		t.Fatal("incorrect checkout terms", order)
	}
	return order
}
func proof(o Order, paidAt time.Time, n int) (wallet, usdt.Deposit) {
	prefix := "trc20:"
	if o.Snapshot.Quote.Provider == usdt.BSC {
		prefix = "bep20:0x"
	}
	return wallet{OperatorID: o.OperatorID, Address: o.Snapshot.Address, Provider: o.Snapshot.Quote.Provider}, usdt.Deposit{
		Reference: fmt.Sprintf("%s%064x:%d", prefix, 1234, n), PaidAt: paidAt, Amount: o.Amount}
}
func (f fixture) readUSDT(t *testing.T, id string) Order {
	t.Helper()
	var o Order
	check(t, f.DB.Take(&o, "id=?", id).Error)
	return o
}

type fakeChain func(provider, address string, c usdt.Cursor) (usdt.Page, error)

func (f fixture) observeDeposit(ctx context.Context, w wallet, d usdt.Deposit) error {
	return f.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error { return f.recordDeposit(ctx, tx, w, d) })
}

func (fn fakeChain) Read(_ context.Context, provider, address string, c usdt.Cursor) (usdt.Page, error) {
	return fn(provider, address, c)
}

func TestUSDTSharedScanCursorAndRestart(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "10000")
	cfg := f.enableWallets(t)
	user := f.register(t, "chain-worker@example.test", "").Customer.ID
	scope := func() wallet {
		var w wallet
		check(t, f.DB.Take(&w, "provider=?", usdt.TRON).Error)
		return w
	}
	due := func() {
		check(t, f.DB.Exec("UPDATE atg_usdt_wallets SET next_at=now() WHERE provider=?", usdt.TRON).Error)
	}
	var calls int
	var page usdt.Page
	var failure error
	var lastCursor usdt.Cursor
	fake := fakeChain(func(provider, address string, c usdt.Cursor) (usdt.Page, error) {
		calls++
		lastCursor = c
		if provider != usdt.TRON || address != tronTestAddress || c.Started.IsZero() {
			t.Fatal("crossed scope", provider, address, c)
		}
		return page, failure
	})
	wait, err := f.ScanUSDT(ctx, usdt.TRON, fake)
	check(t, err)
	if calls != 0 || wait != deadlineFallback {
		t.Fatal("no purchase should not call node")
	}
	otherBuyer := f.register(t, "other-chain-buyer@example.test", "").Customer.ID
	a, b := f.stableOrder(t, user, cfg.Methods[1]), f.stableOrder(t, otherBuyer, cfg.Methods[1])
	if a.Amount.Cmp(b.Amount) == 0 {
		t.Fatal("duplicate payable amount")
	}
	due()
	failure = errors.New("timeout")
	if _, err = f.ScanUSDT(ctx, usdt.TRON, fake); !errors.Is(err, failure) || !scope().ThroughAt.IsZero() {
		t.Fatal("failed poll advanced cursor", err)
	}
	restarted := *f.Service
	failure = nil
	page = usdt.Page{Through: b.CreatedAt}
	due()
	_, err = restarted.ScanUSDT(ctx, usdt.TRON, fake)
	check(t, err)
	if n := time.Until(scope().NextAt); n < 7*time.Second || n > 11*time.Second {
		t.Fatal("wrong active interval", n)
	}
	_, paymentA := proof(a, a.CreatedAt, 1)
	_, paymentB := proof(b, b.CreatedAt, 2)
	page.Through = b.CreatedAt.Add(time.Millisecond)
	page.Partial = true
	page.Deposits = []usdt.Deposit{paymentA, paymentA, paymentB}
	due()
	_, err = restarted.ScanUSDT(ctx, usdt.TRON, fake)
	check(t, err)
	if !scope().ThroughAt.Equal(b.CreatedAt) || time.Until(scope().NextAt) > 2*time.Second {
		t.Fatal("partially read range skipped", scope())
	}
	page.Partial, page.Deposits = false, nil
	due()
	_, err = f.ScanUSDT(ctx, usdt.TRON, fake)
	check(t, err)
	if !lastCursor.Recorded[strings.TrimSuffix(paymentB.Reference, ":2")] || !lastCursor.Through.Equal(b.CreatedAt) {
		t.Fatal("persisted proof lost on restart", lastCursor)
	}
	if !scope().ThroughAt.Equal(page.Through) || calls != 4 || time.Until(scope().NextAt) < 9*time.Minute {
		t.Fatal("shared scan did not park", scope(), calls)
	}
	f.stock(t, amt("10000").Sub(a.Quantity).Sub(b.Quantity).String(), "0")
	// A restarted worker must also query during the grace period after expiry.
	age := f.orderClock(t)
	age(23 * time.Minute)
	order := f.stableOrder(t, user, cfg.Methods[1])
	_, err = f.Expire(ctx, 100)
	check(t, err)
	check(t, f.DB.Exec("UPDATE atg_usdt_wallets SET next_at=now(),started_at=?,through_at=NULL WHERE provider=?", order.CreatedAt, usdt.TRON).Error)
	page = usdt.Page{Through: time.Now().UTC().Add(-time.Minute)}
	_, err = restarted.ScanUSDT(ctx, usdt.TRON, fake)
	check(t, err)
	if d := time.Until(scope().NextAt); d < 55*time.Second || d > 61*time.Second {
		t.Fatal("wrong grace interval", d)
	}
	_, p := proof(order, order.CreatedAt.Add(18*time.Minute), 4)
	page.Deposits = []usdt.Deposit{p}
	due()
	_, err = restarted.ScanUSDT(ctx, usdt.TRON, fake)
	check(t, err)
	if f.readUSDT(t, order.ID).CompletedAt == nil {
		t.Fatal("missed expired order")
	}
}

func TestUSDTQuotesColdAmountsAndRotation(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "5000")
	cfg := f.enableWallets(t)
	m := cfg.Methods[1]
	user := f.register(t, "stable@example.test", "").Customer.ID
	if _, err := f.Preview(ctx, f.op, user, QuoteInput{Currency: "USDT", Amount: amt("1")}); !errors.Is(err, ErrInvalid) {
		t.Fatal("must choose a network", err)
	}
	p, err := f.Preview(ctx, f.op, user, QuoteInput{MethodID: m.ID, Currency: "USDT", Amount: amt("2")})
	check(t, err)
	f.stock(t, "5000", "0")
	var wakeCount int64
	check(t, f.DB.Model(&wallet{}).Where("next_at IS NOT NULL").Count(&wakeCount).Error)
	if wakeCount != 0 {
		t.Fatal("preview woke scanner")
	}
	user2 := f.register(t, "other@example.test", "").Customer.ID
	copyQuote := p.Quote
	copyQuote.CustomerID = user2
	token, err := f.sign(copyQuote)
	check(t, err)
	type result struct {
		o   Order
		err error
	}
	results := make(chan result, 2)
	for k, v := range map[string]string{user: p.Token, user2: token} {
		go func() { order, e := f.Accept(ctx, nil, f.op, k, "same-race", v); results <- result{order, e} }()
	}
	first, second := <-results, <-results
	if first.err != nil {
		first, second = second, first
	}
	check(t, first.err)
	if !errors.Is(second.err, ErrQuote) {
		t.Fatal("same address and amount assigned twice", second.err)
	}
	o := first.o
	var key string
	if o.CustomerID == user {
		key = p.Token
	} else {
		key = token
	}
	again, err := f.Accept(ctx, nil, f.op, o.CustomerID, "same-race", key)
	check(t, err)
	if again.ID != o.ID {
		t.Fatal("retry changed order")
	}
	f.stock(t, "5000", o.Quantity.String())
	if _, err = f.Receive(ctx, nil, f.op, f.owner, bankProof(o)); !errors.Is(err, ErrReceipt) {
		t.Fatal("staff credited an online order", err)
	}
	if err = f.Notify(ctx, usdt.TRON, nil, []byte("{}")); !errors.Is(err, ErrInvalid) {
		t.Fatal("USDT accepted a callback")
	}
	_, err = f.Close(ctx, nil, f.op, o.CustomerID, o.ID)
	check(t, err)
	if _, err = f.Accept(ctx, nil, f.op, o.CustomerID, "same-again", key); !errors.Is(err, ErrQuote) {
		t.Fatal("close bypassed cooldown", err)
	}
	cfg.Methods[1].Enabled = false
	_, err = f.SaveSettings(ctx, nil, f.op, f.owner, cfg)
	check(t, err)
	w, deposit := proof(o, o.CreatedAt, 1)
	check(t, f.observeDeposit(ctx, w, deposit))
	if f.readUSDT(t, o.ID).CompletedAt == nil {
		t.Fatal("deactivation lost old payment")
	}
	f.stock(t, amt("5000").Sub(o.Quantity).String(), "0")
}
func TestUSDTGraceAndFinalityReplays(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "10000")
	cfg := f.enableWallets(t)
	sponsor := f.register(t, "sponsor-chain@example.test", "")
	_, err := f.Incentives.GrantQualification(ctx, nil, f.owner, f.op, sponsor.Customer.ID, "test")
	check(t, err)
	_, err = f.Incentives.SetPolicy(ctx, nil, f.owner, f.op, incentives.PolicyInput{ThresholdATG: amt("10"), DirectRate: amt("0.05")})
	check(t, err)
	user := f.register(t, "grace@example.test", sponsor.InviteCode).Customer.ID
	age := f.orderClock(t)
	balance := amt("10000")
	for i, tc := range []struct {
		age, paid time.Duration
		want      string
	}{
		{time.Minute, 20 * time.Second, "completed"}, {22 * time.Minute, 18 * time.Minute, "supplemented"},
		{31 * time.Minute, 14 * time.Minute, "supplemented"}, {42 * time.Minute, 30 * time.Minute, "supplemented"},
		{42 * time.Minute, 30*time.Minute + time.Millisecond, "late"},
	} {
		age(tc.age)
		o := f.stableOrder(t, user, cfg.Methods[1+i%2])
		w, d := proof(o, o.CreatedAt.Add(tc.paid), i)
		if tc.age > paymentWindow && i != 2 {
			_, err = f.Expire(ctx, 10)
			check(t, err)
			f.stock(t, balance.String(), "0")
		}
		errs := make(chan error, 4)
		for range 4 {
			go func() { errs <- f.observeDeposit(ctx, w, d) }()
		}
		for range 4 {
			check(t, <-errs)
		}
		row := f.readUSDT(t, o.ID)
		var receipts []Payment
		check(t, f.DB.Where("order_id=?", o.ID).Find(&receipts).Error)
		if len(receipts) != 1 {
			t.Fatalf("replayed deposit appeared %d times", len(receipts))
		}
		p := receipts[0]
		if tc.want == "late" {
			if row.CompletedAt != nil || p.ExceptionCode != "late" || p.eligible(row) {
				t.Fatal("late was delivered", row, p)
			}
		} else {
			if row.CompletedAt == nil || (row.Status == "completed") != (tc.want == "completed") || p.Supplied != (tc.want == "supplemented") || p.ExceptionCode != "" || !positive(o.CommissionATG) {
				t.Fatal(tc, row, p)
			}
			balance = balance.Sub(o.Quantity).Sub(o.CommissionATG)
			var count int64
			check(t, f.DB.Model(&Commission{}).Where("order_id=?", o.ID).Count(&count).Error)
			if count != 1 {
				t.Fatal("commission count", count)
			}
		}
		f.stock(t, balance.String(), "0")
	}
}
func TestUSDTUnmatchedOverprecisionAndOutOfStock(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "150")
	cfg := f.enableWallets(t)
	user := f.register(t, "shortage@example.test", "").Customer.ID
	age := f.orderClock(t)
	age(22 * time.Minute)
	o := f.stableOrder(t, user, cfg.Methods[2])
	w, d := proof(o, o.CreatedAt.Add(17*time.Minute), 0)
	_, err := f.Expire(ctx, 10)
	check(t, err)
	age(0)
	other := f.buy(t, user)
	f.stock(t, "150", "100")
	wrong := d
	wrong.Amount = wrong.Amount.Add(amt("0.000000000000000001"))
	for range 2 {
		check(t, f.observeDeposit(ctx, w, wrong))
	}
	var unmatched Payment
	check(t, f.DB.Take(&unmatched, "exception_code='unmatched'").Error)
	if unmatched.OrderID != "" || unmatched.Amount.Cmp(wrong.Amount) != 0 {
		t.Fatal(unmatched)
	}
	if _, err = f.Supplement(ctx, nil, f.op, f.owner, unmatched.ID, "unmatched proof"); !errors.Is(err, ErrUnmatched) {
		t.Fatal("unmatched transfer should be ineligible", err)
	}
	check(t, f.Resolve(ctx, nil, f.op, f.owner, unmatched.ID, "identified offline"))
	_, d = proof(o, d.PaidAt, 1)
	check(t, f.observeDeposit(ctx, w, d))
	row := f.readUSDT(t, o.ID)
	if row.CompletedAt != nil || row.DeliveryError != "stock" || row.ReceiptID == nil {
		t.Fatal(row)
	}
	f.stock(t, "150", "100")
	_, err = f.Close(ctx, nil, f.op, user, other.ID)
	check(t, err)
	paid, err := f.Supplement(ctx, nil, f.op, f.owner, *row.ReceiptID, "verified after restock")
	check(t, err)
	if paid.Order.CompletedAt == nil {
		t.Fatal("manual supplement unavailable")
	}
	_, excess := proof(o, d.PaidAt, 2)
	check(t, f.observeDeposit(ctx, w, excess))
	var count int64
	check(t, f.DB.Model(&Payment{}).Where("exception_code='duplicate' AND order_id=?", o.ID).Count(&count).Error)
	if count != 1 {
		t.Fatal(count)
	}
	f.stock(t, amt("150").Sub(o.Quantity).String(), ledger.Zero().String())
}
