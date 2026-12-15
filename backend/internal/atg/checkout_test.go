package atg

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
)

func TestCheckoutPrefersItsChannelAndLocksTheChosenRate(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "2000")
	user := f.register(t, "fx@example.test", "").Customer.ID
	cfg, err := f.Settings(ctx, nil, f.op)
	check(t, err)
	var id string
	var count int
	f.Gateways = map[string]Gateway{"test": {
		Verify: func(context.Context, http.Header, []byte) (Confirmation, error) { return Confirmation{}, ErrInvalid },
		ExchangeRate: func(_ context.Context, op, method, currency string) (payments.MarketRate, error) {
			if op != f.op || method != id || currency != "CNY" {
				t.Fatal("quote fetched for a different merchant or currency")
			}
			count++
			now := time.Now().UTC()
			r := payments.MarketRate{Source: "test channel", Currency: currency, Rate: amt("7.01"), QuotedAt: now, FetchedAt: now}
			switch count {
			case 1:
				return r, nil
			case 2:
				r.Currency = "JPY"
				return r, nil
			default:
				return payments.MarketRate{}, payments.ErrQuoteUnavailable
			}
		},
	}}
	cfg.Methods = append(cfg.Methods, PaymentMethod{Enabled: true, Name: "Online", Provider: "test", Currencies: []string{"USD", "CNY"}})
	cfg, err = f.SaveSettings(ctx, nil, f.op, f.owner, cfg)
	check(t, err)
	id = cfg.Methods[1].ID
	f.rates.value = ""
	in := QuoteInput{Quantity: amt("1000"), Currency: "CNY", MethodID: id}
	first, err := f.Preview(ctx, f.op, user, in)
	check(t, err)
	if first.Amount.String() != "70.1" || first.RateSource != "test channel" {
		t.Fatal("channel rate lost", first.Price)
	}
	f.rates.value = "7.2"
	for range 2 {
		quote, err := f.Preview(ctx, f.op, user, in)
		check(t, err)
		if quote.Amount.String() != "72" || quote.RateSource != "test" {
			t.Fatal("wrong currency or unavailable channel should use the reference", quote.Price)
		}
	}
	f.rates.value = ""
	in.Currency = "USD"
	q, err := f.Preview(ctx, f.op, user, in)
	check(t, err)
	if q.Amount.String() != "10" {
		t.Fatal("USD did not retain fixed conversion")
	}
	for range 2 {
		o, err := f.Accept(ctx, nil, f.op, user, "fx-locked", first.Token)
		check(t, err)
		if o.Amount.String() != "70.1" || o.Snapshot.Quote.RateSource != "test channel" || count != 3 {
			t.Fatal("accepted order was requoted")
		}
	}
	f.stock(t, "2000", "1000")
}

