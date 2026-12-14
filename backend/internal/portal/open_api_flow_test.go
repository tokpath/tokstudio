package portal

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/operations"
)

// Use only issued credentials and the public handlers after setting up one priced route.
func TestPostgresPartnerCustomerFromEmptyStorefrontThroughInference(t *testing.T) {
	f := setupPortal(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"partner-test","object":"chat.completion","created":123,"model":"test-chat","choices":[{"index":0,"message":{"role":"assistant","content":"fixture reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":3,"total_tokens":11}}`)
	}))
	t.Cleanup(upstream.Close)
	model := f.configureExternalCatalog(t, upstream.URL, modelruntime.Chat)
	channel := createPartnerChannel(t, f)
	p := f.a.Installation
	if _, err := f.a.ATG.Supply(t.Context(), nil, p.OperatorID, p.OwnerStaffID, atg.SupplyInput{BuyerID: channel, Currency: "USD", Amount: ledger.MustDecimal("1"), Quantity: ledger.MustDecimal("25"), Reference: "partner-stock"}); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Catalog.SetPoolAuthorization(t.Context(), p.OperatorID, channel, catalog.DefaultModelPoolID, true, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Catalog.SetPoolListing(t.Context(), channel, catalog.DefaultModelPoolID, true, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Exec("UPDATE organization_operator_statuses SET model_usage=true WHERE operator_id=?", channel).Error; err != nil {
		t.Fatal(err)
	}
	f.a.Usage.ResultStore = &modelTaskTestStore{}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	status, issued, _ := f.call(t, "POST", "/v1/operators/"+channel+"/partner-keys", map[string]string{"action": "create", "name": "Integration"}, "")
	if status != http.StatusOK {
		t.Fatalf("issue integration credential: %d, error=%v", status, issued["error"])
	}
	admin := issued["secret"].(string)
	call := openCall(t, f, "")
	rpc := func(method, commandID string, params map[string]any) map[string]any {
		t.Helper()
		return call("POST", "/partner/v1", admin, commandID, map[string]any{"method": method, "params": params}, 200)["result"].(map[string]any)
	}
	create := rpc("customer.create", uuid.NewString(), map[string]any{"external_user_id": "member-7", "email": "member@example.test"})
	customer := create["customer"].(map[string]any)
	if create["created"] != true || customer["email_verified"] != false || customer["email"] != "member@example.test" {
		t.Fatal("contact or verification differs from customer contract")
	}
	id := customer["customer_id"].(string)
	created := rpc("key.create", uuid.NewString(), map[string]any{"customer_id": id, "name": "Primary", "budget": map[string]string{"limit_atg": "6"}})
	key := created["secret"].(string)
	if dir := rpc("model.list", "", map[string]any{}); dir["catalog_status"] != "ready" || len(dir["items"].([]any)) != 1 {
		t.Fatal("a zero customer balance hid the integration catalog")
	}
	rejected := call("POST", "/v1/chat/completions", key, uuid.NewString(), map[string]any{"model": model, "messages": []map[string]string{{"role": "user", "content": "test"}}, "max_tokens": 20}, 409)
	if rejected["error"].(map[string]any)["code"] != "insufficient_asset" {
		t.Fatal("wrong reason for an empty account", rejected["error"])
	}
	credit := map[string]any{"customer_id": id, "transaction_id": "external-credit-1", "amount_atg": "25"}
	first := rpc("wallet.credit", "", credit)
	if first["entry_id"] == nil || rpc("wallet.credit", "", credit)["entry_id"] != first["entry_id"] {
		t.Fatal("credit did not replay the original entry")
	}
	if got := rpc("wallet.getTransaction", "", map[string]any{"transaction_id": credit["transaction_id"]}); got["entry_id"] != first["entry_id"] {
		t.Fatal("transaction lookup did not return the original posting")
	}
	credit["amount_atg"] = "26"
	if got := partnerTestCall(t, f, admin, "wallet.credit", "", credit, 409)["code"]; got != "idempotency_conflict" {
		t.Fatalf("unexpected transaction reuse result %v", got)
	}
	other := rpc("key.create", uuid.NewString(), map[string]any{"customer_id": id, "name": "Secondary", "model_ids": []string{}})["secret"].(string)
	balance := call("GET", "/v1/balance", key, "", nil, 200)
	if balance["account_available_atg"] != "25" || balance["key_available_atg"] != "6" {
		t.Fatalf("unexpected starting balance: %v", balance)
	}
	dir := call("GET", "/v1/models?view=detail", key, "", nil, 200)["data"].([]any)
	if len(dir) != 1 || dir[0].(map[string]any)["id"] != model || len(dir[0].(map[string]any)["capabilities"].([]any)) == 0 {
		t.Fatal("priced chat missing from directory")
	}
	if len(call("GET", "/v1/models?view=detail", other, "", nil, 200)["data"].([]any)) != 0 {
		t.Fatal("empty allowlist exposed models")
	}
	call("POST", "/v1/chat/completions", key, uuid.NewString(), map[string]any{"model": model, "messages": []map[string]string{{"role": "user", "content": "test"}}, "max_tokens": 20}, 200)
	records := call("GET", "/v1/usage", key, "", nil, 200)["items"].([]any)
	if len(records) != 1 {
		t.Fatalf("usage count %d", len(records))
	}
	u := records[0].(map[string]any)
	if u["status"] != "completed" || u["net_charged_atg"] != "0.011" {
		t.Fatalf("unexpected charge: %v", u)
	}
	if len(call("GET", "/v1/usage", other, "", nil, 200)["items"].([]any)) != 0 {
		t.Fatal("another key could read the first key’s usage")
	}
	call("GET", "/v1/usage?customer_id="+id, key, "", nil, 400)
	call("GET", "/v1/balance", admin, "", nil, 401)
	call("POST", "/partner/v1", key, "", map[string]any{"method": "model.list", "params": map[string]any{}}, 401)
	after := rpc("wallet.getBalance", "", map[string]any{"customer_id": id})
	if after["available_atg"] != "24.989" || after["held_atg"] != "0" {
		t.Fatalf("unreconciled external balance: %v", after)
	}
	calls := rpc("usage.list", "", map[string]any{"customer_id": id})["items"].([]any)
	entries := rpc("wallet.listTransactions", "", map[string]any{"customer_id": id})["items"].([]any)
	if len(calls) != 1 || len(entries) != 2 || calls[0].(map[string]any)["model_request_id"] != u["model_request_id"] || entries[0].(map[string]any)["model_request_id"] != u["model_request_id"] {
		t.Fatal("usage and external ledger cannot be reconciled by model request ID")
	}
	stock, err := f.a.ATG.Stock(t.Context(), nil, channel)
	if err != nil || !stock.Available.IsZero() {
		t.Fatal("model calls should still work with zero remaining stock", stock, err)
	}

	// A failure reported solely through Bifrost's BilledUsage is still a
	// failure. Independently check 150 + 50 tokens at 0.001 ATG each.
	var invocations atomic.Int32
	f.a.Usage.Runtime = playgroundRuntimeFunc(func(_ context.Context, a modelruntime.Attempt, r modelruntime.Request, _ modelruntime.Emit) (modelruntime.Result, error) {
		invocations.Add(1)
		status := 502
		return modelruntime.NormalizeBifrostFailure(a, r, modelruntime.Result{}, &schemas.BifrostError{StatusCode: &status, ExtraFields: schemas.BifrostErrorExtraFields{
			BilledUsage: &schemas.BifrostLLMUsage{PromptTokens: 150, CompletionTokens: 50, TotalTokens: 200},
		}})
	})
	operation := uuid.NewString()
	body := map[string]any{"model": model, "messages": []map[string]string{{"role": "user", "content": "interrupt"}}, "max_tokens": 20}
	call("POST", "/v1/chat/completions", key, operation, body, 502)
	usageList := call("GET", "/v1/usage", key, "", nil, 200)["items"].([]any)
	partnerList := rpc("usage.list", "", map[string]any{"customer_id": id})["items"].([]any)
	movements := rpc("wallet.listTransactions", "", map[string]any{"customer_id": id})["items"].([]any)
	if len(usageList) != 2 || len(partnerList) != 2 || len(movements) != 3 {
		t.Fatal("wrong billed failure scope", len(usageList), len(partnerList), len(movements))
	}
	failedID := movements[0].(map[string]any)["model_request_id"]
	for field, list := range map[string][]any{"net_charged_atg": usageList, "charged_atg": partnerList} {
		failed := list[0].(map[string]any)
		if failed["status"] != "failed" || failed[field] != "0.2" || failed["model_request_id"] != failedID {
			t.Fatalf("billed failure was lost: status=%v charge=%v", failed["status"], failed[field])
		}
	}
	wallet := rpc("wallet.getBalance", "", map[string]any{"customer_id": id})
	limits := call("GET", "/v1/balance", key, "", nil, 200)
	if wallet["available_atg"] != "24.789" || wallet["held_atg"] != "0" || limits["key_available_atg"] != "5.789" {
		t.Fatal("billed failure held or charged twice", wallet["available_atg"], wallet["held_atg"], limits["key_available_atg"])
	}
	var ok bool
	if err := f.a.DB.Raw(`SELECT (SELECT count(*) FROM ledger_journals WHERE operator_id=? AND business_key=?)=1
	 AND (SELECT count(*) FROM usage_attempts WHERE request_id=? AND usage->>'origin'='bifrost_billed_usage')=1`,
		channel, "usage:"+failedID.(string), failedID).Row().Scan(&ok); err != nil || !ok || invocations.Load() != 1 {
		t.Fatal("incorrect settled failure evidence", invocations.Load(), err)
	}
	rotated := rpc("key.rotate", uuid.NewString(), map[string]any{"customer_id": id, "key_id": created["key"].(map[string]any)["id"]})
	call("GET", "/v1/usage", key, "", nil, 401)
	history := call("GET", "/v1/usage", rotated["secret"].(string), "", nil, 200)["items"].([]any)
	if len(history) != 2 || history[0].(map[string]any)["model_request_id"] != failedID || history[1].(map[string]any)["model_request_id"] != u["model_request_id"] {
		t.Fatal("rotated key lost history")
	}
	report, err := f.a.Operations.FinancialReport(t.Context(), p.OwnerStaffID, p.OperatorID, time.Now().UTC().Add(-time.Hour), time.Now().UTC().Add(time.Minute), operations.ReportFilter{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range report.Operators {
		if subject.OperatorID == channel && subject.Requests == 2 && subject.Successful == 1 && subject.Errors == 1 && subject.BilledFailures == 1 && subject.ChargedATG.String() == "0.211" {
			t.Log("Bifrost billed failure: HTTP 502, net 0.2, one posting, available 24.789, key 5.789, held 0, 1 success + 1 failed in report")
			return
		}
	}
	t.Fatal("billed failure missing from operator metrics")
}

func openCall(t *testing.T, f *testApp, host string) func(string, string, string, string, any, int) map[string]any {
	t.Helper()
	return func(method, path, secret, commandID string, payload any, want int) map[string]any {
		t.Helper()
		var body io.Reader
		if payload != nil {
			raw, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			body = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, f.server.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			req.Host = host
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if commandID != "" {
			req.Header.Set("Idempotency-Key", commandID)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatalf("%s: %d: %v", path, res.StatusCode, err)
		}
		if res.StatusCode != want {
			t.Fatalf("%s %s: got %d, want %d, error=%v", method, path, res.StatusCode, want, out["error"])
		}
		return out
	}
}

// Replay one workload across the host transition. The identities, external
// wallet, idempotency namespace and request ledger must all stay the same.
func checkPartnerTransition(t *testing.T, f *testApp, channel, customer, admin, key string) {
	t.Helper()
	a, ctx := f.a, t.Context()
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	var submitted atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		submitted.Add(1)
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"same-call","object":"chat.completion","created":123,"model":"test-chat","choices":[{"index":0,"message":{"role":"assistant","content":"fixture"},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":3,"total_tokens":11}}`)
	}))
	defer upstream.Close()
	a.Usage.ResultStore = &modelTaskTestStore{}
	model := f.configureExternalCatalog(t, upstream.URL, modelruntime.Chat)
	rpc := func(host, method string, params map[string]any) map[string]any {
		t.Helper()
		return openCall(t, f, host)("POST", "/partner/v1", admin, "", map[string]any{"method": method, "params": params}, 200)["result"].(map[string]any)
	}
	old, next := a.Config.OfficialHost, a.Config.InternalHost
	checkCatalog := func(host, want string, n int) {
		t.Helper()
		listing := rpc(host, "model.list", map[string]any{})
		rows := listing["items"].([]any)
		if listing["api_origin"] != "https://"+next || listing["catalog_status"] != want || len(rows) != n {
			t.Fatal("catalog status", listing["catalog_status"], len(rows), listing["api_origin"])
		}
		if n == 1 {
			row := rows[0].(map[string]any)
			if row["model_id"] != model || len(row["capabilities"].([]any)) == 0 {
				t.Fatal("no matching priced model")
			}
		}
	}
	service := func(open bool) {
		must(a.DB.Exec("UPDATE organization_operator_statuses SET model_usage=? WHERE operator_id=?", open, channel).Error)
	}
	service(false)
	checkCatalog(old, "business_closed", 0)
	service(true)
	checkCatalog(next, "ready", 0)
	must(a.Catalog.SetPoolAuthorization(ctx, a.Installation.OperatorID, channel, catalog.DefaultModelPoolID, true, 0))
	checkCatalog(old, "ready", 0)
	must(a.Catalog.SetPoolListing(ctx, channel, catalog.DefaultModelPoolID, true, 0))
	callID := uuid.NewString()
	selector := map[string]any{"customer_id": customer}
	var originalEntry, requestID string
	for _, host := range []string{old, next} {
		checkCatalog(host, "ready", 1)
		row := rpc(host, "customer.get", map[string]any{"external_user_id": "legacy-client"})["customer"].(map[string]any)
		if row["customer_id"] != customer {
			t.Fatal("lost external binding")
		}
		if len(rpc(host, "key.list", selector)["items"].([]any)) != 1 {
			t.Fatal("old key missing")
		}
		credit := rpc(host, "wallet.credit", map[string]any{"customer_id": customer, "transaction_id": "compat-credit", "amount_atg": "7"})
		if originalEntry != "" && originalEntry != credit["entry_id"] {
			t.Fatal("duplicate credit across hosts")
		}
		originalEntry = credit["entry_id"].(string)
		if rpc(host, "wallet.getTransaction", map[string]any{"transaction_id": "compat-credit"})["entry_id"] != originalEntry {
			t.Fatal("lookup mismatch")
		}
		rpc(host, "wallet.debit", map[string]any{"customer_id": customer, "transaction_id": "compat-debit", "amount_atg": "2"})
		call := openCall(t, f, host)
		for _, path := range []string{"/v1/models", "/v1/models?view=detail"} {
			models := call("GET", path, key, "", nil, 200)["data"].([]any)
			if len(models) != 1 || models[0].(map[string]any)["id"] != model {
				t.Fatal("wrong customer models")
			}
		}
		call("POST", "/v1/chat/completions", key, callID, map[string]any{"model": model, "messages": []map[string]string{{"role": "user", "content": "test"}}, "max_tokens": 20}, 200)
		userRows := call("GET", "/v1/usage", key, "", nil, 200)["items"].([]any)
		adminRows := rpc(host, "usage.list", selector)["items"].([]any)
		if len(userRows) != 1 || len(adminRows) != 1 {
			t.Fatal("usage mismatch", len(userRows), len(adminRows))
		}
		id := userRows[0].(map[string]any)["model_request_id"].(string)
		if id != adminRows[0].(map[string]any)["model_request_id"] || requestID != "" && id != requestID {
			t.Fatal("historical request identity changed")
		}
		requestID = id
		b := call("GET", "/v1/balance", key, "", nil, 200)
		wallet := rpc(host, "wallet.getBalance", selector)
		if b["account_available_atg"] != "18.989" || b["key_available_atg"] != "18.989" || wallet["available_atg"] != "4.989" || wallet["held_atg"] != "0" || len(rpc(host, "wallet.listTransactions", selector)["items"].([]any)) != 3 {
			t.Fatal("replay or balance mismatch", b["account_available_atg"], b["key_available_atg"], wallet["available_atg"], wallet["held_atg"])
		}
	}
	stock, e := a.ATG.Stock(ctx, nil, channel)
	if e != nil || stock.Available.String() != "81" || submitted.Load() != 1 {
		t.Fatal("supply changed twice or repeated call", e, stock.Available, submitted.Load())
	}
	t.Log("old + new hosts: one identity, credit 7 debit 2, one submission, external 4.989, ordinary 14, stock 81, held 0")
}
