package portal

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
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
	call := func(method, path, secret, commandID string, payload any, want int) map[string]any {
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
	credit := map[string]any{"customer_id": id, "transaction_id": "external-credit-1", "amount_atg": "25"}
	first := rpc("wallet.credit", "", credit)
	if first["entry_id"] == nil || rpc("wallet.credit", "", credit)["entry_id"] != first["entry_id"] {
		t.Fatal("credit did not replay the original entry")
	}
	key := rpc("key.create", uuid.NewString(), map[string]any{"customer_id": id, "name": "Primary", "budget": map[string]string{"limit_atg": "6"}})["secret"].(string)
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

}
