package portal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

func (f *testApp) installTestStorefront(t *testing.T) {
	t.Helper()
	a := f.a
	ctx := t.Context()
	if err := InstallRetail(ctx, a.DB, a.Installation); err != nil {
		t.Fatal(err)
	}
	if err := a.DB.Table("atg_cutover").Where("id='retail'").Take(&a.Retail).Error; err != nil {
		t.Fatal(err)
	}
}

func TestATGStorefrontSaleOverHTTP(t *testing.T) {
	f := setupPortal(t)
	f.installTestStorefront(t)
	a := f.a
	platform := "/v1/operators/" + a.Installation.OperatorID + "/atg/"
	store := "/v1/operators/" + a.Retail.OperatorID + "/atg/"
	request := func(method, path string, in any, key string) map[string]any {
		t.Helper()
		status, out, _ := f.call(t, method, path, in, key)
		if status != 200 {
			t.Fatalf("%s %s: HTTP %d error %v", method, path, status, out["error"])
		}
		return out
	}
	staff := func() { f.login(t, "staff", "owner@example.test", "owner-password-test") }
	staff()
	req := map[string]any{"received_at": time.Now().UTC(), "buyer_id": a.Retail.OperatorID, "reference": "receipt-1", "amount": "500", "currency": "CNY", "quantity": "9000"}
	request("POST", platform+"supplies", req, "")
	request("POST", platform+"supplies", req, "")
	preview := request("POST", store+"trial-price", map[string]any{"currency": "USD", "quantity": "1000", "tiers": []any{map[string]string{"after_atg": "500", "rate": "0.8"}}}, "")
	if preview["amount"] != "9" || preview["quantity"] != "1000" || preview["paid_atg"] != "900" || preview["token"] != nil || len(preview["segments"].([]any)) != 2 {
		t.Fatal(preview)
	}
	day := time.Now().UTC().AddDate(0, 0, -2).Format(time.DateOnly)
	fx := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RequestURI() != "/v2/rate/usd/cny" || r.Header.Get("Authorization") != "" {
			t.Error("reference request should not require a credential")
		}
		fmt.Fprintf(w, `{"base":"USD","quote":"CNY","rate":7.20,"date":"%s"}`, day)
	}))
	defer fx.Close()
	a.Payments.FXBaseURL = fx.URL
	trial := request("POST", store+"trial-price", map[string]any{"currency": "CNY", "quantity": "1000"}, "")
	if trial["amount"] != "72" || trial["rate_source"] != "Frankfurter" || trial["rate_date"] != day+"T00:00:00Z" {
		t.Fatal(trial)
	}
	fx.Close()
	if settings := request("GET", store+"settings", nil, ""); settings["version"] != float64(0) {
		t.Fatal("test price persisted settings", settings)
	}
	request("POST", store+"settings", map[string]any{"methods": []any{map[string]any{"name": "Wire", "provider": "offline", "enabled": true, "instructions": "Transfer to test bank", "currencies": []string{"USD", "CNY"}}}, "currencies": []string{"USD", "CNY"}, "tiers": []any{map[string]string{"after_atg": "500", "rate": "0.8"}}}, "")
	request("POST", store+"policy", map[string]any{"threshold_atg": "900", "direct_rate": "0.05", "invitee_atg": "2"}, "")
	if err := a.DB.Exec("UPDATE organization_operator_statuses SET registration=true,new_purchase=true,activity=true WHERE operator_id=?", a.Retail.OperatorID).Error; err != nil {
		t.Fatal(err)
	}
	f.registered(t, "buyer@example.test")
	customer := func() { f.login(t, "customer", "buyer@example.test", "customer-password-test") }
	customer()
	prefix := "/v1/me/atg/"
	if out := request("GET", prefix+"terms", nil, ""); out["open"] != true {
		t.Fatal(out)
	}
	cny := request("POST", prefix+"quote", map[string]string{"currency": "CNY", "quantity": "1000"}, "")
	if cny["amount"] != "64.8" || cny["paid_atg"] != "900" || cny["rate_date"] != trial["rate_date"] || cny["rate_source"] != trial["rate_source"] {
		t.Fatal("store and customer should share the dated reference")
	}
	quote := request("POST", prefix+"quote", map[string]string{"currency": "USD", "quantity": "1000"}, "")
	if quote["amount"] != "9" || quote["paid_atg"] != "900" {
		t.Fatal(quote["amount"], quote["paid_atg"])
	}
	orderKey := uuid.NewString()
	submit := func() map[string]any {
		return request("POST", prefix+"orders", map[string]any{"token": quote["token"]}, orderKey)
	}
	order := submit()
	if order["id"] != submit()["id"] || order["instructions"] == nil {
		t.Fatal(order)
	}
	staff()
	inventory := func() map[string]any { return request("GET", store+"inventory", nil, "") }
	if st := inventory(); st["held"] != "1000" || st["available"] != "7998" {
		t.Fatal(st)
	}
	if facts := overviewFacts(t, f, a.Retail.OperatorID); facts["pending_order_work"]["value"] != "1" || facts["stock_held_atg"]["value"] != "1000" || facts["active_customers"]["value"] != "1" {
		t.Fatal(facts)
	}
	if page := request("GET", store+"orders?payment_status=offline_pending", nil, ""); len(page["items"].([]any)) != 1 {
		t.Fatal("missing offline payment", page)
	}
	receipt := map[string]any{"order_id": order["id"], "currency": "USD", "amount": "9", "reference": "paid-1", "paid_at": order["created_at"]}
	request("POST", store+"receive", receipt, "")
	request("POST", store+"receive", receipt, "")
	if out := request("GET", store+"orders?status=completed&customer=buyer@example.test", nil, ""); len(out["items"].([]any)) != 1 {
		t.Fatal(out)
	}
	if st := inventory(); st["held"] != "0" || st["available"] != "7998" {
		t.Fatal(st)
	}
	if facts := overviewFacts(t, f, a.Retail.OperatorID); facts["pending_order_work"]["value"] != "0" || facts["today_sold_atg"]["value"] != "1000" || facts["stock_atg"]["value"] != "7998" {
		t.Fatal(facts)
	}
	facts := overviewFacts(t, f, a.Installation.OperatorID)
	child := facts[a.Retail.OperatorID]
	if child["purchased_atg"] != "9000" || child["stock"] != "7998" || facts["open_routes"]["value"] != "0" || facts["supplied_atg"]["value"] != "9000" || facts["stock_atg"] != nil || facts["today_sold_atg"] != nil {
		t.Fatal(facts)
	}
	journal := request("GET", "/v1/operators/"+a.Retail.OperatorID+"/ledger?view=journals", nil, "")
	matched := map[string]bool{}
	for _, row := range journal["items"].([]any) {
		v := row.(map[string]any)["values"].(map[string]any)
		kind := v["kind"].(string)
		if kind == "stock_sale" || kind == "stock_supply_in" {
			src := v["source"].(map[string]any)
			if kind == "stock_sale" && (src["amount"] != "9" || src["unit"] != "USD" || !strings.Contains(src["url"].(string), "/orders?record="+order["id"].(string))) {
				t.Fatal(src)
			}
			if kind == "stock_supply_in" && (src["amount"] != "500" || src["unit"] != "CNY" || !strings.Contains(src["url"].(string), "/procurement?record=")) {
				t.Fatal(src)
			}
			matched[kind] = true
		}
	}
	if len(matched) != 2 {
		t.Fatal("missing original receipt in ledger", matched)
	}
	for _, decision := range []string{"suspended", "active"} {
		result := request("POST", store+"function", map[string]any{"customer_id": order["customer_id"], "status": decision, "evidence": "test status", "release_blocked": false}, "")
		if result["status"] != decision || result["id"] == nil {
			t.Fatal(result)
		}
	}
	status, _, _ := f.call(t, "POST", platform+"settings", map[string]any{}, "")
	if status != 403 {
		t.Fatal(status)
	}
	customer()
	if out := request("GET", "/v1/me/credits", nil, ""); out["customer_atg"].(map[string]any)["available"] != "1002" {
		t.Fatal(out)
	}
	if out := request("GET", "/v1/me/referrals", nil, ""); out["qualified"] != true || out["paid_atg"] != "900" {
		t.Fatal(out)
	}
	history := request("GET", prefix+"orders", nil, "")["items"].([]any)
	if len(history) != 1 || history[0].(map[string]any)["reference"] != nil {
		t.Fatal(history)
	}
	request("GET", prefix+"history", nil, "")
	staff()
	r := request("GET", "/v1/operators/"+a.Installation.OperatorID+"/reports/financial", nil, "")
	self := r["self"].(map[string]any)
	if self["supplied_atg"] != "9000" {
		t.Fatalf("platform supply: %#v", self)
	}
	var found bool
	for _, item := range r["operators"].([]any) {
		o := item.(map[string]any)
		if o["operator_id"] == a.Retail.OperatorID {
			found = true
			if o["sold_atg"] != "1000" || o["stock"] != "7998" {
				t.Fatalf("store: %#v", o)
			}
			if len(o["money"].([]any)) != 2 {
				t.Fatalf("currencies: %#v", o)
			}
		}
	}
	if !found {
		t.Fatal("store performance not visible")
	}
	for kind, quantity := range map[string]string{"gift": "10", "compensation": "30"} {
		request("POST", store+"gifts", map[string]any{"customer_id": order["customer_id"], "kind": kind, "quantity": quantity, "reason": "receipt test"}, uuid.NewString())
	}
	customer()
	second := request("POST", prefix+"quote", map[string]string{"currency": "USD", "quantity": "500"}, "")
	request("POST", prefix+"orders", map[string]any{"token": second["token"]}, uuid.NewString())
	staff()
	check := request("GET", "/v1/operators/"+a.Retail.OperatorID+"/reports/financial", nil, "")["self"].(map[string]any)
	for field, want := range map[string]string{"balance": "7958", "held": "500", "stock": "7458", "sold_atg": "1000", "gift_atg": "12", "compensation_atg": "30", "purchased_atg": "9000", "commission_atg": "0", "external_atg": "0"} {
		if check[field] != want {
			t.Errorf("report %s=%v want %s", field, check[field], want)
		}
	}
	if check["active_customers"] != float64(0) || check["customers"] != float64(1) || check["success_rate"] != nil {
		t.Error("a registered customer with no calls was counted as a model user", check["active_customers"], check["customers"], check["success_rate"])
	}
	t.Log("9000 purchased, 1000 sold, 2 registration + 10 gift, 30 compensation, 500 held, 7458 available, one customer and no active users")
}

