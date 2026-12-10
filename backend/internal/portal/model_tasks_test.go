package portal

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fasthttp/websocket"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/platform/objectstore"
)

type modelTaskTestStore struct{ items sync.Map }

func (s *modelTaskTestStore) Put(_ context.Context, key string, data []byte, _ string, _ time.Time) error {
	s.items.Store(key, bytes.Clone(data))
	return nil
}
func (s *modelTaskTestStore) Get(_ context.Context, key string) ([]byte, error) {
	if data, ok := s.items.Load(key); ok {
		return bytes.Clone(data.([]byte)), nil
	}
	return nil, objectstore.ErrUnavailable
}
func (s *modelTaskTestStore) Delete(_ context.Context, key string) error {
	s.items.Delete(key)
	return nil
}

func (f *testApp) modelTaskClient(t *testing.T, email string) (customer, secret string) {
	t.Helper()
	f.openRegistration(t)
	f.registered(t, email)
	installation := f.a.Installation
	if err := f.a.DB.Exec("UPDATE organization_operator_statuses SET model_usage=true WHERE operator_id=?", installation.OperatorID).Error; err != nil {
		t.Fatal(err)
	}
	f.login(t, "customer", email, "customer-password-test")
	status, view, _ := f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, view)
	customer = view["customer"].(map[string]any)["id"].(string)
	if _, err := f.a.Ledger.IssueGrant(t.Context(), nil, ledger.GrantInput{
		OperatorID: installation.OperatorID, CustomerID: customer, OrderID: uuid.NewString(), BusinessKey: uuid.NewString(),
		ActorID: installation.OwnerStaffID, Reason: "Synthetic inference test", EffectiveAt: time.Now().Add(-time.Minute),
		Sources: []ledger.GrantSource{{Kind: "manual_gift", Amount: ledger.FromInt64(100)}},
	}); err != nil {
		t.Fatal(err)
	}
	status, key, _ := f.call(t, "POST", "/v1/me/keys", map[string]any{"name": "Fixture key", "budget": map[string]string{"period": "lifetime"}}, "")
	mustOK(t, status, key)
	if f.a.Usage.ResultStore == nil {
		f.a.Usage.ResultStore = &modelTaskTestStore{}
	}
	return customer, key["secret"].(string)
}

