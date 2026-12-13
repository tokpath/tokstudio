package payments

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
)

func TestKVoucherCheckoutMismatchKeepsOriginalOrderAndLogsOnlyMoney(t *testing.T) {
	for _, tc := range []struct {
		name, amount, currency, loggedAmount, loggedCurrency string
	}{
		{"different currency", "8.33", "USD", "8.33", "USD"},
		{"missing money", "", "", "missing", "missing"},
		{"untrusted currency", "8.33", "private-provider-value", "8.33", "unsupported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/kv/merchant/v1/orders":
					_, _ = w.Write([]byte(`{"ok":true,"data":{"order":{"id":51,"status":"pending_payment"}}}`))
				case "/api/kv/merchant/v1/orders/51/gkash-pay":
					fields := map[string]string{"CID": "private-merchant", "Signature": "private-signature", "email": "private-customer@example.test"}
					if tc.amount != "" {
						fields["v_amount"], fields["v_currency"] = tc.amount, tc.currency
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]any{"payment": map[string]any{"action": "https://pay.example.test/private-url", "method": "POST", "fields": fields}}})
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			m := Merchant{ID: "merchant", OperatorID: "operator", Driver: "kvoucher", Enabled: true, APIBaseURL: server.URL + "/api/kv/merchant/v1", Credentials: map[string]string{"kvoucher_api_key": "private-key", "kvoucher_api_secret": "private-secret"}}
			o := paymentTestOrder(m, "MYR")
			o.Money.Amount = ledger.MustDecimal("8.33")
			checkout, err := (KVoucher{HTTP: &Transport{Client: server.Client(), AllowTestLoopback: true}}).Create(t.Context(), m, o)
			if !errors.Is(err, ErrCheckoutMismatch) || errors.Is(err, ErrConflict) || checkout.ProviderID != "51" || checkout.Problem != CheckoutAmountMismatch || checkout.URL != "" || len(checkout.FormFields) != 0 {
				t.Fatal(checkout, err)
			}
			var diagnostic map[string]any
			if err = json.Unmarshal(logs.Bytes(), &diagnostic); err != nil || diagnostic["msg"] != "payment_checkout_mismatch" || diagnostic["order_id"] != o.ID || diagnostic["expected_currency"] != "MYR" || diagnostic["expected_amount"] != "8.33" || diagnostic["reported_amount"] != tc.loggedAmount || diagnostic["reported_currency"] != tc.loggedCurrency {
				t.Fatal(logs.String(), err)
			}
			if strings.Contains(logs.String(), "private-") || strings.Contains(logs.String(), "Signature") {
				t.Fatal("provider details leaked into diagnostics")
			}
		})
	}
}

func TestPaymentQuoteRoundsActualPaymentWithoutAnImplicitFee(t *testing.T) {
	now := time.Now().UTC()
	o := Order{Money: Money{Currency: "MYR"}, SettlementMoney: Money{Currency: "USD", Amount: ledger.FromInt64(10)}, ExpiresAt: now.Add(time.Hour)}
	q, err := quoteMoneyRat(o, new(big.Rat).Inv(ledger.MustDecimal("0.245").Rat()), "KVoucher", "https://kvoucher.com", now)
	if err != nil || q.PayMoney.Amount.String() != "40.82" {
		t.Fatal(q.PayMoney, err)
	}
}

func TestKVoucherRejectsUnquotedForeignMoney(t *testing.T) {
	m := Merchant{ID: "m", OperatorID: "op", Driver: "kvoucher", Enabled: true, Credentials: map[string]string{"kvoucher_api_key": "key", "kvoucher_api_secret": "secret"}}
	o := paymentTestOrder(m, "EUR")
	if _, e := (KVoucher{}).Create(context.Background(), m, o); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
}

