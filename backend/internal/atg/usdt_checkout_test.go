package atg

import (
	"errors"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
)

func TestUSDTTailPrecisionAndRecycling(t *testing.T) {
	// The final digit must be significant. Exhaust one precision at a
	// time, using integer millionths even when users enter fewer places.
	a := allocation{}
	now := time.Now()
	for _, stage := range []struct{ step, count int }{{100, 90}, {10, 900}, {1, 9000}} {
		if got := a.increment(0); got != stage.step {
			t.Fatalf("after %d allocations: %d", len(a), got)
		}
		size := len(a)
		for n := stage.step; n < 10000; n += stage.step {
			if n%(stage.step*10) == 0 {
				continue
			}
			a[n] = tailUse{Tail: n, Held: true, Last: now}
		}
		if len(a)-size != stage.count {
			t.Fatal("lost precision", len(a), size)
		}
		// The last choice in the current tier must win before expansion.
		last := 10000 - stage.step
		a[last] = tailUse{Tail: last, Last: now}
		if a.increment(0) != last {
			t.Fatal("premature expansion", last)
		}
		a[last] = tailUse{Tail: last, Held: true, Last: now}
	}
	if a.increment(0) != 0 {
		t.Fatal("reused a held amount")
	}
	a[100] = tailUse{Tail: 100, Last: now}
	a[900] = tailUse{Tail: 900, Last: now.Add(-time.Hour)}
	if a.increment(0) != 900 {
		t.Fatal("did not prefer oldest free tail")
	}
	if a.increment(900) != 9200 {
		t.Fatal("must not reuse the base itself or add a full cent")
	}
	for base := range 10000 {
		extra := allocation{}.increment(base)
		final := (extra + base) % 10000
		if extra <= 0 || extra >= 10000 || final%100 != 0 || final%1000 == 0 {
			t.Fatal(base, extra, final)
		}
	}
}

func TestUSDTBothInputsKeepMarginalTiers(t *testing.T) {
	f := setup(t)
	m := f.enableWallets(t).Methods[2]
	buyer := f.register(t, "tierbuyer@example.test", "").Customer.ID
	for _, tc := range []struct{ quantity, money, base, due, credit string }{
		{"0.01", "0", "0.0001", "0.0002", "0.02"},
		{"0", "0.01", "0.01", "0.0101", "1.01"},
		{"0", "0.009999", "0.009999", "0.0101", "1.01"},
		{"50000", "0", "460", "460.0001", "50000.0125"},
		{"0", "460", "460", "460.0001", "50000.0125"},
	} {
		p, err := f.Preview(t.Context(), f.op, buyer, QuoteInput{MethodID: m.ID, Currency: "USDT", Amount: amt(tc.money), Quantity: amt(tc.quantity)})
		check(t, err)
		if p.BaseAmount != tc.base || p.Amount.String() != tc.due || p.Quantity.String() != tc.credit ||
			p.Amount.Sub(amt(p.BaseAmount)).String() != p.MatchIncrement || p.PaidATG.Cmp(product(amt("100"), p.Amount)) != 0 {
			t.Fatal(tc, p.Price)
		}
		if tc.quantity != "0" && p.RequestedQuantity != tc.quantity || tc.quantity == "0" && p.RequestedQuantity != "" {
			t.Fatal("wrong input mode", tc)
		}
		if tc.base == "460" && (len(p.Segments) != 3 || p.Segments[2].Rate.String() != "0.8") {
			t.Fatal("wrong marginal price", p.Segments)
		}
	}
	// Previewing never acquires a tail, holds stock, or creates orders.
	var n int64
	check(t, f.DB.Model(&Order{}).Count(&n).Error)
	if n != 0 {
		t.Fatal("quote allocated payment")
	}
}

