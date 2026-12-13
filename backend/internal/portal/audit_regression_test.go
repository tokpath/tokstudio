package portal

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

func TestPostgresSuccessfulStreamReturnsBilledRequestNumber(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"id\":\"synthetic-stream\",\"object\":\"chat.completion.chunk\",\"model\":\"test-chat\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"test\"}}]}\n\n")
		w.(http.Flusher).Flush()
		fmt.Fprint(w, "data: {\"id\":\"synthetic-stream\",\"object\":\"chat.completion.chunk\",\"model\":\"test-chat\",\"choices\":[],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":1,\"total_tokens\":3}}\n\ndata: [DONE]\n\n")
	}))
	t.Cleanup(upstream.Close)
	f := setupPortal(t)
	ctx := t.Context()
	op, owner := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	f.openRegistration(t)
	const email = "stream-header@audit.test"
	f.registered(t, email)
	model := f.configureExternalCatalog(t, upstream.URL)
	var existing struct{ Definition json.RawMessage }
	if err := f.a.DB.Table("tokenhub_upstreams").Where("public_model_id=?", model).Take(&existing).Error; err != nil {
		t.Fatal(err)
	}
	var route catalog.UpstreamModel
	if err := json.Unmarshal(existing.Definition, &route); err != nil {
		t.Fatal(err)
	}
	route.Capabilities = append(route.Capabilities, modelruntime.Capability{Operation: modelruntime.Chat, Streaming: true})
	if err := f.a.Catalog.SaveUpstream(ctx, op, route, route.Version); err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Exec("UPDATE organization_operator_statuses SET model_usage=true WHERE operator_id=?", op).Error; err != nil {
		t.Fatal(err)
	}
	f.login(t, "customer", email, "customer-password-test")
	status, view, _ := f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, view)
	customer := view["customer"].(map[string]any)["id"].(string)
	now := time.Now().UTC()
	if _, err := f.a.Ledger.IssueGrant(ctx, nil, ledger.GrantInput{OperatorID: op, CustomerID: customer, OrderID: uuid.NewString(), BusinessKey: uuid.NewString(), ActorID: owner, Reason: "synthetic audit", Sources: []ledger.GrantSource{{Kind: "manual_gift", Amount: ledger.FromInt64(1000)}}, EffectiveAt: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	status, key, _ := f.call(t, "POST", "/v1/me/keys", map[string]any{"name": "Streaming audit", "budget": map[string]string{"period": "lifetime"}}, "")
	mustOK(t, status, key)
	body, _ := json.Marshal(map[string]any{"model": model, "stream": true, "messages": []map[string]string{{"role": "user", "content": "Isolated test"}}, "max_completion_tokens": 20})
	req, err := http.NewRequestWithContext(ctx, "POST", f.server.URL+"/v1/chat/completions", strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key["secret"].(string))
	req.Header.Set("Idempotency-Key", uuid.NewString())
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var stream strings.Builder
	if _, err = io.Copy(&stream, response.Body); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 || !strings.Contains(response.Header.Get("Content-Type"), "text/event-stream") || !strings.Contains(stream.String(), "[DONE]") || strings.Contains(stream.String(), "request_interrupted") {
		t.Fatal("stream did not complete", response.StatusCode, response.Header.Get("Content-Type"), stream.String())
	}
	status, res, _ := f.call(t, "GET", "/v1/me/requests", nil, "")
	mustOK(t, status, res)
	items := res["items"].([]any)
	if len(items) != 1 || response.Header.Get("X-TokenHub-Request-ID") != items[0].(map[string]any)["id"] {
		t.Fatal("stream header did not identify the billed request")
	}
	replay, err := http.NewRequestWithContext(ctx, "POST", req.URL.String(), strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	replay.Header = req.Header.Clone()
	replayed, err := http.DefaultClient.Do(replay)
	if err != nil {
		t.Fatal(err)
	}
	defer replayed.Body.Close()
	var failed struct {
		Error struct {
			RequestID string `json:"request_id"`
		}
	}
	if err = json.NewDecoder(replayed.Body).Decode(&failed); err != nil {
		t.Fatal(err)
	}
	requestID := response.Header.Get("X-TokenHub-Request-ID")
	if replayed.StatusCode != http.StatusGone || replayed.Header.Get("X-TokenHub-Request-Status") != "completed" ||
		replayed.Header.Get("X-TokenHub-Request-ID") != requestID || failed.Error.RequestID != requestID {
		t.Fatalf("stream replay lost original receipt: %d, %v", replayed.StatusCode, failed)
	}
}

func TestPostgresPricingSearchReadsOnlyMatchingModelPrices(t *testing.T) {
	f := setupPortal(t)
	op := f.a.Installation.OperatorID
	const models = 12
	modelIDs := make(map[string]bool, models)
	var wanted string
	for i := 0; i < models; i++ {
		model := f.configureExternalCatalog(t, f.server.URL)
		modelIDs[model] = true
		if i == 0 {
			wanted = model
		}
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	var reads, unrelatedReads atomic.Int32
	if err := f.a.DB.Callback().Row().After("gorm:row").Register("test:pricing-query", func(tx *gorm.DB) {
		sql := tx.Statement.SQL.String()
		if !strings.Contains(sql, "tokenhub_model_price_versions") || strings.Contains(sql, "pool_revision") || strings.Contains(sql, "SELECT pool.id AS pool_id") {
			return
		}
		reads.Add(1)
		boundToMatch := false
		for _, variable := range tx.Statement.Vars {
			model, ok := variable.(string)
			if ok && modelIDs[model] {
				if model != wanted {
					unrelatedReads.Add(1)
					return
				}
				boundToMatch = true
			}
		}
		if !boundToMatch {
			unrelatedReads.Add(1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	path := "/v1/operators/" + op + "/pricing?q=" + wanted
	status, summary, _ := f.call(t, "GET", path+"&summary_only=true", nil, "")
	mustOK(t, status, summary)
	if len(summary["pricing_pools"].([]any)) != 1 || len(summary["items"].([]any)) != 0 || reads.Load() != 0 {
		t.Fatal("pool search loaded model prices", summary, reads.Load())
	}
	status, listing, _ := f.call(t, "GET", path+"&pool_id="+catalog.DefaultModelPoolID, nil, "")
	mustOK(t, status, listing)
	if rows := listing["items"].([]any); len(rows) != 1 || rows[0].(map[string]any)["id"] != wanted || reads.Load() != 0 {
		t.Fatal("pool model search loaded price details or returned the wrong model", rows, reads.Load())
	}
	status, result, _ := f.call(t, "GET", path, nil, "")
	mustOK(t, status, result)
	rows := result["items"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["id"] != wanted || reads.Load() != 2 || unrelatedReads.Load() != 0 {
		t.Fatal("expected only the matched model's effective price and editable price book", rows, reads.Load(), unrelatedReads.Load())
	}
	status, page, _ := f.call(t, "GET", "/v1/operators/"+op+"/pricing?pool_id="+catalog.DefaultModelPoolID+"&price_summary=true", nil, "")
	mustOK(t, status, page)
	if rows := page["items"].([]any); len(rows) != models || reads.Load() != 3 {
		t.Fatalf("one page of %d summaries took %d model-price queries; returned %d models", models, reads.Load()-2, len(rows))
	}
	for _, row := range page["items"].([]any) {
		values := row.(map[string]any)["values"].(map[string]any)
		summary := values["price_summary"].(map[string]any)
		if summary["status"] != "override" || len(summary["components"].([]any)) != 3 || values["price_books"] != nil {
			t.Fatal("pool page did not return a compact effective price", values)
		}
	}
}