func TestKVoucherConvertsUSDDueIntoMYRAndBooksTheUSDObligation(t *testing.T) {
	var face string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/exchange-rates":
			_, _ = w.Write([]byte(`{"base":"MYR","rates":{"USD":0.245}}`))
		case "/api/kv/merchant/v1/orders":
			var body struct {
				Items []struct {
					Denomination json.Number `json:"denomination"`
				} `json:"custom_items"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if len(body.Items) == 1 {
				face = body.Items[0].Denomination.String()
			}
			_, _ = w.Write([]byte(`{"ok":true,"data":{"order":{"id":30,"status":"pending_payment"}}}`))
		case "/api/kv/merchant/v1/orders/30/gkash-pay":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"payment":{"action":"https://pay.example.test/form","method":"POST","fields":{"v_amount":"40.82","v_currency":"MYR","CID":"M"}}}}`))
		case "/api/kv/merchant/v1/orders/30":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"order":{"id":30,"order_no":"B2B-1","status":"pins_loaded","items":[{"denomination":40.82,"qty":1}]}}}`))
		case "/api/kv/merchant/v1/stock/redeemed":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"items":[]}}`))
		case "/api/kv/merchant/v1/stock/retrieve":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"retrieved":[{"pin_code":"0000-0000-TEST-0001","serial":"SN","denomination":40.82}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	now := time.Now().UTC()
	merchant := Merchant{ID: "merchant", OperatorID: "operator", Driver: "kvoucher", Enabled: true, APIBaseURL: server.URL + "/api/kv/merchant/v1", Credentials: map[string]string{"kvoucher_api_key": "key", "kvoucher_api_secret": "secret"}}
	driver := KVoucher{HTTP: &Transport{Client: server.Client(), AllowTestLoopback: true}}
	order := Order{ID: "order-1", OperatorID: merchant.OperatorID, MerchantID: merchant.ID, Money: Money{Currency: "MYR", Amount: ledger.MustDecimal("40.82")}, SettlementMoney: Money{Currency: "USD", Amount: ledger.MustDecimal("10")}, AcceptedAt: now, ExpiresAt: now.Add(30 * time.Minute)}
	quoted, err := driver.QuotePayment(context.Background(), merchant, order)
	if err != nil {
		t.Fatal(err)
	}
	order.PaymentQuote = &quoted
	order.Money = quoted.PayMoney
	checkout, err := driver.Create(context.Background(), merchant, order)
	if err != nil || face != "40.82" || checkout.PayMoney == nil || checkout.PayMoney.Currency != "MYR" || checkout.PayMoney.Amount.String() != "40.82" || checkout.SettlementMoney == nil || checkout.SettlementMoney.Amount.String() != "10" {
		t.Fatal(face, checkout, err)
	}
	order.ProviderID = checkout.ProviderID
	fact, err := driver.Lookup(context.Background(), merchant, order)
	if err != nil || fact.Money.Currency != "MYR" || fact.Money.Amount.String() != "40.82" {
		t.Fatal(fact, err)
	}
}

func TestKVoucherWebhookRawBodyVector(t *testing.T) {
	// Generated independently using the hex SHA-256 digest as the HMAC key.
	// The space and trailing LF are both signed.
	const body = `{"event_id":"evt-raw", "event":"order.payment_verified","data":{"id":51,"metadata":{"order_ref":"local-order","quantity":1,"paid":true}}}` + "\n"
	const signature = "sha256=7f9aadbe677ad3fe0463d4d618645a47d3fb055cd307bd4c1353c395870685c6"
	m := Merchant{Credentials: map[string]string{"webhook_secret": "fixture-key"}}
	w := Webhook{Headers: http.Header{}, Body: []byte(body)}
	w.Headers.Set("X-KVoucher-Signature", signature)
	driver := KVoucher{}
	hint, err := driver.VerifyWebhook(t.Context(), m, w)
	if err != nil || !hint.SignatureVerified || !hint.PaymentObserved || hint.OrderID != "local-order" || hint.ProviderID != "51" {
		t.Fatal(hint, err)
	}
	w.Body = bytes.TrimSpace(w.Body)
	if _, err = driver.VerifyWebhook(t.Context(), m, w); !errors.Is(err, ErrSignature) {
		t.Fatal("accepted modified raw body", err)
	}
}

