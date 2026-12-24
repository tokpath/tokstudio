package payments

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
)

const kvRoot = "https://kvoucher.com"
const kvPath = "/api/kv/merchant/v1"

var (
	ErrKVResponse = errors.New("KVoucher request or validation failed")
	ErrKVAccount  = errors.New("KVoucher merchant, API scope or environment mismatch")
	ErrKVPayment  = errors.New("KVoucher payment evidence mismatch")
)

// KVCredentials is stored only inside an operator-bound encrypted envelope.
type KVCredentials struct {
	APIKey     string `json:"api_key"`
	APISecret  string `json:"api_secret"`
	HookSecret string `json:"hook_secret"`
}
type KVoucher struct {
	HTTP    *Transport
	Sandbox bool
}

func kvSign(secret string, msg []byte) string {
	digest := sha256.Sum256([]byte(secret))
	mac := hmac.New(sha256.New, []byte(hex.EncodeToString(digest[:])))
	mac.Write(msg)
	return hex.EncodeToString(mac.Sum(nil))
}

// The path (including query) and the exact bytes sent are part of the signature.
// Do not surface the merchant response, cookies or request body in errors.
func (k *KVoucher) call(ctx context.Context, c KVCredentials, method, path string, payload, out any) error {
	var body []byte
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return ErrKVResponse
		}
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	path = kvPath + path
	h := make(http.Header)
	h.Set("X-API-Key", c.APIKey)
	h.Set("X-Timestamp", ts)
	h.Set("X-Signature", kvSign(c.APISecret, append([]byte(ts+method+path), body...)))
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json")
	h.Set("User-Agent", "TokPath")
	raw, _, err := k.HTTP.do(ctx, method, kvRoot+path, body, h)
	if err != nil {
		return ErrKVResponse
	}
	var response struct {
		OK   bool
		Data json.RawMessage
	}
	if json.Unmarshal(raw, &response) != nil || !response.OK {
		return ErrKVResponse
	}
	if out == nil {
		return nil
	}
	data := response.Data
	if len(data) == 0 || string(data) == "null" {
		data = raw
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) == nil {
		for _, key := range []string{"order", "webhook", "payment"} {
			if object[key] != nil {
				data = object[key]
				break
			}
		}
	}
	if json.Unmarshal(data, out) != nil {
		return ErrKVResponse
	}
	return nil
}

func (k *KVoucher) Account(ctx context.Context, c KVCredentials) (string, error) {
	var account struct {
		ID       json.Number `json:"merchant_id"`
		Scope    string      `json:"api_key_scope"`
		Test     *bool       `json:"is_test_mode"`
		Currency string      `json:"currency"`
	}
	if err := k.call(ctx, c, "GET", "/account", nil, &account); err != nil {
		return "", err
	}
	if !positiveID(account.ID) || account.Test == nil || *account.Test != k.Sandbox || account.Scope != "full" || account.Currency != "MYR" {
		return "", ErrKVAccount
	}
	// The live merchant's payment-methods endpoint lists manual bank
	// transfers even when GKash works. Only gkash-pay on an actual order
	// can confirm checkout. Never create a probe order during setup.
	return account.ID.String(), nil
}

func positiveID(n json.Number) bool {
	v, err := n.Int64()
	return err == nil && v > 0 && strconv.FormatInt(v, 10) == n.String()
}

type kvHook struct {
	ID  json.Number
	URL string
}

func (k *KVoucher) findHook(ctx context.Context, c KVCredentials, target string) (string, error) {
	for page := 1; page <= 10; page++ {
		var data json.RawMessage
		if err := k.call(ctx, c, "GET", "/webhooks?page="+strconv.Itoa(page)+"&per_page=100", nil, &data); err != nil {
			return "", err
		}
		var rows []kvHook
		if json.Unmarshal(data, &rows) != nil {
			var list struct{ Webhooks, Items []kvHook }
			if json.Unmarshal(data, &list) != nil || list.Webhooks == nil && list.Items == nil {
				return "", ErrKVResponse
			}
			rows = append(list.Webhooks, list.Items...)
		}
		for _, row := range rows {
			if row.URL == target {
				if !positiveID(row.ID) {
					return "", ErrKVResponse
				}
				return row.ID.String(), nil
			}
		}
		if len(rows) < 100 {
			return "", nil
		}
	}
	return "", ErrKVResponse
}

