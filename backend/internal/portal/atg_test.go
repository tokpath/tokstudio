package portal

import (
	"github.com/google/uuid"
	"strings"
	"testing"
)

func TestATGStorefrontSaleOverHTTP(t *testing.T) {
	f := setupPortal(t)
	a := f.a
	ctx := t.Context()
	if err := InstallRetail(ctx, a.DB, a.Installation); err != nil {
		t.Fatal(err)
	}
	if err := a.DB.Table("atg_cutover").Where("id='retail'").Take(&a.Retail).Error; err != nil {
		t.Fatal(err)
	}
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
	req := map[string]string{"buyer_id": a.Retail.OperatorID, "reference": "receipt-1", "amount": "500", "currency": "CNY", "quantity": "9000"}
	request("POST", platform+"supplies", req, "")
	request("POST", platform+"supplies", req, "")
	request("POST", store+"settings", map[string]any{"instructions": "Transfer 9 USD to test bank", "currencies": []string{"USD"}, "tiers": []any{map[string]string{"after_atg": "500", "rate": "0.8"}}}, "")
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
	receipt := map[string]any{"order_id": order["id"], "currency": "USD", "amount": "9", "reference": "paid-1"}
	request("POST", store+"receive", receipt, "")
	request("POST", store+"receive", receipt, "")
	if out := request("GET", store+"orders?status=completed&customer=buyer@example.test", nil, ""); len(out["items"].([]any)) != 1 {
		t.Fatal(out)
	}
	if st := inventory(); st["held"] != "0" || st["available"] != "7998" {
		t.Fatal(st)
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
}