func TestSinglePayableOrderAcrossMethods(t *testing.T) {
	f := setup(t)
	f.fund(t, "10000")
	cfg := f.enableWallets(t)
	ctx := t.Context()
	buyer := f.register(t, "concurrentbuyer@example.test", "").Customer.ID
	type result struct {
		order Order
		err   error
		token string
	}
	start := make(chan struct{})
	results := make(chan result, len(cfg.Methods))
	for _, m := range cfg.Methods {
		currency := "USDT"
		if m.Provider == Offline {
			currency = "USD"
		}
		q, e := f.Preview(ctx, f.op, buyer, QuoteInput{Quantity: amt("100"), MethodID: m.ID, Currency: currency})
		check(t, e)
		go func() {
			<-start
			o, err := f.Accept(ctx, nil, f.op, buyer, m.ID, q.Token)
			results <- result{o, err, q.Token}
		}()
	}
	close(start)
	var win result
	rejected := 0
	for range cfg.Methods {
		got := <-results
		if errors.Is(got.err, ErrPendingOrder) {
			rejected++
			continue
		}
		check(t, got.err)
		win = got
	}
	if rejected != len(cfg.Methods)-1 || win.order.ID == "" {
		t.Fatal(rejected)
	}
	f.stock(t, "10000", win.order.Quantity.String())
	again, err := f.Accept(ctx, nil, f.op, buyer, win.order.BusinessKey, win.token)
	check(t, err)
	if again.ID != win.order.ID {
		t.Fatal("original command must replay")
	}
	_, err = f.Close(ctx, nil, f.op, buyer, win.order.ID)
	check(t, err)
	f.stock(t, "10000", "0")
	next := f.stableOrder(t, buyer, cfg.Methods[1])
	if next.ID == again.ID {
		t.Fatal("closing should permit a new order")
	}
}

func TestUSDTOneHourFromCreationAndIndependentFaults(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "10000")
	m := f.enableWallets(t).Methods[2]
	buyer := f.register(t, "isolation@example.test", "").Customer.ID
	paid := f.stableOrder(t, buyer, m)
	w, d := proof(paid, paid.CreatedAt, 1)
	check(t, f.observeDeposit(ctx, w, d))
	cancelled := f.stableOrder(t, buyer, m)
	_, err := f.Close(ctx, nil, f.op, buyer, cancelled.ID)
	check(t, err)
	unpaid := f.stableOrder(t, buyer, m)
	if paid.Amount.String() != "1.0001" || cancelled.Amount.String() != "1.0002" || unpaid.Amount.String() != "1.0003" {
		t.Fatal("tail reuse")
	}
	held := func(o Order, at time.Time, want bool) {
		t.Helper()
		a, err := tailUsage(f.DB, m.Provider, m.Address, at)
		check(t, err)
		if a[paymentTail(o.Amount)].Held != want {
			t.Fatal(o.Status, o.Amount, at.Sub(o.CreatedAt), a)
		}
	}
	// The cursor is still behind. Paid orders have complete proofs.
	held(paid, paid.CreatedAt.Add(time.Hour), false)
	held(cancelled, cancelled.CreatedAt.Add(time.Hour), true)
	check(t, f.DB.Exec("UPDATE atg_usdt_wallets SET through_at=? WHERE provider=?", unpaid.CreatedAt.Add(30*time.Minute), m.Provider).Error)
	for _, o := range []Order{paid, cancelled, unpaid} {
		held(o, o.CreatedAt.Add(time.Hour-time.Microsecond), true)
		held(o, o.CreatedAt.Add(time.Hour), false)
	}
	// An unresolved log survives restart past the overlap window. The
	// known amount should not strand other orders at the same address.
	_, candidate := proof(unpaid, unpaid.CreatedAt, 42)
	check(t, f.DB.Exec("INSERT INTO atg_usdt_retries(provider,address,reference,block_number,next_at,protect_from,protect_until,amount) VALUES (?,?,?,1,now(),?,?,?)", m.Provider, m.Address, candidate.Reference, paid.CreatedAt, unpaid.CreatedAt, unpaid.Amount).Error)
	after := unpaid.CreatedAt.Add(48 * time.Hour)
	held(unpaid, after, true)
	held(cancelled, after, false)
	_, err = w.finishRetry(f.DB, candidate.Reference, after, nil)
	check(t, err)
	held(unpaid, after, false)
	event := usdt.Observation{Reference: candidate.Reference, At: unpaid.CreatedAt, Amount: unpaid.Amount}
	check(t, w.observe(f.DB, unpaid.CreatedAt, usdt.Page{Observed: []usdt.Observation{event}, Through: unpaid.CreatedAt.Add(-time.Second)}))
	held(unpaid, after, true)
	if _, err = f.Close(ctx, nil, f.op, buyer, unpaid.ID); !errors.Is(err, ErrConflict) {
		t.Fatal("cancel accepted before finality", err)
	}
	// A successful finalized scan, unlike a rate limit, can rule out a fork.
	check(t, w.observe(f.DB, after, usdt.Page{Through: after, Backoff: true}))
	held(unpaid, after, true)
	check(t, w.observe(f.DB, after, usdt.Page{Through: after}))
	held(unpaid, after, false)
	if f.readUSDT(t, unpaid.ID).ChainSeenAt != nil {
		t.Fatal("orphaned observation")
	}
}