// Recover an interrupted registration by its exact HTTPS target. Never adopt
// a callback belonging to another operator, domain or installation.
func (k *KVoucher) EnsureHook(ctx context.Context, c KVCredentials, target string) (string, error) {
	if c.HookSecret == "" || !strings.HasPrefix(target, "https://") {
		return "", ErrKVAccount
	}
	id, err := k.findHook(ctx, c, target)
	if err != nil {
		return "", err
	}
	payload := map[string]any{"url": target, "secret": c.HookSecret, "events": []string{"order.payment_verified", "order.completed", "order.rejected", "order.refunded"}}
	if id != "" {
		payload["is_active"] = true
		return id, k.call(ctx, c, "PUT", "/webhooks/"+id, payload, nil)
	}
	var registered kvHook
	if err = k.call(ctx, c, "POST", "/webhooks", payload, &registered); err != nil {
		return "", err
	}
	if !positiveID(registered.ID) {
		return "", ErrKVResponse
	}
	return registered.ID.String(), nil
}

// Rate is how many MYR buy one USD. The public endpoint quotes the inverse.
func (k *KVoucher) Rate(ctx context.Context, _, _, currency string) (MarketRate, error) {
	if currency != "MYR" {
		return MarketRate{}, ErrQuoteUnavailable
	}
	h := make(http.Header)
	h.Set("Accept", "application/json")
	raw, _, err := k.HTTP.do(ctx, "GET", kvRoot+"/api/exchange-rates?base=MYR", nil, h)
	var r struct {
		Base  string
		Rates struct{ USD json.Number }
	}
	if err != nil || json.Unmarshal(raw, &r) != nil || r.Base != "MYR" {
		return MarketRate{}, ErrQuoteUnavailable
	}
	usd, err := ledger.ParseDecimal(r.Rates.USD.String())
	if err != nil || usd.Sign() <= 0 {
		return MarketRate{}, ErrQuoteUnavailable
	}
	rate, _ := ledger.Quantize(new(big.Rat).Inv(usd.Rat()))
	now := time.Now().UTC()
	return MarketRate{Source: "KVoucher", Currency: currency, Rate: rate, FetchedAt: now, QuotedAt: now}, nil
}

type KVOrder struct {
	ID               json.Number
	OrderNo          string `json:"order_no"`
	Currency, Status string
	Metadata         struct {
		Reference string `json:"order_ref"`
	}
	Subtotal   json.Number
	Fees       json.Number                   `json:"total_fees"`
	Total      json.Number                   `json:"total_amount"`
	PaymentRef string                        `json:"payment_ref"`
	Timeline   []struct{ Status, At string } `json:"status_timeline"`
	Items      []struct {
		Custom       bool
		Qty          int
		Denomination json.Number
	}
}

func (k *KVoucher) Create(ctx context.Context, c KVCredentials, order string, amount ledger.Decimal) (KVOrder, error) {
	var out KVOrder
	if amount.Cmp(ledger.FromInt64(1)) < 0 || !cents(amount) || order == "" {
		return out, ErrKVPayment
	}
	data := map[string]any{
		"custom_items": []map[string]any{{"denomination": json.Number(amount.String()), "quantity": 1, "description": "Order " + order}},
		"currency":     "MYR", "metadata": map[string]string{"order_ref": order}, "idempotency_key": "tokpath:" + order}
	if err := k.call(ctx, c, "POST", "/orders", data, &out); err != nil {
		return KVOrder{}, err
	}
	if !positiveID(out.ID) || strings.TrimSpace(out.OrderNo) == "" || len(out.OrderNo) > 120 || out.Currency != "" && out.Currency != "MYR" ||
		out.Metadata.Reference != "" && out.Metadata.Reference != order || out.Status != "" && out.Status != "pending_payment" {
		return KVOrder{}, ErrKVPayment
	}
	return out, nil
}

func cents(v ledger.Decimal) bool {
	return v.Valid() && new(big.Rat).Mul(v.Rat(), big.NewRat(100, 1)).IsInt()
}

func (k *KVoucher) Order(ctx context.Context, c KVCredentials, id, no, order string, amount ledger.Decimal) (KVOrder, error) {
	var out KVOrder
	if !positiveID(json.Number(id)) || no == "" || order == "" {
		return out, ErrKVPayment
	}
	if err := k.call(ctx, c, "GET", "/orders/"+id, nil, &out); err != nil {
		return KVOrder{}, err
	}
	if out.ID.String() != id || out.OrderNo != no || out.Metadata.Reference != order || out.Currency != "MYR" ||
		len(out.Items) != 1 || !out.Items[0].Custom || out.Items[0].Qty != 1 {
		return KVOrder{}, ErrKVPayment
	}
	value, err := ledger.ParseDecimal(out.Items[0].Denomination.String())
	if err != nil || value.Cmp(amount) != 0 {
		return KVOrder{}, ErrKVPayment
	}
	return out, nil
}

