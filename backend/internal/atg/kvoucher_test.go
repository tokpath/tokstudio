package atg

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/payments"
)

type kvMock struct {
	t                                    *testing.T
	mu                                   sync.Mutex
	cart, hook, order, status, ref, fees string
	creates, forms, checks               int
}

func kvTestSignature(key, body string) string {
	sum := sha256.Sum256([]byte(key))
	mac := hmac.New(sha256.New, []byte(hex.EncodeToString(sum[:])))
	mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

func (m *kvMock) RoundTrip(r *http.Request) (*http.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
	}
	path := r.URL.RequestURI()
	out := ""
	if r.URL.Host != "kvoucher.com" {
		m.t.Fatal(r.URL.Host)
	}
	if path == "/api/exchange-rates?base=MYR" {
		if r.Header.Get("X-API-Key") != "" {
			m.t.Fatal("credential sent to FX endpoint")
		}
		out = `{"base":"MYR","rates":{"USD":0.25}}`
	} else {
		if r.Header.Get("X-API-Key") != "merchant-test" || r.Header.Get("X-Signature") != kvTestSignature("merchant-secret", r.Header.Get("X-Timestamp")+r.Method+path+string(body)) {
			m.t.Fatal("merchant authentication")
		}
		switch r.Method + " " + strings.TrimPrefix(path, "/api/kv/merchant/v1") {
		case "GET /account":
			out = `{"merchant_id":35,"api_key_scope":"full","currency":"MYR","is_test_mode":false}`
		case "GET /webhooks?page=1&per_page=100":
			out = `[]`
		case "POST /webhooks":
			var h struct{ URL, Secret string }
			if json.Unmarshal(body, &h) != nil || len(h.Secret) < 32 || !strings.HasPrefix(h.URL, "https://demo.example.test/api/v1/payments/kvoucher/notify/") {
				m.t.Fatal("callback registration")
			}
			m.hook = h.Secret
			out = `{"webhook":{"id":22}}`
		case "POST /orders":
			m.creates++
			var in struct {
				Metadata map[string]string
				Key      string `json:"idempotency_key"`
			}
			if json.Unmarshal(body, &in) != nil || in.Key != "tokpath:"+in.Metadata["order_ref"] || !strings.Contains(string(body), `"denomination":4`) {
				m.t.Fatal("custom order")
			}
			m.order = in.Metadata["order_ref"]
			out = `{"order":{"id":191,"order_no":"KV-191","status":"pending_payment","currency":"MYR"}}`
		case "POST /orders/191/gkash-pay":
			m.forms++
			out = fmt.Sprintf(`{"payment":{"action":"https://api.gkash.my/api/paymentform.aspx","method":"POST","fields":{"v_cartid":%q,"v_currency":"MYR","v_amount":"4.25","signature":"testing"}}}`, m.cart)
		case "GET /orders/191":
			m.checks++
			out = fmt.Sprintf(`{"order":{"id":191,"order_no":"KV-191","status":%q,"currency":"MYR","metadata":{"order_ref":%q},"items":[{"custom":true,"qty":1,"denomination":4.00}],"payment_ref":%q,"subtotal":4.00,"total_fees":%s,"total_amount":"4.25"}}`, m.status, m.order, m.ref, m.fees)
		default:
			m.t.Fatalf("unexpected merchant call %s", path)
		}
		out = `{"ok":true,"data":` + out + `}`
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(out)), Header: http.Header{}}, nil
}

type kvTestSale struct {
	fixture
	*kvMock
	buyer   string
	orderID string
}