func TestKVoucherOrderWebhookIdentifiers(t *testing.T) {
	m := Merchant{Credentials: map[string]string{"webhook_secret": "fixture-key"}}
	key := sha256.Sum256([]byte(m.Credentials["webhook_secret"]))
	for _, tc := range []struct {
		data string
		want error
	}{
		{`{"order_no":"B2B-1","amount":43.41,"currency":"MYR","payment_method":"gkash","payment_ref":"synthetic"}`, nil},
		{`{"order_no":"B2B-1","amount":43.41,"currency":"MYR"}`, nil},
		{`{"order_no":"B2B-1","amount":43.41,"currency":"USD"}`, ErrConflict},
		{`{"id":67,"metadata":{"order_ref":""}}`, ErrInvalid},
		{`{"metadata":{"order_ref":"local-order"},"amount":43.41}`, ErrInvalid},
	} {
		w := Webhook{Headers: http.Header{}, Body: []byte(`{"event_id":"ev","event":"order.payment_verified","data":` + tc.data + `}`)}
		mac := hmac.New(sha256.New, []byte(hex.EncodeToString(key[:])))
		mac.Write(w.Body)
		w.Headers.Set("X-KVoucher-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		hint, err := (KVoucher{}).VerifyWebhook(t.Context(), m, w)
		if !errors.Is(err, tc.want) || err == nil && (hint.ReferenceID != "B2B-1" || hint.ProviderID != "" || hint.OrderID != "" || !hint.PaymentObserved || !hint.SignatureVerified) {
			t.Errorf("%s: %+v, %v", tc.data, hint, err)
		}
	}
}

func TestKVoucherWebhookSignatureAndPaidRetrieval(t *testing.T) {
	secret := "webhook-secret"
	var retrieved bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/kv/merchant/v1/orders":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"order":{"id":30,"status":"pending_payment"}}}`))
		case "/api/kv/merchant/v1/orders/30/gkash-pay":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"payment":{"action":"https://pay.example.test/form","method":"POST","fields":{"v_amount":"10","v_currency":"MYR","CID":"M"}}}}`))
		case "/api/kv/merchant/v1/orders/30":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"order":{"id":30,"order_no":"B2B-1","status":"pins_loaded","items":[{"denomination":10,"qty":1}]}}}`))
		case "/api/kv/merchant/v1/stock/redeemed":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"items":[]}}`))
		case "/api/kv/merchant/v1/stock/retrieve":
			retrieved = true
			_, _ = w.Write([]byte(`{"ok":true,"data":{"retrieved":[{"pin_code":"0000-0000-TEST-0001","serial":"SN","expires_at":"2027-01-01","denomination":10}]}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	now := time.Now().UTC()
	merchant := Merchant{ID: "merchant", OperatorID: "operator", Driver: "kvoucher", Enabled: true, APIBaseURL: server.URL + "/api/kv/merchant/v1", Credentials: map[string]string{"kvoucher_api_key": "key", "kvoucher_api_secret": "secret", "webhook_secret": secret}}
	driver := KVoucher{HTTP: &Transport{Client: server.Client(), AllowTestLoopback: true}}
	order := Order{ID: "order-1", OperatorID: merchant.OperatorID, MerchantID: merchant.ID, Money: Money{Currency: "MYR", Amount: ledger.MustDecimal("10")}, AcceptedAt: now, ExpiresAt: now.Add(30 * time.Minute)}
	checkout, err := driver.Create(context.Background(), merchant, order)
	if err != nil || checkout.ProviderID != "30" || checkout.URL != "https://pay.example.test/form" || checkout.FormFields["v_currency"] != "MYR" {
		t.Fatal(checkout, err)
	}
	order.ProviderID = checkout.ProviderID
	fact, err := driver.Lookup(context.Background(), merchant, order)
	if err != nil || !fact.Verified() || fact.Money.Amount.Cmp(order.Money.Amount) != 0 || !retrieved {
		t.Fatal(fact, err, retrieved)
	}
	var evidence map[string]any
	if json.Unmarshal(fact.Evidence, &evidence) != nil || evidence["kvoucher_order_no"] != "B2B-1" || strings.Contains(string(fact.Evidence), "pin_code") {
		t.Fatal(string(fact.Evidence))
	}
	body := []byte(`{"event_id":"evt-1","event":"order.pins_loaded","data":{"id":30,"metadata":{"order_ref":"order-1"}}}`)
	sum := sha256.Sum256([]byte(secret))
	mac := hmac.New(sha256.New, []byte(hex.EncodeToString(sum[:])))
	mac.Write(body)
	header := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	hint, err := driver.VerifyWebhook(context.Background(), merchant, Webhook{Headers: http.Header{"X-Kvoucher-Signature": []string{header}}, Body: body})
	if err != nil || !hint.SignatureVerified || hint.OrderID != "order-1" || hint.ProviderID != "30" || !hint.Final {
		t.Fatal(hint, err)
	}
	if _, err = driver.VerifyWebhook(context.Background(), merchant, Webhook{Headers: http.Header{"X-Kvoucher-Signature": []string{"sha256=nope"}}, Body: body}); err == nil {
		t.Fatal("accepted a bad signature")
	}
	created := []byte(`{"event_id":"evt-created","event":"order.created","data":{"id":30,"metadata":{"order_ref":"order-1"}}}`)
	createdMAC := hmac.New(sha256.New, []byte(hex.EncodeToString(sum[:])))
	createdMAC.Write(created)
	createdHint, err := driver.VerifyWebhook(context.Background(), merchant, Webhook{Headers: http.Header{"X-Kvoucher-Signature": []string{"sha256=" + hex.EncodeToString(createdMAC.Sum(nil))}}, Body: created})
	if err != nil || createdHint.Kind != "test" || createdHint.Final {
		t.Fatal(createdHint, err)
	}
}

