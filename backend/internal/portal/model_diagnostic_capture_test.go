package portal

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/fasthttp/websocket"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

func waitDiagnosticCapture(t *testing.T, a *Application, httpID string, turn, status int, phase string) modelDiagnostic {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		var row modelDiagnostic
		query := a.DB.WithContext(ctx).Table("portal_model_request_diagnostics").
			Where("http_request_id=? AND turn=? AND status=?", httpID, turn, status)
		if phase != "" {
			query = query.Where("phase=?", phase)
		}
		if err := query.Take(&row).Error; err == nil {
			return row
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatal(err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatalf("missing capture for HTTP request %s turn %d status %d phase %s", httpID, turn, status, phase)
		}
	}
}

func capturedModelPayload(t *testing.T, a *Application, row modelDiagnostic) string {
	t.Helper()
	if row.PayloadState != "stored" {
		t.Fatalf("unexpected payload state %q", row.PayloadState)
	}
	data, err := a.ObjectStore.Get(t.Context(), diagnosticObjectKey(row.ID))
	if err != nil {
		t.Fatal(err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	payload, err := io.ReadAll(reader)
	if err != nil || !json.Valid(payload) {
		t.Fatalf("invalid persisted diagnostic JSON: %v", err)
	}
	return string(payload)
}

func TestPostgresModelDiagnosticCaptureTracksAdmissionAndDisconnect(t *testing.T) {
	f := setupPortal(t)
	if f.a.ObjectStore == nil {
		t.Skip("configured object storage is required")
	}
	model := f.configureExternalCatalog(t, "http://127.0.0.1:19001", modelruntime.Chat)
	customer, secret := f.modelTaskClient(t, "request-diagnostics@model-task.test")
	dispatched, finish := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(finish) })
	defer release()
	f.a.Usage.Runtime = playgroundRuntimeFunc(func(ctx context.Context, attempt modelruntime.Attempt, _ modelruntime.Request, _ modelruntime.Emit) (modelruntime.Result, error) {
		close(dispatched)
		select {
		case <-finish:
			return modelruntime.Result{AttemptID: attempt.ID, State: "completed", Usage: playgroundTestUsage(),
				Output: json.RawMessage(`{"choices":[{"message":{"content":"fixture response"}}]}`)}, nil
		case <-ctx.Done():
			return modelruntime.Result{}, ctx.Err()
		}
	})
	requestID := uuid.NewString()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	body := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"fixture input"}],"tools":[{"type":"function","function":{"name":"test","parameters":{"type":"object","properties":{},"required":[]}}}]}`, model)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.server.URL+"/v1/chat/completions", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Request-ID", requestID)
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("CF-Ray", "0123456789abcdef-SIN")
	done := make(chan error, 1)
	go func() {
		response, err := f.client.Do(req)
		if response != nil {
			response.Body.Close()
		}
		done <- err
	}()
	select {
	case <-dispatched:
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach the local test runtime")
	}
	admitted := waitDiagnosticCapture(t, f.a, requestID, 0, 0, "admitted")
	if admitted.CustomerID != customer || admitted.UsageRequestID == "" || admitted.KeyID == "" || admitted.CFRay != "" {
		t.Fatalf("unexpected admission association: %+v", admitted)
	}
	if payload := capturedModelPayload(t, f.a, admitted); payload != body || strings.Contains(payload, secret) {
		t.Fatal("the original tool shape was not preserved or an authorization value was retained")
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("client did not disconnect: %v", err)
	}
	release()
	disconnected := waitDiagnosticCapture(t, f.a, requestID, 0, 0, "disconnected")
	if disconnected.ID != admitted.ID || disconnected.UsageRequestID != admitted.UsageRequestID {
		t.Fatalf("the disconnected execution lost its admission reference: %+v", disconnected)
	}
}

func TestPostgresModelDiagnosticCaptureRetainsAuthenticatedRejections(t *testing.T) {
	f := setupPortal(t)
	if f.a.ObjectStore == nil {
		t.Skip("configured object storage is required")
	}
	customer, secret := f.modelTaskClient(t, "rejected-diagnostics@model-task.test")
	const confidential = "do-not-retain-this-api-secret"
	var upload bytes.Buffer
	form := multipart.NewWriter(&upload)
	part, err := form.CreateFormFile("file", "private-recording.wav")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, "private attachment fixture"); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path, auth, contentType, body, marker string
	}{
		{"before admission", "/v1/chat/completions", "Authorization", "application/json",
			`{"authorization":"Bearer ` + confidential + `","tools":[{"function":{"parameters":{"required":[]}}}]}`, `"required":[]`},
		{"messages protocol", "/v1/messages", "X-Api-Key", "application/json", `{"messages":[]}`, `"messages":[]`},
		{"gemini protocol", "/v1beta/models/fixture/model:streamGenerateContent?alt=sse", "X-Goog-Api-Key", "application/json", `{"tools":[]}`, `"alt":"sse"`},
		{"speech protocol", "/v1/text-to-speech/example_voice?output_format=mp3_44100_128", "Xi-Api-Key", "application/json", `{"text":"hello"}`, `"voice_id":"example_voice"`},
		{"batch rejects before pricing", "/v1/images/batches", "Authorization", "application/json", `{"items":[]}`, `"items":[]`},
		{"multipart strips the attachment", "/v1/audio/transcriptions", "Authorization", form.FormDataContentType(), upload.String(), `"kind":"upload"`},
		{"malformed JSON", "/v1/chat/completions", "Authorization", "application/json", "{", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := uuid.NewString()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.server.URL+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			token := secret
			if tc.auth == "Authorization" {
				token = "Bearer " + token
			}
			req.Header.Set(tc.auth, token)
			req.Header.Set("Content-Type", tc.contentType)
			req.Header.Set("X-Request-ID", id)
			resp, err := f.client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("expected a request rejection, got %d", resp.StatusCode)
			}
			row := waitDiagnosticCapture(t, f.a, id, 0, http.StatusBadRequest, "decode")
			if row.CustomerID != customer || row.UsageRequestID != "" || row.BatchID != "" || strings.Contains(row.Route, "?") {
				t.Fatalf("unexpected rejected request association: %+v", row)
			}
			if tc.marker == "" {
				if row.PayloadState != "metadata_only" {
					t.Fatalf("malformed JSON retained a payload: %+v", row)
				}
				return
			}
			payload := capturedModelPayload(t, f.a, row)
			if !strings.Contains(payload, tc.marker) || strings.Contains(payload, secret) || strings.Contains(payload, confidential) ||
				strings.Contains(payload, "private-recording.wav") || strings.Contains(payload, "private attachment fixture") {
				t.Fatal("the request was not captured with the expected redaction and protocol information")
			}
		})
	}
}

func TestPostgresModelDiagnosticCaptureSeparatesWebSocketTurns(t *testing.T) {
	f := setupPortal(t)
	if f.a.ObjectStore == nil {
		t.Skip("configured object storage is required")
	}
	customer, secret := f.modelTaskClient(t, "socket-diagnostics@model-task.test")
	id := uuid.NewString()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(f.server.URL, "http")+"/v1/responses", http.Header{
		"Authorization": {"Bearer " + secret},
		"X-Request-Id":  {id},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"type":"response.create","model":"fixture","generate":false,"input":"warm up"}`)
	for _, message := range [][]byte{[]byte("{"), body} {
		if err := conn.WriteMessage(websocket.TextMessage, message); err != nil {
			t.Fatal(err)
		}
		for {
			var result struct{ Type string }
			if err := conn.ReadJSON(&result); err != nil {
				t.Fatal(err)
			}
			if result.Type == "error" || result.Type == "response.completed" {
				break
			}
		}
	}
	failed := waitDiagnosticCapture(t, f.a, id, 1, http.StatusBadRequest, "decode")
	warmed := waitDiagnosticCapture(t, f.a, id, 2, http.StatusOK, "decode")
	if failed.ID == warmed.ID || failed.PayloadState != "metadata_only" || warmed.CustomerID != customer ||
		warmed.UsageRequestID != "" || capturedModelPayload(t, f.a, warmed) != string(body) {
		t.Fatalf("unexpected turn captures: rejected %+v warmup %+v", failed, warmed)
	}
}