func TestPaymentMethodsLockQuoteAndTerms(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "200")
	user := f.register(t, "terms@example.test", "").Customer.ID
	cfg, err := f.Settings(ctx, nil, f.op)
	check(t, err)
	second := PaymentMethod{Enabled: true, Name: "Counter", Instructions: "Counter 2", Currencies: []string{"USD"}}
	cfg.Methods = []PaymentMethod{second, cfg.Methods[0]}
	cfg, err = f.SaveSettings(ctx, nil, f.op, f.owner, cfg)
	check(t, err)
	id := cfg.Methods[0].ID
	if id == "" || cfg.Methods[0].Name != "Counter" || cfg.Methods[1].Name != "Bank" {
		t.Fatal(cfg.Methods)
	}
	for _, v := range []QuoteInput{
		{Quantity: amt("1"), Currency: "USD"}, {Quantity: amt("1"), Currency: "JPY", MethodID: id},
		{Quantity: amt("1"), Currency: "USDT", MethodID: id}, {Quantity: amt("1"), Currency: "USD", MethodID: uuid.NewString()},
	} {
		if _, err = f.Preview(ctx, f.op, user, v); !errors.Is(err, ErrInvalid) {
			t.Fatal("accepted ambiguous, incompatible or missing method", v, err)
		}
	}
	if _, err = f.SaveSettings(ctx, nil, f.platform, f.owner, cfg); err == nil {
		t.Fatal("platform allowed to sell")
	}
	if _, err = f.SaveSettings(ctx, nil, f.op, f.owner, Settings{Version: cfg.Version, Currencies: []string{"USDC"}}); err == nil {
		t.Fatal("stablecoin offered")
	}
	f.rates.value = "150"
	yen := QuoteInput{Quantity: amt("101"), Currency: "JPY", MethodID: cfg.Methods[1].ID}
	jpy, err := f.Preview(ctx, f.op, user, yen)
	check(t, err)
	if jpy.Amount.String() != "152" || jpy.RateSource != "test" || jpy.RateDate.IsZero() || jpy.FetchedAt.IsZero() {
		t.Fatal("JPY amount or time", jpy.Amount, jpy.RateDate)
	}
	f.rates.value = ""
	if _, err = f.Preview(ctx, f.op, user, yen); !errors.Is(err, ErrRate) {
		t.Fatal("cached outdated JPY", err)
	}
	q, err := f.Preview(ctx, f.op, user, QuoteInput{Quantity: amt("100"), Currency: "USD", MethodID: id})
	check(t, err)
	var count int64
	check(t, f.DB.Model(&Order{}).Count(&count).Error)
	if count != 0 || time.Until(q.ValidUntil) > 2*time.Minute {
		t.Fatal("preview persisted", count)
	}
	f.stock(t, "200", "0")
	expired := q.Quote
	expired.ValidUntil = time.Now().Add(-time.Second)
	token, err := f.sign(expired)
	check(t, err)
	if _, err = f.Accept(ctx, nil, f.op, user, "expired", token); !errors.Is(err, ErrQuote) {
		t.Fatal(err)
	}
	o, err := f.Accept(ctx, nil, f.op, user, "trade", q.Token)
	check(t, err)
	cfg.Methods[0].Name = "New"
	cfg.Methods[0].Instructions = "New instructions"
	cfg.Methods[0].Enabled = false
	cfg, err = f.SaveSettings(ctx, nil, f.op, f.owner, cfg)
	check(t, err)
	if len(f.EnabledMethods(cfg)) != 1 {
		t.Fatal("disabled method visible")
	}
	if _, err = f.Accept(ctx, nil, f.op, user, "again", q.Token); !errors.Is(err, ErrQuote) {
		t.Fatal("disabled method accepted", err)
	}
	again, err := f.Accept(ctx, nil, f.op, user, "trade", q.Token)
	check(t, err)
	if again.ID != o.ID || again.Snapshot.Quote.MethodID != id || again.Snapshot.Instructions != "Counter 2" || again.Snapshot.Quote.MethodName != "Counter" {
		t.Fatal("locked terms changed")
	}
	r, err := f.Receive(ctx, nil, f.op, f.owner, bankProof(o))
	check(t, err)
	if r.Order.CompletedAt == nil || r.Payment.PaidAt == nil || r.Payment.StaffID == nil || r.Payment.NotifiedAt != nil {
		t.Fatal("offline receipt not traceable")
	}
	f.stock(t, "100", "0")
}

func bankProof(order Order) Receipt {
	return Receipt{OrderID: order.ID, Reference: "r-" + order.ID, Amount: order.Amount, Currency: order.Currency, PaidAt: order.CreatedAt}
}

func (f fixture) buy(t *testing.T, user string) Order {
	t.Helper()
	ctx := t.Context()
	preview, err := f.Preview(ctx, f.op, user, QuoteInput{Quantity: amt("100"), Currency: "USD"})
	check(t, err)
	o, err := f.Accept(ctx, nil, f.op, user, uuid.NewString(), preview.Token)
	check(t, err)
	return o
}

func (f fixture) orderClock(t *testing.T) func(time.Duration) {
	t.Helper()
	// Backdate the fixture at insert time, before the immutable order index is
	// written. This lets the actual payment and expiration workers see day-zero
	// orders of different ages without mocking their clocks.
	var age time.Duration
	check(t, f.DB.Callback().Create().Before("gorm:create").Register("test:order_age", func(tx *gorm.DB) {
		if o, ok := tx.Statement.Dest.(*Order); ok {
			o.CreatedAt = o.CreatedAt.Add(-age)
			o.ExpiresAt = o.ExpiresAt.Add(-age)
		}
	}))
	return func(d time.Duration) { age = d }
}

