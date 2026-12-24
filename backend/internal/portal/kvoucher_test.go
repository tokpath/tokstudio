package portal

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

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/payments"
)

type kvRoundTrip func(*http.Request) (*http.Response, error)

func (fn kvRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

// The browser and provider use different routes and authentication. Exercise
// both through the real router, with just the merchant HTTP transport replaced.
func TestKVoucherStorefrontHTTP(t *testing.T) {
	f := setupPortal(t)
	f.installTestStorefront(t)
	a := f.a
	a.Config.PublicBaseURL = "https://127.0.0.1"
	op := a.Retail.OperatorID
	store := "/v1/operators/" + op + "/atg/"
	callback := "/v1/payments/kvoucher/notify/" + op
	var mu sync.Mutex
	var hook, ref string
	transport := kvRoundTrip(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		var body string
		switch r.Method + " " + strings.TrimPrefix(r.URL.RequestURI(), "/api/kv/merchant/v1") {
		case "GET /account":
			body = `{"merchant_id":5,"api_key_scope":"full","currency":"MYR","is_test_mode":true}`
		case "GET /webhooks?page=1&per_page=100":
			body = `[]`
		case "POST /webhooks":
			var input struct{ URL, Secret string }
			if json.NewDecoder(r.Body).Decode(&input) != nil || input.URL != "https://127.0.0.1/api"+callback || input.Secret == "" {
				t.Error("unexpected hook destination")
			}
			hook = input.Secret
			body = `{"id":4}`
		case "GET /api/exchange-rates?base=MYR":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"base":"MYR","rates":{"USD":0.25}}`))}, nil
		case "POST /orders":
			var order struct{ Metadata map[string]string }
			if json.NewDecoder(r.Body).Decode(&order) != nil {
				t.Error("invalid order")
			}
			ref = order.Metadata["order_ref"]
			body = `{"id":23,"order_no":"KV-23","status":"pending_payment"}`
		case "POST /orders/23/gkash-pay":
			body = `{"method":"POST","action":"https://api.gkash.my/api/paymentform.aspx","fields":{"v_cartid":"cart-private","v_currency":"MYR","v_amount":"4.10","signature":"test-only"}}`
		case "GET /orders/23":
			body = fmt.Sprintf(`{"id":23,"order_no":"KV-23","metadata":{"order_ref":%q},"status":"payment_verified","payment_ref":"ref-private","currency":"MYR","subtotal":4,"total_amount":4.10,"total_fees":0.10,"items":[{"denomination":4,"qty":1,"custom":true}]}`, ref)
		default:
			return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"data":` + body + `}`))}, nil
	})
	a.ATG.InstallKVoucher(&payments.KVoucher{Sandbox: true, HTTP: &payments.Transport{Client: &http.Client{Transport: transport}}})
	request := func(method, path string, in any) map[string]any {
		t.Helper()
		status, out, _ := f.call(t, method, path, in, "")
		if status != 200 {
			t.Fatalf("%s %s: %d %v", method, path, status, out["error"])
		}
		encoded, _ := json.Marshal(out)
		if strings.Contains(string(encoded), "fixture-merchant") || strings.Contains(string(encoded), "ref-private") ||
			!strings.HasSuffix(path, "/gkash") && strings.Contains(string(encoded), "cart-private") {
			t.Fatal("private checkout data disclosed")
		}
		return out
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	request("POST", "/v1/operators/"+a.Installation.OperatorID+"/atg/supplies", map[string]any{"received_at": time.Now().UTC(), "buyer_id": op, "reference": "wire-1", "amount": "100", "currency": "USD", "quantity": "1000"})
	request("POST", store+"kvoucher", map[string]any{"api_key": "fixture-merchant-key", "api_secret": "fixture-merchant-secret", "version": 0})
	if err := a.DB.Exec("UPDATE organization_operator_statuses SET registration=true,new_purchase=true,activity=true WHERE operator_id=?", op).Error; err != nil {
		t.Fatal(err)
	}
	f.registered(t, "kv-buyer@example.test")
	f.login(t, "customer", "kv-buyer@example.test", "customer-password-test")
	const me = "/v1/me/atg/"
	if terms := request("GET", me+"terms", nil); terms["open"] != true {
		t.Fatal("missing checkout")
	}
	q := request("POST", me+"quote", map[string]string{"currency": "MYR", "quantity": "100"})
	order := request("POST", me+"orders", map[string]any{"token": q["token"]})
	id := order["id"].(string)
	form := request("POST", me+"orders/"+id+"/gkash", map[string]int{"generation": 0})
	if form["order_id"] != id || form["gross"] != "4.1" {
		t.Fatal("bad checkout")
	}
	view := func(path string) map[string]any {
		t.Helper()
		page := request("GET", path+"orders?order_id="+id, nil)
		row := page["items"].([]any)[0].(map[string]any)
		detail := row["kvoucher"].(map[string]any)
		if detail["order_no"] != "KV-23" || detail["generation"] != float64(1) || row["payer_fee"] != "0.1" {
			t.Fatal("checkout information missing")
		}
		return row
	}
	if view(me)["payment_status"] != "unpaid" {
		t.Fatal("premature credit")
	}
	signed := `{"event":"order.payment_verified","event_id":"evt-1","data":{"order_no":"KV-23","currency":"MYR","amount":4.10,"payment_ref":"ref-private"}}`
	mu.Lock()
	digest := sha256.Sum256([]byte(hook))
	mu.Unlock()
	mac := hmac.New(sha256.New, []byte(hex.EncodeToString(digest[:])))
	mac.Write([]byte(signed))
	notify := func(body string) int {
		t.Helper()
		r, e := http.NewRequest("POST", f.server.URL+callback, strings.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-KVoucher-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		res, e := http.DefaultClient.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		res.Body.Close()
		return res.StatusCode
	}
	if status := notify(signed + " "); status < 400 || status >= 500 {
		t.Fatalf("bad signature returned %d", status)
	}
	for i := 0; i < 2; i++ {
		if status := notify(signed); status != 204 {
			t.Fatalf("callback returned %d", status)
		}
		if err := a.ATG.ConfirmDue(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if view(me)["delivery_status"] != "delivered" {
		t.Fatal("missing customer delivery")
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	if view(store)["payment_status"] != "paid" || request("GET", store+"inventory", nil)["available"] != "900" {
		t.Fatal("merchant balance")
	}
	// An operations key may keep an existing method enabled without receiving
	// credentials, form data or access to merchant configuration.
	ops := f.issueOps(t, op, "sales.get", "sales.save", "order.get", "order.list")
	sales := ops.ok(t, "sales.get", nil)
	edit := gin.H{"expected_version": sales["version"], "tiers": sales["tiers"], "currencies": sales["currencies"], "methods": sales["methods"], "withdrawal_minimum": sales["withdrawal_minimum"], "dry_run": true}
	ops.ok(t, "sales.save", edit)
	edit["api_secret"] = "disallowed"
	ops.call(t, "sales.save", edit, 400)
	list := ops.ok(t, "order.list", gin.H{"order_id": id})
	detail := ops.ok(t, "order.get", gin.H{"order_id": id})["order"].(map[string]any)
	for _, row := range []map[string]any{opsFind(t, list, "id", id), detail} {
		if row["payer_fee"] != "0.1" || row["amount"] != "4" || row["kvoucher"].(map[string]any)["gross"] != "4.1" || row["receipts"] != nil {
			t.Fatal("invalid public checkout summary")
		}
	}
	raw, _ := json.Marshal([]any{sales, detail, list})
	for _, value := range []string{"fixture-merchant", "cart-private", "ref-private", "signature", "api_key", "api_secret", "hook_secret"} {
		if strings.Contains(string(raw), value) {
			t.Fatal("private checkout field returned to operations client")
		}
	}
}