func TestKVoucherUpdatesExistingWebhookAndReturnsItsSigningCredentials(t *testing.T) {
	const publicURL = "https://tokpath.example.test"
	const target = publicURL + "/v1/payments/webhooks/kvoucher/operator"
	var reads, updates atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/kv/merchant/v1/webhooks":
			reads.Add(1)
			_, _ = w.Write([]byte(`{"ok":true,"data":{"webhooks":[{"id":4,"url":"https://other.example.test/k"},{"id":7,"url":"` + target + `"}]}}`))
		case "PUT /api/kv/merchant/v1/webhooks/7":
			updates.Add(1)
			var input struct {
				URL, Secret string
				Active      bool `json:"is_active"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.URL != target || input.Secret == "" || !input.Active {
				http.Error(w, "bad synthetic input", http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"data":{"webhook":{"id":7}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	s := NewService(nil, "", nil, &Transport{Client: server.Client(), AllowTestLoopback: true}, nil)
	m := Merchant{ID: "merchant", OperatorID: "operator", Driver: "kvoucher", Enabled: true, APIBaseURL: server.URL + "/api/kv/merchant/v1", Credentials: map[string]string{"kvoucher_api_key": "test-only", "kvoucher_api_secret": "test-only"}}
	updated, err := s.EnsureKVoucherWebhook(t.Context(), m, publicURL)
	if err != nil || updated.Credentials["webhook_id"] != "7" || updated.Credentials["webhook_secret"] == "" || m.Credentials["webhook_id"] != "" || m.Credentials["webhook_secret"] != "" {
		t.Fatal("the existing hook or the caller's credential snapshot was lost", err)
	}
	second, err := s.EnsureKVoucherWebhook(t.Context(), updated, publicURL)
	if err != nil || second.Credentials["webhook_secret"] != updated.Credentials["webhook_secret"] || reads.Load() != 1 || updates.Load() != 2 {
		t.Fatal("saving a configured hook created or rotated a second hook", reads.Load(), updates.Load(), err)
	}
}

func TestKVoucherSandboxBooksACodeBeforeTheGatewayLeavesPending(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  string
		sandbox bool
		want    error
		booked  bool
	}{
		{name: "sandbox pending", status: "pending_payment", sandbox: true, booked: true},
		{name: "live pending", status: "pending_payment", want: ErrUnpaid},
		{name: "live submitted", status: "payment_submitted", want: ErrNotFinal},
		{name: "unknown", status: "unrecognized", want: ErrNotFinal},
		{name: "expired", status: "expired", sandbox: true, want: ErrProvider},
		{name: "channel refunded", status: "refunded", want: ErrOutcomeUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var retrieved bool
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/kv/merchant/v1/orders/30":
					_, _ = w.Write([]byte(`{"ok":true,"data":{"order":{"id":30,"order_no":"B2B-1","status":"` + tc.status + `","items":[{"denomination":4,"qty":1}]}}}`))
				case "/api/kv/merchant/v1/account":
					mode := "false"
					if tc.sandbox {
						mode = "true"
					}
					_, _ = w.Write([]byte(`{"ok":true,"data":{"is_test_mode":` + mode + `}}`))
				case "/api/kv/merchant/v1/stock/redeemed":
					_, _ = w.Write([]byte(`{"ok":true,"data":{"items":[]}}`))
				case "/api/kv/merchant/v1/stock/retrieve":
					retrieved = true
					_, _ = w.Write([]byte(`{"ok":true,"data":{"retrieved":[{"pin_code":"0000-0000-TEST-0001","serial":"SN","denomination":4}]}}`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			now := time.Now().UTC()
			merchant := Merchant{ID: "merchant", OperatorID: "operator", Driver: "kvoucher", Enabled: true, APIBaseURL: server.URL + "/api/kv/merchant/v1", Credentials: map[string]string{"kvoucher_api_key": "key", "kvoucher_api_secret": "secret"}}
			driver := KVoucher{HTTP: &Transport{Client: server.Client(), AllowTestLoopback: true}}
			order := Order{ID: "order-1", OperatorID: merchant.OperatorID, MerchantID: merchant.ID, ProviderID: "30", Money: Money{Currency: "MYR", Amount: ledger.MustDecimal("4")}, AcceptedAt: now, ExpiresAt: now.Add(30 * time.Minute)}
			fact, err := driver.Lookup(context.Background(), merchant, order)
			if tc.want != nil {
				if !errors.Is(err, tc.want) || retrieved {
					t.Fatal(err, retrieved)
				}
				return
			}
			if err != nil || !fact.Verified() || fact.Money.Amount.Cmp(order.Money.Amount) != 0 || !retrieved {
				t.Fatal(fact, err, retrieved)
			}
		})
	}
}

func TestKVoucherLookupRejectsPendingStatusForADifferentOrder(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/kv/merchant/v1/orders/30" {
			t.Errorf("unexpected KVoucher request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"data":{"order":{"id":31,"status":"pending_payment"}}}`))
	}))
	t.Cleanup(server.Close)
	m := Merchant{ID: "merchant", OperatorID: "operator", Driver: "kvoucher", Enabled: true, APIBaseURL: server.URL + "/api/kv/merchant/v1", Credentials: map[string]string{"kvoucher_api_key": "key", "kvoucher_api_secret": "secret"}}
	o := paymentTestOrder(m, "MYR")
	o.ProviderID = "30"
	k := KVoucher{HTTP: &Transport{Client: server.Client(), AllowTestLoopback: true}}

	fact, err := k.Lookup(t.Context(), m, o)
	if !errors.Is(err, ErrConflict) || fact.Verified() {
		t.Fatal(fact, err)
	}
}