// A verified status alone does not prove that this checkout was paid.
func (o KVOrder) MatchesPayment(face, gross ledger.Decimal, refHash string) bool {
	subtotal, e1 := ledger.ParseDecimal(o.Subtotal.String())
	fees, e2 := ledger.ParseDecimal(o.Fees.String())
	total, e3 := ledger.ParseDecimal(o.Total.String())
	return (o.Status == "payment_verified" || o.Status == "completed") && strings.TrimSpace(o.PaymentRef) != "" &&
		(refHash == "" || refHash == o.ReferenceHash()) && e1 == nil && e2 == nil && e3 == nil && fees.Sign() >= 0 &&
		gross.Sign() > 0 && cents(gross) && subtotal.Cmp(face) == 0 && subtotal.Add(fees).Cmp(total) == 0 && total.Cmp(gross) == 0
}
func kvHash(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}
func (o KVOrder) ReferenceHash() string { return kvHash(o.PaymentRef) }

type GKash struct {
	Action   string            `json:"action"`
	Fields   map[string]string `json:"fields"`
	Gross    ledger.Decimal    `json:"gross"`
	CartHash string            `json:"-"`
}

func (k *KVoucher) SignForm(ctx context.Context, c KVCredentials, id string) (GKash, error) {
	if !positiveID(json.Number(id)) {
		return GKash{}, ErrKVPayment
	}
	var form struct {
		Action, Method string
		Fields         map[string]json.RawMessage
	}
	if err := k.call(ctx, c, "POST", "/orders/"+id+"/gkash-pay", nil, &form); err != nil {
		return GKash{}, err
	}
	u, err := url.Parse(form.Action)
	if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" ||
		!(u.Host == "api.gkash.my" || u.Host == "api.pay.asia" || k.Sandbox && u.Host == "api-staging.pay.asia") ||
		!strings.EqualFold(u.Path, "/api/paymentform.aspx") || form.Method != "POST" || len(form.Fields) > 80 {
		return GKash{}, ErrKVPayment
	}
	out := GKash{Action: form.Action, Fields: map[string]string{}}
	fields := map[string]string{}
	for name, raw := range form.Fields {
		var val string
		if json.Unmarshal(raw, &val) != nil {
			var n json.Number
			if json.Unmarshal(raw, &n) != nil {
				return GKash{}, ErrKVPayment
			}
			val = n.String()
		}
		key := strings.ToLower(name)
		if _, duplicate := fields[key]; duplicate || strings.TrimSpace(name) != name || name == "" || len(name) > 100 || len(val) > 8192 || string(raw) == "null" {
			return GKash{}, ErrKVPayment
		}
		fields[key] = strings.TrimSpace(val)
		out.Fields[name] = val
	}
	cart := strings.ToUpper(fields["v_cartid"])
	out.Gross, err = ledger.ParseDecimal(fields["v_amount"])
	if err != nil || out.Gross.Sign() <= 0 || !cents(out.Gross) || fields["v_currency"] != "MYR" || cart == "" || fields["signature"] == "" {
		return GKash{}, ErrKVPayment
	}
	out.CartHash = kvHash(cart)
	return out, nil
}

type KVEvent struct {
	EventID string `json:"event_id"`
	Event   string
	Data    struct {
		ID         json.Number
		OrderNo    string `json:"order_no"`
		Currency   string
		Amount     json.Number
		PaymentRef string `json:"payment_ref"`
		Metadata   struct {
			Reference string `json:"order_ref"`
		}
	}
	RefHash string         `json:"-"`
	Gross   ledger.Decimal `json:"-"`
}

func ReadKVEvent(secret string, h http.Header, raw []byte) (KVEvent, error) {
	var e KVEvent
	if secret == "" || len(h.Values("X-KVoucher-Signature")) != 1 ||
		!hmac.Equal([]byte("sha256="+kvSign(secret, raw)), []byte(strings.TrimSpace(h.Get("X-KVoucher-Signature")))) {
		return e, ErrKVPayment
	}
	if json.Unmarshal(raw, &e) != nil || e.Event == "" {
		return KVEvent{}, ErrKVPayment
	}
	// An authenticated test ping or unrelated event is never payment evidence.
	switch e.Event {
	case "order.payment_verified", "order.completed", "order.expired", "order.rejected", "order.refunded":
	default:
		return e, nil
	}
	if strings.TrimSpace(e.EventID) == "" || len(e.EventID) > 160 || e.Data.ID != "" && !positiveID(e.Data.ID) ||
		e.Data.OrderNo == "" && (e.Data.ID == "" || e.Data.Metadata.Reference == "") || e.Data.Currency != "" && e.Data.Currency != "MYR" {
		return KVEvent{}, ErrKVPayment
	}
	if e.Event == "order.payment_verified" {
		if e.Data.Amount != "" {
			v, err := ledger.ParseDecimal(e.Data.Amount.String())
			if err != nil || !cents(v) || v.Sign() <= 0 || e.Data.Currency != "MYR" {
				return KVEvent{}, ErrKVPayment
			}
			e.Gross = v
		}
		if e.Data.PaymentRef != "" {
			e.RefHash = kvHash(e.Data.PaymentRef)
		}
	}
	return e, nil
}