func overviewFacts(t *testing.T, f *testApp, operator string) map[string]map[string]any {
	t.Helper()
	status, out, _ := f.call(t, "GET", "/v1/operators/"+operator+"/overview", nil, "")
	mustOK(t, status, out)
	facts := map[string]map[string]any{}
	for _, raw := range out["items"].([]any) {
		row := raw.(map[string]any)
		facts[row["id"].(string)] = row["values"].(map[string]any)
	}
	return facts
}

func TestPaymentCallbackWithoutCustomerSession(t *testing.T) {
	f, customer, orders := pooledInvoiceFixture(t)
	ctx, a := t.Context(), f.a
	op := orders[0].OperatorID
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var bank atg.Receipt
	a.ATG.Gateways = map[string]atg.Gateway{"sandbox": {Verify: func(_ context.Context, h http.Header, body []byte) (atg.Confirmation, error) {
		if h.Get("Signature") != "verified" {
			return atg.Confirmation{}, atg.ErrInvalid
		}
		return atg.Confirmation{OperatorID: op, Paid: string(body) == "captured", Receipt: bank}, nil
	}}}
	settings, err := a.ATG.Settings(ctx, nil, op)
	must(err)
	settings.Methods = []atg.PaymentMethod{{Provider: "sandbox", Name: "Test", Enabled: true, Currencies: []string{"USD"}}}
	_, err = a.ATG.SaveSettings(ctx, nil, op, a.Installation.OwnerStaffID, settings)
	must(err)
	q, err := a.ATG.Preview(ctx, op, customer, atg.QuoteInput{Quantity: ledger.MustDecimal("100"), Currency: "USD"})
	must(err)
	o, err := a.ATG.Accept(ctx, nil, op, customer, uuid.NewString(), q.Token)
	must(err)
	bank = atg.Receipt{OrderID: o.ID, Currency: o.Currency, Amount: o.Amount, Reference: "payment-1", PaidAt: o.CreatedAt}
	call := func(provider, signature, body string, status int) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "POST", f.server.URL+"/v1/payments/"+provider+"/notify", strings.NewReader(body))
		must(err)
		req.Header.Set("Signature", signature)
		res, err := http.DefaultClient.Do(req)
		must(err)
		res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("notification: want %d, got %d", status, res.StatusCode)
		}
	}
	check := func(balance, held string, n int64) {
		t.Helper()
		st, err := a.ATG.Stock(ctx, nil, op)
		must(err)
		customerBalance, err := a.Ledger.CustomerAssetSummary(ctx, nil, op, customer, time.Time{})
		must(err)
		var count int64
		must(a.DB.Model(&atg.Payment{}).Where("order_id=? AND notified_at IS NOT NULL", o.ID).Count(&count).Error)
		if customerBalance.AvailableATG.String() != balance || st.Held.String() != held || count != n {
			t.Fatal("callback state", customerBalance.AvailableATG, st.Held, count)
		}
	}
	call("unknown", "verified", "captured", 404)
	call("sandbox", "", "captured", 400)
	call("sandbox", "verified", "authorized", 400)
	check("1000", "100", 0)
	for range 2 {
		call("sandbox", "verified", "captured", 204)
		check("1100", "0", 1)
	}
	t.Log("no session, unknown 404, unverified / authorization only 400, captured twice 204, one receipt and one 100 ATG credit")
}