func TestGkashFormDecodesStringsAndPreservesNumericFieldText(t *testing.T) {
	form, err := gkashForm([]byte(`{"action":"https://pay.example.test/form","method":"POST","fields":{"callbackurl":"https:\/\/merchant.example.test\/return?a=1\u0026b=2","v_amount":8.30,"v_currency":"MYR"}}`))
	if err != nil || form.Fields["callbackurl"] != "https://merchant.example.test/return?a=1&b=2" || form.Fields["v_amount"] != "8.30" {
		t.Fatal("form fields did not retain the decoded string and original decimal text", err)
	}
	for _, invalid := range []string{"true", "{}", "[]", "null"} {
		_, err := gkashForm([]byte(`{"action":"https://pay.example.test/form","method":"POST","fields":{"callbackurl":` + invalid + `}}`))
		if !errors.Is(err, ErrProvider) {
			t.Fatal("accepted a non-string or non-number form field", invalid, err)
		}
	}
}

func TestKVoucherLiveCustomPaymentVerification(t *testing.T) {
	const query = `{"id":67,"order_no":"B2B-1","currency":"MYR","payment_ref":"fixture","status":"payment_verified","metadata":{"order_ref":"local"},"items":[{"custom":true,"denomination":41.50,"qty":1}],"subtotal":41.50,"total_fees":1.91,"total_amount":43.41}`
	var order kvoucherOrder
	if err := json.Unmarshal([]byte(query), &order); err != nil {
		t.Fatal(err)
	}
	m := Merchant{ID: "merchant", OperatorID: "operator", Driver: "kvoucher"}
	o := paymentTestOrder(m, "MYR")
	o.ID, o.ProviderID, o.kvoucherOrderNo = "local", "67", "B2B-1"
	o.Money.Amount = ledger.MustDecimal("41.50")
	o.kvoucherCheckoutTotal = &Money{Currency: "MYR", Amount: ledger.MustDecimal("43.41")}
	for _, tc := range []struct {
		name, event, amount, ref, fees string
		want                           error
	}{
		{"verified", "order.payment_verified", "43.41", "fixture", "1.91", nil},
		{"no event", "", "", "", "1.91", ErrNotFinal},
		{"other receipt", "order.completed", "43.41", "", "1.91", ErrNotFinal},
		{"face as total", "order.payment_verified", "41.5", "", "1.91", ErrConflict},
		{"wrong fee", "order.payment_verified", "43.41", "", "0.91", ErrConflict},
		{"wrong reference", "order.payment_verified", "43.41", "other", "1.91", ErrConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := o
			if tc.event != "" {
				input.kvoucherVerification = &kvoucherVerification{Event: tc.event, Amount: tc.amount}
				if tc.ref != "" {
					input.kvoucherVerification.PaymentRefHash = fingerprint(tc.ref)
				}
			}
			result := order
			result.Fees = json.Number(tc.fees)
			fact, err := result.customReceipt(m, input, input.Money.Amount)
			if !errors.Is(err, tc.want) {
				t.Fatal(err)
			}
			if err == nil && (!fact.Verified() || fact.Money.Amount.String() != "41.5" || fact.MerchantNet != nil || fact.OccurredAt != nil || bytes.Contains(fact.Evidence, []byte("fixture"))) {
				t.Fatal(fact)
			}
		})
	}
}