func TestVerifiedCheckoutRecoveryAndRaces(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "1000")
	user := f.register(t, "checkout@example.test", "").Customer.ID
	var incoming Confirmation
	f.Gateways = map[string]Gateway{"test": {Verify: func(_ context.Context, h http.Header, b []byte) (Confirmation, error) {
		if h.Get("Signature") != "verified" || string(b) != "test" {
			return Confirmation{}, ErrInvalid
		}
		return incoming, nil
	}, Lookup: func(_ context.Context, op, id string) (Confirmation, error) {
		if op != f.op || incoming.OrderID != id {
			return Confirmation{}, ErrInvalid
		}
		return incoming, nil
	}}}
	cfg, err := f.Settings(ctx, nil, f.op)
	check(t, err)
	cfg.Methods = []PaymentMethod{{Enabled: true, Name: "Online", Provider: "test", Currencies: []string{"USD"}}}
	_, err = f.SaveSettings(ctx, nil, f.op, f.owner, cfg)
	check(t, err)
	post := func() error {
		return f.Notify(ctx, "test", http.Header{"Signature": []string{"verified"}}, []byte("test"))
	}
	setAge := f.orderClock(t)
	buy := func(minutes int) Order {
		age := time.Duration(minutes) * time.Minute
		setAge(age)
		o := f.buy(t, user)
		if o.ExpiresAt.Sub(o.CreatedAt) != 15*time.Minute {
			t.Fatal("incorrect payment window")
		}
		incoming = Confirmation{Receipt: bankProof(o), OperatorID: f.op, Paid: true}
		incoming.PaidAt = o.CreatedAt.Add(min(age, 10*time.Minute))
		return o
	}
	due := func(o Order) { check(t, f.DB.Exec("UPDATE atg_orders SET next_check_at=now() WHERE id=?", o.ID).Error) }
	delivered := func(o Order) {
		t.Helper()
		var rows []Payment
		check(t, f.DB.Find(&rows, "order_id=?", o.ID).Error)
		var got Order
		check(t, f.DB.Take(&got, "id=?", o.ID).Error)
		if len(rows) != 1 || got.ReceiptID == nil || *got.ReceiptID != rows[0].ID || got.CompletedAt == nil || got.RetryAt != nil || got.NextCheckAt != nil || got.CreditJournalID == nil || rows[0].PaidAt == nil || rows[0].CreatedAt.Before(*rows[0].PaidAt) {
			t.Fatal("missing or duplicated confirmation", len(rows), got.Status, got.DeliveryError)
		}
	}
	o := buy(10)
	if f.Notify(ctx, "test", nil, []byte("test")) == nil {
		t.Fatal("unverified payment")
	}
	if _, err = f.Receive(ctx, nil, f.op, f.owner, incoming.Receipt); !errors.Is(err, ErrReceipt) {
		t.Fatal("manual substitution", err)
	}
	f.stock(t, "1000", "100")
	due(o)
	errorsCh := make(chan error, 4)
	for _, work := range []func() error{post, post, post, func() error { return f.ConfirmDue(ctx) }} {
		go func() { errorsCh <- work() }()
	}
	for range 4 {
		check(t, <-errorsCh)
	}
	delivered(o)
	var payment Payment
	check(t, f.DB.Take(&payment, "order_id=?", o.ID).Error)
	if payment.NotifiedAt == nil || payment.StaffID != nil {
		t.Fatal("missing notification time")
	}
	f.stock(t, "900", "0")
	o = buy(12)
	due(o)
	restarted := *f.Service
	check(t, restarted.ConfirmDue(ctx))
	delivered(o)
	f.stock(t, "800", "0")
	o = buy(5)
	// Fail only the final update. All balance changes must roll back together
	// while preserving the authenticated bank receipt for recovery.
	check(t, f.DB.Exec(`CREATE FUNCTION break_delivery() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'simulated rollback'; END $$;
 CREATE TRIGGER interrupt_posting BEFORE UPDATE OF completed_at ON atg_orders FOR EACH ROW WHEN(NEW.completed_at IS NOT NULL) EXECUTE FUNCTION break_delivery()`).Error)
	check(t, post())
	f.stock(t, "800", "100")
	var waiting Order
	check(t, f.DB.Take(&waiting, "id=?", o.ID).Error)
	if waiting.ReceiptID == nil || waiting.RetryAt == nil || waiting.RetryCount != 1 || waiting.CompletedAt != nil {
		t.Fatal("confirmed money lost or credited despite interruption")
	}
	if _, err = f.Close(ctx, nil, f.op, user, o.ID); !errors.Is(err, ErrConflict) {
		t.Fatal("customer closed paid order")
	}
	check(t, f.DB.Exec("DROP TRIGGER interrupt_posting ON atg_orders").Error)
	check(t, f.DB.Exec("UPDATE atg_orders SET retry_at=now() WHERE id=?", o.ID).Error)
	check(t, restarted.ConfirmDue(ctx))
	delivered(o)
	f.stock(t, "700", "0")
	o = buy(20)
	due(o)
	for _, work := range []func() error{post, func() error { return f.ConfirmDue(ctx) }, func() error { _, e := f.Expire(ctx, 10); return e }} {
		go func() { errorsCh <- work() }()
	}
	for range 3 {
		check(t, <-errorsCh)
	}
	f.stock(t, "700", "0")
	var exception Payment
	check(t, f.DB.Take(&exception, "order_id=?", o.ID).Error)
	if exception.ExceptionCode != "closed" {
		t.Fatal(exception.ExceptionCode)
	}
	for range 3 {
		go func() {
			_, e := f.Supplement(ctx, nil, f.op, f.owner, exception.ID, "bank confirmation")
			errorsCh <- e
		}()
	}
	go func() { errorsCh <- post() }()
	for range 4 {
		check(t, <-errorsCh)
	}
	delivered(o)
	f.stock(t, "600", "0")
	var final Order
	check(t, f.DB.Take(&final, "id=?", o.ID).Error)
	if final.Status != "expired" || final.ClosedAt == nil {
		t.Fatal("lost original closure")
	}
	wallet, err := f.Ledger.FindAccount(ctx, nil, f.op, user, ledger.OrdinaryATGAccountPurpose)
	check(t, err)
	if wallet.Balance.String() != "400" {
		t.Fatal(wallet.Balance)
	}
	next, err := f.ConfirmationDelay(ctx)
	check(t, err)
	if next != deadlineFallback {
		t.Fatal("recovery still polling", next)
	}
	// An in-flight bank lookup must not own a lock or postpone expiry.
	stalled := buy(20)
	due(stalled)
	blocked := make(chan struct{})
	f.Gateways["test"] = Gateway{Lookup: func(ctx context.Context, _, _ string) (Confirmation, error) {
		close(blocked)
		<-ctx.Done()
		return Confirmation{}, ctx.Err()
	}}
	lookupCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { errorsCh <- restarted.ConfirmDue(lookupCtx) }()
	select {
	case <-blocked:
	case err := <-errorsCh:
		t.Fatal("lookup stopped before reaching provider", err)
	case <-time.After(5 * time.Second):
		t.Fatal("lookup did not start")
	}
	n, err := f.Expire(ctx, 1)
	check(t, err)
	cancel()
	if n != 1 || <-errorsCh == nil {
		t.Fatal("stalled lookup affected expiration", n)
	}
	f.stock(t, "600", "0")
	next, err = f.ConfirmationDelay(ctx)
	check(t, err)
	if next != deadlineFallback {
		t.Fatal("past final attempt still polling", next)
	}
	t.Log("10m callback, 12m server lookup, posting rollback/restart and 10m paid / 20m confirmed: 4 deliveries, 400 credited, 0 held. A stalled final lookup did not prevent expiry.")
}