func TestUSDTReusedAmountFollowsBlockTimeAndExceptionResolution(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "10000")
	m := f.enableWallets(t).Methods[1]
	oldBuyer := f.register(t, "priorbuyer@example.test", "").Customer.ID
	nextBuyer := f.register(t, "nextbuyer@example.test", "").Customer.ID
	// Recreate the same signed amount in two disjoint payment windows.
	quote, err := f.Preview(ctx, f.op, nextBuyer, QuoteInput{MethodID: m.ID, Currency: "USDT", Amount: amt("1")})
	check(t, err)
	age := f.orderClock(t)
	age(2 * time.Hour)
	prior := f.stableOrder(t, oldBuyer, m)
	_, err = f.Expire(ctx, 10)
	check(t, err)
	f.stock(t, "10000", "0")
	age(0)
	check(t, f.DB.Exec("UPDATE atg_usdt_wallets SET started_at=?,through_at=? WHERE provider=?", prior.CreatedAt, prior.ReceiptDeadline(), m.Provider).Error)
	next, err := f.Accept(ctx, nil, f.op, nextBuyer, "reuse", quote.Token)
	check(t, err)
	if next.Amount.Cmp(prior.Amount) != 0 {
		t.Fatal("expected exact reuse")
	}
	// The first proof arrives after reuse but belongs to the earlier window.
	w, early := proof(prior, prior.CreatedAt.Add(17*time.Minute), 1)
	check(t, f.observeDeposit(ctx, w, early))
	if f.readUSDT(t, prior.ID).CompletedAt == nil || f.readUSDT(t, next.ID).ReceiptID != nil {
		t.Fatal("wrong buyer on delayed scan")
	}
	_, later := proof(next, next.CreatedAt, 2)
	check(t, f.observeDeposit(ctx, w, later))
	if f.readUSDT(t, next.ID).CompletedAt == nil {
		t.Fatal("new buyer missed settlement")
	}
	_, duplicate := proof(next, next.CreatedAt, 3)
	check(t, f.observeDeposit(ctx, w, duplicate))
	var p Payment
	check(t, f.DB.Take(&p, "reference=?", duplicate.Reference).Error)
	if p.OrderID != next.ID || p.ExceptionCode != "duplicate" {
		t.Fatal("duplicate misassigned")
	}
	after := next.CreatedAt.Add(48 * time.Hour)
	protected := func() bool {
		usage, e := tailUsage(f.DB, m.Provider, m.Address, after)
		check(t, e)
		return usage[paymentTail(next.Amount)].Held
	}
	if !protected() {
		t.Fatal("open exception must extend protection")
	}
	check(t, f.Resolve(ctx, nil, f.op, f.owner, p.ID, "duplicate handled externally"))
	if protected() {
		t.Fatal("resolved exception still blocks this amount")
	}
	f.stock(t, "9799.98", "0")
}