// Hold a real HTTP invocation open while the same customer orders and pays.
// Credit must be usable immediately without touching the inference hold or
// taking stock a second time when the upstream result arrives.
func TestRetailSaleWhileInferenceIsHeld(t *testing.T) {
	f, user, orders := pooledInvoiceFixture(t)
	op, a, ctx := orders[0].OperatorID, f.a, t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	wait, release := context.WithCancel(ctx)
	started := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started <- struct{}{}
		<-wait.Done()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"concurrent","object":"chat.completion","created":123,"model":"test-chat","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":3,"total_tokens":11}}`)
	}))
	defer upstream.Close()
	defer release()
	model := f.configureExternalCatalog(t, upstream.URL, modelruntime.Chat)
	pool := catalog.DefaultModelPoolID
	must(a.Catalog.SetPoolAuthorization(ctx, a.Installation.OperatorID, op, pool, true, 0))
	must(a.Catalog.SetPoolListing(ctx, op, pool, true, 0))
	must(a.DB.Exec("UPDATE organization_operator_statuses SET model_usage=true WHERE operator_id IN ?", []string{a.Installation.OperatorID, op}).Error)
	a.Usage.ResultStore = &modelTaskTestStore{}
	key, err := a.Usage.CreateKey(ctx, user, uuid.NewString(), usage.KeyInput{Name: "Concurrency", Period: ledger.Month, Timezone: "UTC"})
	must(err)
	body := strings.NewReader(`{"model":"` + model + `","messages":[{"role":"user","content":"test"}],"max_tokens":20}`)
	req, err := http.NewRequestWithContext(ctx, "POST", f.server.URL+"/v1/chat/completions", body)
	must(err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key.Secret)
	req.Header.Set("Idempotency-Key", uuid.NewString())
	complete := make(chan error, 1)
	go func() {
		res, err := http.DefaultClient.Do(req)
		if err == nil {
			defer res.Body.Close()
			_, err = io.Copy(io.Discard, res.Body)
			if res.StatusCode != 200 {
				err = errors.New(res.Status)
			}
		}
		complete <- err
	}()
	select {
	case <-started:
	case err := <-complete:
		t.Fatal("call ended before reaching provider", err)
	case <-time.After(10 * time.Second):
		t.Fatal("no upstream request")
	}
	balances := func(wantWallet, wantStock string) ledger.Decimal {
		t.Helper()
		w, e := a.Ledger.CustomerAssetSummary(ctx, nil, op, user, time.Time{})
		must(e)
		s, e := a.ATG.Stock(ctx, nil, op)
		must(e)
		if w.OrdinaryRemainingATG.String() != wantWallet || s.Available.String() != wantStock || !s.Held.IsZero() {
			t.Fatal("wrong wallet or stock", w, s)
		}
		return w.HeldATG
	}
	hold := balances("1000", "19000")
	if hold.Sign() <= 0 {
		t.Fatal("no hold")
	}
	q, err := a.ATG.Preview(ctx, op, user, atg.QuoteInput{Quantity: ledger.MustDecimal("100"), Currency: "USD"})
	must(err)
	o, err := a.ATG.Accept(ctx, nil, op, user, uuid.NewString(), q.Token)
	must(err)
	for range 2 {
		_, err := a.ATG.Receive(ctx, nil, op, a.Installation.OwnerStaffID, atg.Receipt{PaidAt: o.CreatedAt, OrderID: o.ID, Currency: o.Currency, Amount: o.Amount, Reference: "concurrent"})
		must(err)
	}
	if h := balances("1100", "18900"); h.Cmp(hold) != 0 {
		t.Fatal("sale changed model hold", h)
	}
	release()
	must(<-complete)
	if h := balances("1099.989", "18900"); !h.IsZero() {
		t.Fatal("hold leaked", h)
	}
	t.Logf("live model hold %s unchanged during 100 ATG sale, customer 1000 -> 1100 -> 1099.989, stock 19000 -> 18900 -> 18900, held 0", hold)
}

// Shorten only the fixture deadline, leaving the real hold, clock and expiry
// transaction intact. No periodic job should be needed to close either order.
func TestOrderDeadlineWakesAndRecoversOnRestart(t *testing.T) {
	f, customer, orders := pooledInvoiceFixture(t)
	a, op := f.a, orders[0].OperatorID
	start, err := a.ATG.Stock(t.Context(), nil, op)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"notify", "restart"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			wake := make(chan struct{}, 1)
			scan := make(chan error, 8)
			run := func() {
				done := make(chan struct{})
				go func() {
					defer close(done)
					a.runATGOrders(ctx, wake, func(_ string, err error) {
						select {
						case scan <- err:
						case <-ctx.Done():
						}
					})
				}()
				t.Cleanup(func() { cancel(); <-done })
			}
			wait := func() {
				t.Helper()
				select {
				case err := <-scan:
					if err != nil {
						t.Fatal(err)
					}
				case <-ctx.Done():
					t.Fatal("order timer did not run", ctx.Err())
				}
			}
			if mode == "notify" {
				startTestWorkerListener(t, a, func(s string) {
					if s == "atg_orders" {
						signalWorker(wake)
					}
				})
				run()
				wait()
			}
			q, err := a.ATG.Preview(ctx, op, customer, atg.QuoteInput{Quantity: ledger.MustDecimal("100"), Currency: "USD"})
			if err != nil {
				t.Fatal(err)
			}
			var o atg.Order
			if err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				var e error
				o, e = a.ATG.Accept(ctx, tx, op, customer, uuid.NewString(), q.Token)
				if e != nil {
					return e
				}
				if o.ExpiresAt.Sub(o.CreatedAt) != 15*time.Minute {
					t.Fatal("wrong payment window")
				}
				return tx.Exec("UPDATE atg_orders SET expires_at=clock_timestamp()+interval '350 millisecond' WHERE id=?", o.ID).Error
			}); err != nil {
				t.Fatal(err)
			}
			if mode == "restart" {
				run()
			}
			for {
				wait()
				var row atg.Order
				if err := a.DB.First(&row, "id=?", o.ID).Error; err != nil {
					t.Fatal(err)
				}
				if row.Status == "pending" {
					continue
				}
				end, err := a.ATG.Stock(ctx, nil, op)
				if err != nil || row.Status != "expired" || row.ClosedAt == nil || row.ClosedAt.Before(row.ExpiresAt) ||
					end.Held.String() != start.Held.String() || end.Available.String() != start.Available.String() {
					t.Fatal("deadline or stock", row.Status, row.ClosedAt, row.ExpiresAt, end.Available, end.Held, err)
				}
				t.Logf("delay after expiry %s, available %s, held %s", row.ClosedAt.Sub(row.ExpiresAt), end.Available, end.Held)
				break
			}
		})
	}
}