func newKVSale(t *testing.T) kvTestSale {
	t.Helper()
	f := setup(t)
	ctx := t.Context()
	f.Secret = strings.Repeat("m", 32)
	m := &kvMock{t: t, status: "pending_payment", fees: "0.25", cart: "cart-1"}
	f.InstallKVoucher(&payments.KVoucher{HTTP: &payments.Transport{Client: &http.Client{Transport: m}}})
	f.fund(t, "1000")
	buyer := f.register(t, "payer@example.test", "").Customer.ID
	in := KVSetup{APIKey: "merchant-test", APISecret: "merchant-secret", Version: 1}
	if _, err := f.ConnectKVoucher(ctx, f.op, buyer, "https://demo.example.test", in); err == nil {
		t.Fatal("customer configured merchant")
	}
	if _, err := f.ConnectKVoucher(ctx, f.op, f.owner, "https://demo.example.test", in); err != nil {
		t.Fatal(err)
	}
	cfg, err := f.Settings(ctx, nil, f.op)
	check(t, err)
	if len(cfg.Methods) != 2 || cfg.Methods[0].Provider != Offline || cfg.Methods[1].Provider != KVoucher {
		t.Fatal("method list changed")
	}
	var stored string
	check(t, f.DB.Raw("SELECT credentials FROM atg_kvoucher_merchants WHERE operator_id=?", f.op).Row().Scan(&stored))
	if strings.Contains(stored, "merchant") || strings.Contains(stored, m.hook) {
		t.Fatal("credential was not sealed")
	}
	p := QuoteInput{Currency: "MYR", Amount: amt("0.99")}
	if _, err = f.Preview(ctx, f.op, buyer, p); err != ErrKVMinimum {
		t.Fatal("minimum", err)
	}
	p.Quantity = amt("100")
	p.Amount = amt("0")
	q, err := f.Preview(ctx, f.op, buyer, p)
	check(t, err)
	if q.Amount.String() != "4" || q.RateSource != "KVoucher" {
		t.Fatal(q.Amount, q.RateSource)
	}
	o, err := f.Accept(ctx, nil, f.op, buyer, "buy", q.Token)
	check(t, err)
	if o.NextCheckAt != nil || o.ExpiresAt.Sub(o.CreatedAt) != 15*time.Minute {
		t.Fatal("unexpected schedule")
	}
	return kvTestSale{f, m, buyer, o.ID}
}
func (f kvTestSale) open(gen int) (KVForm, error) {
	return f.OpenKVoucher(f.t.Context(), f.op, f.buyer, f.orderID, uuid.NewString(), gen)
}
func (f kvTestSale) notify(event, amount string) error {
	body := fmt.Sprintf(`{"event_id":"evt-%s","event":"order.%s","data":{"order_no":"KV-191","amount":%s,"payment_ref":"bank-7","currency":"MYR"}}`, event, event, amount)
	h := make(http.Header)
	h.Set("X-KVoucher-Signature", "sha256="+kvTestSignature(f.hook, body))
	return f.NotifyKVoucher(f.t.Context(), f.op, h, []byte(body))
}
func (f kvTestSale) assertStock(balance, held, available string) {
	t := f.t
	t.Helper()
	st, e := f.Stock(t.Context(), nil, f.op)
	check(t, e)
	user, e := f.Ledger.CustomerAssetSummary(t.Context(), nil, f.op, f.buyer, time.Time{})
	check(t, e)
	if st.Held.String() != held || st.Available.String() != available || user.AvailableATG.String() != balance {
		t.Fatal(user.AvailableATG, st.Held, st.Available)
	}
}

func TestKVoucherPayment(t *testing.T) {
	f := newKVSale(t)
	ctx := t.Context()
	if _, e := f.OpenKVoucher(ctx, f.op, uuid.NewString(), f.orderID, uuid.NewString(), 0); e == nil {
		t.Fatal("wrong customer")
	}
	out, e := f.open(0)
	check(t, e)
	if out.Generation != 1 || out.Gross.String() != "4.25" {
		t.Fatal("gross amount")
	}
	f.ref = "checkout-before-payment"
	f.cart = " CART-1 "
	if _, e = f.open(1); e != ErrKVOpen {
		t.Fatal("cart id reuse", e)
	}
	f.cart = "cart-2"
	if _, e = f.open(0); e != ErrKVOpen {
		t.Fatal("stale tab", e)
	}
	if _, e = f.open(1); e != nil {
		t.Fatal(e)
	}
	if f.creates != 1 || f.forms != 3 || f.checks != 2 {
		t.Fatal("re-opened without lookup", f.creates, f.forms, f.checks)
	}
	f.status, f.ref = "completed", "bank-7"
	if _, e = f.open(2); e != ErrKVOpen || f.forms != 3 {
		t.Fatal("opened paid order", e)
	}
	check(t, f.notify("completed", "4.25"))
	check(t, f.ConfirmDue(ctx))
	f.assertStock("0", "100", "900")
	if e = f.notify("payment_verified", "4.00"); e == nil {
		t.Fatal("accepted face value in place of gross")
	}
	check(t, f.notify("payment_verified", "4.25"))
	f.assertStock("0", "100", "900")
	errors := make(chan error, 4)
	for i := 0; i < 2; i++ {
		go func() { errors <- f.notify("payment_verified", "4.25") }()
		go func() { errors <- f.ConfirmDue(ctx) }()
	}
	for i := 0; i < 4; i++ {
		check(t, <-errors)
	}
	f.assertStock("100", "0", "900")
	var receipts []Payment
	check(t, f.DB.Find(&receipts, "order_id=?", f.orderID).Error)
	if len(receipts) != 1 || receipts[0].NotifiedAt == nil || receipts[0].Amount.String() != "4" || receipts[0].Reference != "kvoucher:KV-191" {
		t.Fatal("receipt mismatch")
	}
	check(t, f.notify("refunded", "4.25"))
	check(t, f.notify("refunded", "4.25"))
	f.assertStock("100", "0", "900")
	var p Payment
	check(t, f.DB.Take(&p, "order_id=?", f.orderID).Error)
	if p.ExceptionCode != "channel_refunded" {
		t.Fatal("reversal not flagged")
	}
}
func TestKVoucherExpiredAndLate(t *testing.T) {
	f := newKVSale(t)
	_, err := f.open(0)
	check(t, err)
	check(t, f.DB.Exec("UPDATE atg_orders SET expires_at=clock_timestamp() WHERE id=?", f.orderID).Error)
	_, err = f.Expire(t.Context(), 10)
	check(t, err)
	f.assertStock("0", "0", "1000")
	if _, err = f.open(1); err != ErrKVOpen {
		t.Fatal("payment initiated outside deadline")
	}
	f.status, f.ref = "payment_verified", "bank-7"
	check(t, f.notify("payment_verified", "4.25"))
	check(t, f.ConfirmDue(t.Context()))
	f.assertStock("0", "0", "1000")
	var p Payment
	check(t, f.DB.Take(&p, "order_id=?", f.orderID).Error)
	if p.ExceptionCode != "late" {
		t.Fatal("late payment lost", p.ExceptionCode)
	}
}
func TestKVoucherConcurrentOpenAndMismatch(t *testing.T) {
	f := newKVSale(t)
	results := make(chan error, 4)
	for i := 0; i < 4; i++ {
		go func() { _, err := f.open(0); results <- err }()
	}
	successes := 0
	for i := 0; i < 4; i++ {
		if e := <-results; e == nil {
			successes++
		} else if e != ErrKVOpen {
			t.Fatal(e)
		}
	}
	if successes != 1 || f.creates != 1 || f.forms != 1 {
		t.Fatal("multiple forms issued")
	}
	f.status, f.ref, f.fees = "payment_verified", "bank-7", "0.26"
	check(t, f.notify("payment_verified", "4.25"))
	check(t, f.ConfirmDue(t.Context()))
	f.assertStock("0", "100", "900")
	var v KVSummary
	check(t, f.DB.Take(&v, "order_id=?", f.orderID).Error)
	if v.State != "review" {
		t.Fatal("gross mismatch missing")
	}
}

