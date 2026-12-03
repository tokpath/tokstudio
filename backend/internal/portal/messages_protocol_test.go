package portal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

func TestPostgresMessagesExampleOnChatOnlyModel(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		var body map[string]any
		if req.URL.Path != "/v1/chat/completions" || json.NewDecoder(req.Body).Decode(&body) != nil || body["model"] != "test-chat" {
			t.Errorf("unexpected supplier request %s %v", req.URL.Path, body)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"chat","object":"chat.completion","model":"test-chat","choices":[{"index":0,"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)
	}))
	defer upstream.Close()
	f := setupPortal(t)
	model := f.configureExternalCatalog(t, upstream.URL)
	_, secret := f.modelTaskClient(t, "native-messages@example.test")
	idempotency := uuid.NewString()
	var firstID string
	for range 2 {
		payload := fmt.Sprintf(`{"model":%q,"max_tokens":1024,"messages":[{"role":"user","content":"Hello"}]}`, model)
		req, err := http.NewRequest(http.MethodPost, f.server.URL+"/v1/messages", strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("x-api-key", secret)
		req.Header.Set("anthropic-version", "2023-06-01")
		req.Header.Set("Idempotency-Key", idempotency)
		resp, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var message map[string]any
		err = json.NewDecoder(resp.Body).Decode(&message)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK || message["model"] != model || message["type"] != "message" {
			t.Fatalf("unexpected Messages response %d %v %v", resp.StatusCode, message, err)
		}
		id := resp.Header.Get("X-TokenHub-Request-ID")
		if id == "" || (firstID != "" && id != firstID) {
			t.Fatalf("inconsistent request IDs %q and %q", firstID, id)
		}
		firstID = id
	}
	var record usage.Request
	if err := f.a.DB.First(&record, "id=?", firstID).Error; err != nil ||
		record.Operation != modelruntime.Chat || record.ChargedATG.IsZero() || calls.Load() != 1 {
		t.Fatalf("operation %s charged %s calls %d error %v", record.Operation, record.ChargedATG, calls.Load(), err)
	}
}