func TestCheckoutMismatchedAndLateNeverDeliver(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "100")
	user := f.register(t, "exception@example.test", "").Customer.ID
	f.orderClock(t)(20 * time.Minute)
	o := f.buy(t, user)
	_, err := f.Expire(ctx, 1)
	check(t, err)
	for i, kind := range []string{"late", "mismatch", "mismatch"} {
		p := bankProof(o)
		p.Reference = uuid.NewString()
		switch i {
		case 0:
			p.PaidAt = o.CreatedAt.Add(20 * time.Minute)
		case 1:
			p.Amount = amt("2")
		case 2:
			p.Currency = "JPY"
		}
		r, err := f.Receive(ctx, nil, f.op, f.owner, p)
		check(t, err)
		if r.Exception == nil || r.Exception.ExceptionCode != kind {
			t.Fatal(r.Exception)
		}
		if _, err = f.Supplement(ctx, nil, f.op, f.owner, r.Payment.ID, "request"); !errors.Is(err, ErrReceipt) {
			t.Fatal(err)
		}
		check(t, f.Resolve(ctx, nil, f.op, f.owner, r.Payment.ID, "returned off-site"))
	}
	f.stock(t, "100", "0")

	// This payment really cleared at minute 10. At minute 20 the released
	// stock could already be spent. Never complete it partially or on credit.
	p := bankProof(o)
	p.PaidAt = o.CreatedAt.Add(10 * time.Minute)
	exception, err := f.Receive(ctx, nil, f.op, f.owner, p)
	check(t, err)
	if exception.Exception == nil || exception.Exception.ExceptionCode != "closed" {
		t.Fatal("missing on-time evidence")
	}
	_, err = f.Gift(ctx, nil, f.op, f.owner, uuid.NewString(), user, "gift", "other commitment", amt("1"))
	check(t, err)
	if _, err = f.Supplement(ctx, nil, f.op, f.owner, exception.Payment.ID, "bank record confirmed"); !errors.Is(err, ErrStock) {
		t.Fatal("fulfilled without enough stock", err)
	}
	f.stock(t, "99", "0")
	var retained Payment
	check(t, f.DB.Take(&retained, "id=?", exception.Payment.ID).Error)
	if retained.Supplied || retained.ResolvedAt != nil {
		t.Fatal("exception removed before delivery")
	}
	t.Log("20m payment, wrong amount and wrong currency denied. 10m paid / 20m confirmed needs 100 with 99 left, no partial posting")
}