func TestPostgresHTTPDisconnectSettlesAdmittedCall(t *testing.T) {
	dispatched := make(chan struct{})
	finishProvider := make(chan struct{})
	notifyDispatch := sync.OnceFunc(func() { close(dispatched) })
	release := sync.OnceFunc(func() { close(finishProvider) })
	defer release()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		notifyDispatch()
		select {
		case <-r.Context().Done():
			return
		case <-finishProvider:
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"fixture","object":"chat.completion","created":123,"model":"test-chat","choices":[{"index":0,"message":{"role":"assistant","content":"completed after disconnect"},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":3,"total_tokens":11}}`)
	}))
	t.Cleanup(upstream.Close)

	f := setupPortal(t)
	model := f.configureExternalCatalog(t, upstream.URL, modelruntime.Chat)
	customer, secret := f.modelTaskClient(t, "http-disconnect@model-task.test")
	deadline, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	client, disconnect := context.WithCancel(deadline)
	defer disconnect()
	go func() {
		select {
		case <-dispatched:
			disconnect()
		case <-deadline.Done():
		}
	}()

	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"finish this request"}],"max_tokens":20}`, model)
	req, err := http.NewRequestWithContext(client, "POST", f.server.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "http-disconnect")
	res, err := http.DefaultClient.Do(req)
	if res != nil {
		res.Body.Close()
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected the client to leave an admitted call: %v", err)
	}
	release()

	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		rows, err := f.a.Usage.ListRequests(deadline, customer, 2, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) == 1 && rows[0].Status == "completed" {
			if rows[0].ChargedATG.String() != "0.011" {
				t.Fatalf("unexpected charge after disconnect: %s", rows[0].ChargedATG)
			}
			return
		}
		select {
		case <-deadline.Done():
			t.Fatalf("admitted request did not settle after disconnect: %+v", rows)
		case <-ticker.C:
		}
	}
}

func TestPostgresResponsesWebSocketSettlesAndReplaysTurns(t *testing.T) {
	var calls atomic.Int64
	thirdDispatched := make(chan struct{})
	finishThird := make(chan struct{})
	resumeThird := sync.OnceFunc(func() { close(finishThird) })
	defer resumeThird()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		var body map[string]json.RawMessage
		if r.URL.Path != "/v1/responses" || json.NewDecoder(r.Body).Decode(&body) != nil ||
			string(body["stream"]) != "true" || string(body["store"]) != "false" || body["previous_response_id"] != nil {
			t.Error("wrong upstream Responses request")
		}
		input := string(body["input"])
		if !strings.Contains(input, "first prompt") || call == 2 && (!strings.Contains(input, "upstream reply") || !strings.Contains(input, "next prompt")) {
			t.Error("continuation lost the prior input or output", input)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: "+`{"type":"response.created","response":{"object":"response","id":"response-%d","created_at":123,"model":"test-chat","status":"in_progress","output":[]}}`+"\n\n", call)
		if call == 3 {
			close(thirdDispatched)
			select {
			case <-r.Context().Done():
				return
			case <-finishThird:
			}
		}
		fmt.Fprint(w, "data: "+`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"upstream reply"}`+"\n\n")
		fmt.Fprintf(w, "data: "+`{"type":"response.completed","response":{"object":"response","id":"response-%d","created_at":123,"model":"test-chat","status":"completed","output":[{"id":"msg_test","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"upstream reply","annotations":[]}]}],"usage":{"input_tokens":8,"output_tokens":3,"total_tokens":11,"input_tokens_details":{"cached_tokens":2}}}}`+"\n\n", call)
	}))
	t.Cleanup(upstream.Close)

	f := setupPortal(t)
	model := f.configureExternalCatalog(t, upstream.URL, modelruntime.Responses)
	customer, secret := f.modelTaskClient(t, "socket@model-task.test")
	dial := func() *websocket.Conn {
		t.Helper()
		socket, response, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(f.server.URL, "http")+"/v1/responses",
			http.Header{"Authorization": {"Bearer " + secret}})
		if err != nil {
			t.Fatal("could not upgrade Responses connection", response, err)
		}
		t.Cleanup(func() { _ = socket.Close() })
		return socket
	}
	type event struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
		Response  struct {
			ID    string `json:"id"`
			Model string `json:"model"`
		} `json:"response"`
		Error struct{ Code string } `json:"error"`
	}
	run := func(socket *websocket.Conn, fields map[string]string) event {
		t.Helper()
		if err := socket.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if err := socket.WriteJSON(fields); err != nil {
			t.Fatal(err)
		}
		for range 16 {
			var got event
			if err := socket.ReadJSON(&got); err != nil {
				t.Fatal(err)
			}
			if got.Type == "response.completed" || got.Type == "error" {
				return got
			}
		}
		t.Fatal("missing terminal WebSocket event")
		return event{}
	}

	socket := dial()
	first := run(socket, map[string]string{"type": "response.create", "model": model, "input": "first prompt", "event_id": "turn-1"})
	secondInput := map[string]string{"type": "response.create", "model": model, "input": "next prompt",
		"previous_response_id": first.Response.ID, "event_id": "turn-2"}
	second := run(socket, secondInput)
	if first.Type != "response.completed" || second.Type != "response.completed" || first.RequestID == second.RequestID ||
		first.Response.Model != model || second.Response.Model != model {
		t.Fatalf("did not receive two public Responses events %+v %+v", first, second)
	}
	_ = socket.Close()
	reconnected := dial()
	replayed := run(reconnected, secondInput)
	if replayed != second || calls.Load() != 2 {
		t.Fatalf("reconnecting resubmitted or changed the previous request %+v, calls=%d", replayed, calls.Load())
	}
	secondInput["input"] = "different content"
	if conflict := run(reconnected, secondInput); conflict.Error.Code != "idempotency_conflict" || calls.Load() != 2 {
		t.Fatalf("the original key accepted a different turn %+v", conflict)
	}
	for _, id := range []string{first.RequestID, second.RequestID} {
		bill, err := f.a.Usage.GetRequest(t.Context(), customer, id)
		if err != nil || bill.Status != "completed" || bill.ChargedATG.String() != "0.011" {
			t.Fatalf("did not settle verified token usage %+v %v", bill, err)
		}
	}

	thirdInput := map[string]string{"type": "response.create", "model": model, "input": "first prompt for a disconnected turn", "event_id": "turn-3"}
	if err := reconnected.WriteJSON(thirdInput); err != nil {
		t.Fatal(err)
	}
	select {
	case <-thirdDispatched:
	case <-time.After(10 * time.Second):
		t.Fatal("original turn did not reach the supplier")
	}
	requests, err := f.a.Usage.ListRequests(t.Context(), customer, 1, nil)
	if err != nil || len(requests) != 1 || requests[0].Status != "executing" {
		t.Fatalf("missing admitted turn before disconnect: %+v %v", requests, err)
	}
	thirdRequestID := requests[0].ID
	_ = reconnected.Close()
	resumeThird()

	replaySocket := dial()
	deadline := time.Now().Add(10 * time.Second)
	for {
		replay := run(replaySocket, thirdInput)
		if replay.Type == "response.completed" {
			if replay.RequestID != thirdRequestID || calls.Load() != 3 {
				t.Fatalf("disconnected turn was regenerated: %+v calls=%d", replay, calls.Load())
			}
			return
		}
		if replay.Error.Code != "in_progress" || time.Now().After(deadline) {
			t.Fatalf("disconnected turn did not complete: %+v", replay)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestPostgresImageBatchAPIProvidesPrivateItemsAndArchive(t *testing.T) {
	var pngBytes bytes.Buffer
	if err := png.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/images/generations" {
			t.Error("image batch used the wrong inference path")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"created":123,"data":[{"b64_json":%q}]}`, base64.StdEncoding.EncodeToString(pngBytes.Bytes()))
	}))
	t.Cleanup(upstream.Close)
	f := setupPortal(t)
	model := f.configureExternalCatalog(t, upstream.URL, modelruntime.Image)
	customer, secret := f.modelTaskClient(t, "batch@model-task.test")
	f.a.ModelPricing = nil
	workerCtx, stopWorker := context.WithTimeout(t.Context(), 20*time.Second)
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		f.a.RunWorker(workerCtx, 4, func(task string, err error) { t.Log(task, err) })
	}()
	defer func() { stopWorker(); <-workerDone }()
	waitFor := func(name string, condition func() bool) {
		t.Helper()
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for !condition() {
			select {
			case <-workerCtx.Done():
				t.Fatalf("worker did not %s before the fallback", name)
			case <-ticker.C:
			}
		}
	}
	waitFor("reach readiness", func() bool {
		if f.a.workerHeartbeat.Load() == 0 || f.a.workerRenewalHeartbeat.Load() == 0 {
			return false
		}
		var listening bool
		if err := f.a.DB.WithContext(workerCtx).Raw(`SELECT EXISTS (SELECT 1 FROM pg_stat_activity
 WHERE query='LISTEN "tokenhub_worker_'||md5(current_schema())||'"' AND wait_event='ClientRead')`).Row().Scan(&listening); err != nil {
			t.Fatal(err)
		}
		return listening
	})
	// Allow the listener's initial discovery to finish before admitting work.
	time.Sleep(2 * workerDiscoverySpacing)
	call := func(method, path string, input any) (int, http.Header, []byte) {
		t.Helper()
		body, _ := json.Marshal(input)
		req, err := http.NewRequestWithContext(t.Context(), method, f.server.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "fixture-image-batch")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, res.Header, b
	}
	batchBody := map[string]any{"model": model, "items": []map[string]string{{"custom_id": "first", "prompt": "draw a square"}}}
	status, headers, raw := call("POST", "/v1/images/batches", batchBody)
	path := headers.Get("Location")
	if status != http.StatusAccepted || !strings.HasPrefix(path, "/v1/images/batches/") || !bytes.Contains(raw, []byte(`"delivered_at"`)) {
		t.Fatalf("batch failed to accept %d %s", status, raw)
	}
	if f.a.ObjectStore != nil {
		capture := waitDiagnosticCapture(t, f.a, headers.Get("X-Request-ID"), 0, http.StatusAccepted, "admitted")
		if capture.BatchID != strings.TrimPrefix(path, "/v1/images/batches/") || capture.UsageRequestID != "" || capture.CustomerID != customer {
			t.Fatalf("the diagnostic capture did not link the original image batch: %+v", capture)
		}
	}
	if status, _, _ := call("POST", path+"/cancel", nil); status != http.StatusNotFound {
		t.Fatalf("image batch still exposes cancellation: %d", status)
	}
	_, _, raw = call("GET", path+"/items", nil)
	var items struct {
		Data []struct {
			RequestID string `json:"request_id"`
		}
	}
	if json.Unmarshal(raw, &items) != nil || len(items.Data) != 1 || items.Data[0].RequestID == "" || bytes.Contains(raw, []byte(`"cancel_requested"`)) {
		t.Fatalf("batch lacks an original usage request %s", raw)
	}
	if status, _, _ := call("DELETE", "/v1/videos/"+items.Data[0].RequestID, nil); status != http.StatusNotFound {
		t.Fatalf("video resource still exposes cancellation: %d", status)
	}
	if status, _, _ := f.call(t, "POST", "/v1/me/requests/"+items.Data[0].RequestID+"/cancel", nil, ""); status != http.StatusNotFound {
		t.Fatalf("customer resource still exposes cancellation: %d", status)
	}
	waitFor("complete the image task", func() bool {
		request, err := f.a.Usage.GetRequest(workerCtx, customer, items.Data[0].RequestID)
		if err != nil {
			t.Fatal(err)
		}
		return request.Status == "completed"
	})
	status, _, raw = call("GET", path, nil)
	if status != http.StatusOK || !bytes.Contains(raw, []byte(`"charged_atg":"0.25"`)) {
		t.Fatalf("batch did not show actual settlement %d %s", status, raw)
	}
	status, headers, raw = call("GET", path+"/items/first/content", nil)
	if status != http.StatusOK || headers.Get("Content-Type") != "image/png" || !bytes.Equal(raw, pngBytes.Bytes()) {
		t.Fatal("batch did not return the original image")
	}
	status, _, raw = call("GET", path+"/download", nil)
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if status != http.StatusOK || err != nil || len(archive.File) != 2 ||
		archive.File[0].Name != "01-first/1.png" || archive.File[1].Name != "manifest.json" {
		t.Fatalf("wrong image batch archive %d %v", status, err)
	}
}