func TestKVoucherMissingCallbackDoesNotPollAfterGrace(t *testing.T) {
	f := newKVSale(t)
	ctx := t.Context()
	_, err := f.open(0)
	check(t, err)
	f.status, f.ref = "completed", "bank-7"
	check(t, f.notify("completed", "4.25"))
	check(t, f.ConfirmDue(ctx))
	f.assertStock("0", "100", "900")
	// A terminal lookup without authenticated payment evidence isn't enough.
	// The final lookup should never be scheduled beyond the one-minute grace.
	check(t, f.DB.Exec("UPDATE atg_orders SET expires_at=clock_timestamp(),next_check_at=clock_timestamp() WHERE id=?", f.orderID).Error)
	_, err = f.Expire(ctx, 10)
	check(t, err)
	f.assertStock("0", "0", "1000")
	check(t, f.ConfirmDue(ctx))
	checks := f.checks
	var waiting bool
	check(t, f.DB.Raw("SELECT coalesce(next_check_at>expires_at+interval '1 minute',false) FROM atg_orders WHERE id=?", f.orderID).Row().Scan(&waiting))
	if waiting {
		t.Fatal("unsigned payment left polling indefinitely")
	}
	check(t, f.ConfirmDue(ctx))
	if f.checks != checks {
		t.Fatal("unexpected extra lookup")
	}
	check(t, f.notify("payment_verified", "4.25"))
	check(t, f.ConfirmDue(ctx))
	if f.checks != checks+1 {
		t.Fatal("late payment was not checked")
	}
	f.assertStock("0", "0", "1000")
}

func TestKVoucherRejectedReopenAndOfflineAttribution(t *testing.T) {
	f := newKVSale(t)
	ctx := t.Context()
	_, err := f.open(0)
	check(t, err)
	if _, err = f.Receive(ctx, nil, f.op, f.owner, Receipt{OrderID: f.orderID, Reference: "KVoucher:KV-191", Currency: "MYR", Amount: amt("4"), PaidAt: time.Now()}); err != ErrInvalid {
		t.Fatal("reserved receipt prefix accepted", err)
	}
	f.status, f.ref = "rejected", "checkout-before-payment"
	if _, err = f.open(1); err != ErrKVOpen {
		t.Fatal("rejected order reopened", err)
	}
	if f.forms != 1 || f.creates != 1 {
		t.Fatal("reissued checkout after rejection")
	}
	var v KVSummary
	check(t, f.DB.Take(&v, "order_id=?", f.orderID).Error)
	if v.State != "rejected" {
		t.Fatal("an unpaid checkout reference was mistaken for payment evidence", v.State)
	}
	f.assertStock("0", "0", "1000")
}
