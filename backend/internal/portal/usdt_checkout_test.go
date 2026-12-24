package portal

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
)

type observedTransfer usdt.Observation

func (event observedTransfer) Read(_ context.Context, _ string, _ string, c usdt.Cursor) (usdt.Page, error) {
	if !c.Watch {
		return usdt.Page{}, fmt.Errorf("missing live watch")
	}
	return usdt.Page{Through: event.At.Add(-time.Microsecond), Observed: []usdt.Observation{usdt.Observation(event)}}, nil
}

type finalizedDeposits []usdt.Deposit

func (events finalizedDeposits) Read(_ context.Context, _ string, _ string, _ usdt.Cursor) (usdt.Page, error) {
	return usdt.Page{Through: events[len(events)-1].PaidAt, Deposits: events}, nil
}

func TestPostgresOperationsUSDTStorefront(t *testing.T) {
	f, platform, store := opsRetail(t)
	platform.ok(t, "supply.register", opsFunds(store.space, "5000", "test-inventory"))
	networks := []gin.H{
		{"name": "TRON", "provider": usdt.TRON, "address": "TDp4x8kCJ6aHz8wnqZgkaVQAm2ajH1og3L", "enabled": true, "currencies": []string{"USDT"}},
		{"name": "BNB", "provider": usdt.BSC, "address": "0xfB6916095ca1df60bB79Ce92cE3Ea74c37c5d359", "enabled": true, "currencies": []string{"USDT"}},
	}
	settings := gin.H{"expected_version": 0, "tiers": []any{}, "methods": networks, "currencies": []string{"USD"}, "withdrawal_minimum": "10"}
	trcAddress := networks[0]["address"]
	networks[0]["address"] = networks[1]["address"]
	if got := store.call(t, "sales.save", settings, 400); got["code"] != "invalid_receiving_address" {
		t.Fatal(got)
	}
	networks[0]["address"] = trcAddress
	store.previewAndApply(t, "sales.save", settings)
	saved := store.ok(t, "sales.get", nil)
	if saved["version"] != float64(1) || len(saved["methods"].([]any)) != 2 {
		t.Fatal("missing networks")
	}
	if price := store.ok(t, "sales.quote", gin.H{"quantity": "500", "currency": "USDT"}); price["amount"] != "5" {
		t.Fatal("USDT not priced 1:1")
	}
	f.registered(t, "stable-buyer@example.test")
	f.login(t, "customer", "stable-buyer@example.test", "customer-password-test")
	req := func(method, path string, data gin.H) map[string]any {
		t.Helper()
		var in any
		if data != nil {
			in = data
		}
		status, out, _ := f.call(t, method, "/v1/me/atg/"+path, in, "")
		if status != 200 {
			t.Fatalf("%s %s %d %v", method, path, status, out["error"])
		}
		return out
	}
	terms := req("GET", "terms", nil)
	if terms["open"] != true {
		t.Fatal("sales closed")
	}
	for i, m := range terms["methods"].([]any) {
		v := m.(map[string]any)
		if v["address"] != nil || v["provider"] != networks[i]["provider"] {
			t.Fatal("payable too early or wrong chain")
		}
		q := req("POST", "quote", gin.H{"method_id": v["id"], "currency": "USDT", "amount": "1"})
		if q["address"] != nil || q["match_increment"] == nil {
			t.Fatal("preview leaked address or omitted amount suffix")
		}
		o := req("POST", "orders", gin.H{"token": q["token"]})
		if o["address"] != networks[i]["address"] || o["amount"] != q["amount"] || o["verification_until"] == nil {
			t.Fatal(o)
		}
		// The order uses PostgreSQL time. A local app clock behind a VM
		// would otherwise simulate a transfer made before order creation.
		var paidAt time.Time
		opsCheck(t, f.a.DB.Raw("SELECT clock_timestamp()").Scan(&paidAt).Error)
		paidAt = paidAt.UTC()
		amount := ledger.MustDecimal(o["amount"].(string))
		prefix := "trc20:"
		if i > 0 {
			prefix = "bep20:0x"
		}
		events := finalizedDeposits{{Reference: fmt.Sprintf("%s%064x:0", prefix, 12), Amount: amount, PaidAt: paidAt},
			{Reference: fmt.Sprintf("%s%064x:1", prefix, 14), Amount: ledger.MustDecimal("0.04"), PaidAt: paidAt}}
		if q["amount"] != "1.0001" || q["base_amount"] != "1" {
			t.Fatal(q["amount"], q["base_amount"])
		}
		if pending := req("GET", "terms", nil)["pending_order"].(map[string]any); pending["id"] != o["id"] || pending["confirming"] != false {
			t.Fatal(pending)
		}
		if code, _, _ := f.call(t, "POST", "/v1/me/atg/orders", gin.H{"token": q["token"]}, ""); code != 409 {
			t.Fatal("concurrent order accepted", code)
		}
		f.opsSQL(t, "UPDATE atg_usdt_wallets SET next_at=now() WHERE provider=?", v["provider"])
		_, err := f.a.ATG.ScanUSDT(t.Context(), v["provider"].(string), observedTransfer{Reference: events[0].Reference, Amount: amount, At: paidAt})
		opsCheck(t, err)
		confirming := req("GET", "orders?order_id="+o["id"].(string), nil)["items"].([]any)[0].(map[string]any)
		if confirming["address"] != nil || confirming["instructions"] != nil || confirming["payment_status"] != "confirming" ||
			confirming["transaction_id"] == nil || confirming["completed_at"] != nil || confirming["credit_journal_id"] != nil {
			t.Fatal(confirming)
		}
		if code, _, _ := f.call(t, "POST", "/v1/me/atg/orders/"+o["id"].(string)+"/close", gin.H{}, ""); code != 409 {
			t.Fatalf("accepted cancel while observed %d", code)
		}
		opsFind(t, store.ok(t, "order.list", gin.H{"payment_status": "confirming"}), "id", o["id"])
		f.opsSQL(t, "UPDATE atg_usdt_wallets SET next_at=now() WHERE provider=?", v["provider"])
		_, err = f.a.ATG.ScanUSDT(t.Context(), v["provider"].(string), events)
		opsCheck(t, err)
		order := req("GET", "orders?order_id="+o["id"].(string), nil)["items"].([]any)[0].(map[string]any)
		if order["delivery_status"] != "delivered" || order["address"] != nil || order["payment_status"] != "paid" || order["transaction_id"] != confirming["transaction_id"] || req("GET", "terms", nil)["pending_order"] != nil {
			t.Fatal(order)
		}
		exception := store.ok(t, "receipt.exceptions", gin.H{"status": "pending"})["items"].([]any)[0].(map[string]any)
		if exception["exception_code"] != "unmatched" || exception["order_id"] != "" || exception["receiving_address"] != networks[i]["address"] {
			t.Fatal(exception)
		}
		if got := store.call(t, "receipt.supplement", gin.H{"receipt_id": exception["id"], "reason": "no matching order"}, 409); got["code"] != "unmatched_receipt" {
			t.Fatal(got)
		}
		store.ok(t, "receipt.resolve", gin.H{"receipt_id": exception["id"], "reason": "verified externally"})
	}
	// A chain outage can affect many transfers, but a single operator should
	// only receive one in-app warning per network per UTC day.
	for _, provider := range []string{usdt.TRON, usdt.TRON, usdt.BSC, usdt.BSC} {
		opsCheck(t, f.a.ATG.USDTAlert(t.Context(), store.space, provider))
	}
	var refs []string
	opsCheck(t, f.a.DB.Table("operations_notifications").Where("operator_id=? AND business_key LIKE 'risk:usdt:%'", store.space).Order("reference").Pluck("reference", &refs).Error)
	if len(refs) != 2 || refs[0] != "atg:usdt_bep20" || refs[1] != "atg:usdt_trc20" {
		t.Fatal("missing or duplicate USDT alerts", refs)
	}
}
