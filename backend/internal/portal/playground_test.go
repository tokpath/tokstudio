package portal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

type playgroundRuntimeFunc func(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error)

func (f playgroundRuntimeFunc) Execute(ctx context.Context, a modelruntime.Attempt, r modelruntime.Request, emit modelruntime.Emit) (modelruntime.Result, error) {
	return f(ctx, a, r, emit)
}

func playgroundTestUsage() modelruntime.Usage {
	return modelruntime.Usage{Reliable: true, Source: "provider_usage", Measurements: []modelruntime.Measurement{
		{Component: "input", Unit: "token", Quantity: "10"},
		{Component: "output", Unit: "token", Quantity: "5"},
		{Component: "cache", Unit: "token", Quantity: "0"},
	}}
}

func mustPlaygroundError(t *testing.T, status int, body map[string]any, wantStatus int, code string) {
	t.Helper()
	failure, _ := body["error"].(map[string]any)
	if status != wantStatus || failure["code"] != code || body["request_id"] != nil {
		t.Fatalf("wanted unadmitted %d %s, got %d %v", wantStatus, code, status, body)
	}
}

func TestPostgresPlaygroundSharesSelectedKeyAndRecoversSlowRequest(t *testing.T) {
	f := setupPortal(t)
	f.client.Timeout = 10 * time.Second
	model := f.configureExternalCatalog(t, "http://127.0.0.1:19001")
	customer, secret := f.modelTaskClient(t, "playground@model-task.test")
	ctx := t.Context()
	brand := f.a.Installation.BrandID
	selected, err := f.a.Usage.AuthenticateKey(ctx, brand, secret)
	if err != nil {
		t.Fatal(err)
	}
	keyID := selected.ID
	configureKey := func(models []string, budget *ledger.Decimal, rpm, concurrency *int64) {
		t.Helper()
		updated, err := f.a.Usage.UpdateKey(ctx, customer, selected.ID, selected.Version, usage.KeyInput{Name: selected.Name, Period: ledger.Lifetime, Timezone: "UTC", ModelIDs: models, BudgetLimit: budget, RateLimitRPM: rpm, ConcurrencyLimit: concurrency})
		if err != nil {
			t.Fatal(err)
		}
		selected = updated
	}

	const postPath = "/v1/me/playground"
	const prompt = "private playground test prompt"
	input := map[string]any{"model": model, "capability": "chat", "input": prompt, "parameters": map[string]int{"max_tokens": 16}}
	idempotency := uuid.NewString()
	lookup := postPath + "/request?key_id=" + selected.ID + "&idempotency_key=" + idempotency
	var calls atomic.Int64
	started := make(chan struct{})
	release := make(chan struct{})
	var released sync.Once
	defer released.Do(func() { close(release) })
	f.a.Usage.Runtime = playgroundRuntimeFunc(func(ctx context.Context, _ modelruntime.Attempt, r modelruntime.Request, _ modelruntime.Emit) (modelruntime.Result, error) {
		if strings.Contains(string(r.Input), keyID) || strings.Contains(string(r.Input), secret) || strings.Contains(string(r.Input), "key_id") {
			t.Error("selected key data leaked to the runtime")
		}
		if calls.Add(1) == 1 {
			close(started)
			select {
			case <-release:
			case <-ctx.Done():
				return modelruntime.Result{State: "outcome_unknown"}, ctx.Err()
			}
		}
		return modelruntime.Result{State: "completed", Usage: playgroundTestUsage(), ContentType: "application/json", Output: json.RawMessage(`{"choices":[{"message":{"content":"retained output"}}]}`)}, nil
	})
	f.a.Usage.ResultStore = &modelTaskTestStore{}

	status, receipt, _ := f.call(t, "POST", postPath, input, idempotency)
	mustPlaygroundError(t, status, receipt, http.StatusBadRequest, "playground_key_required")
	input["key_id"] = selected.ID
	one := int64(1)
	configureKey([]string{"another-model"}, nil, nil, &one)
	status, receipt, _ = f.call(t, "POST", postPath, input, idempotency)
	mustPlaygroundError(t, status, receipt, http.StatusForbidden, "playground_model_not_allowed")
	status, receipt, _ = f.call(t, "GET", lookup, nil, "")
	mustPlaygroundError(t, status, receipt, http.StatusNotFound, "not_found")
	configureKey([]string{model}, nil, nil, &one)

	status, receipt, headers := f.call(t, "POST", postPath, input, idempotency)
	requestID, _ := receipt["request_id"].(string)
	if status != http.StatusAccepted || requestID == "" || headers.Get("X-TokenHub-Request-ID") != requestID || receipt["charged_atg"] != "0" {
		t.Fatalf("slow request did not return its admitted receipt: %d %v", status, receipt)
	}
	if f.a.ObjectStore != nil {
		capture := waitDiagnosticCapture(t, f.a, headers.Get("X-Request-ID"), 0, http.StatusAccepted, "admitted")
		if capture.UsageRequestID != requestID || capture.CustomerID != customer || capture.KeyID != keyID {
			t.Fatalf("the diagnostic capture did not link the original Playground request: %+v", capture)
		}
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("admitted request did not reach the runtime")
	}
	for range 2 {
		status, receipt, _ = f.call(t, "GET", lookup, nil, "")
		mustOK(t, status, receipt)
		if receipt["request_id"] != requestID || receipt["status"] != "executing" || receipt["text"] != nil || calls.Load() != 1 {
			t.Fatalf("lookup did not return the current original request: %v", receipt)
		}
	}
	status, receipt, _ = f.call(t, "POST", postPath, input, idempotency)
	if status != http.StatusAccepted || receipt["request_id"] != requestID || calls.Load() != 1 {
		t.Fatalf("pending replay started another request: %d %v", status, receipt)
	}
	input["input"] = "changed request"
	status, receipt, _ = f.call(t, "POST", postPath, input, idempotency)
	mustPlaygroundError(t, status, receipt, http.StatusConflict, "version_conflict")
	input["input"] = prompt
	callAPI := func() (int, map[string]any, string) {
		t.Helper()
		data, err := json.Marshal(map[string]any{"model": model, "messages": []map[string]string{{"role": "user", "content": prompt}}, "max_tokens": 16})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, "POST", f.server.URL+"/v1/chat/completions", bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Idempotency-Key", idempotency)
		req.Header.Set("Content-Type", "application/json")
		response, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var out map[string]any
		if err := json.NewDecoder(response.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, out, response.Header.Get("X-TokenHub-Request-ID")
	}
	status, receipt, _ = callAPI()
	mustPlaygroundError(t, status, receipt, http.StatusTooManyRequests, "request_limit")
	status, receipt, _ = f.call(t, "POST", "/v1/me/keys/"+selected.ID+"/disable", map[string]int64{"version": selected.Version}, "")
	mustOK(t, status, receipt)
	selected.Version = int64(receipt["version"].(float64))
	status, receipt, _ = f.call(t, "POST", postPath, input, uuid.NewString())
	mustPlaygroundError(t, status, receipt, http.StatusBadRequest, "playground_key_unavailable")
	released.Do(func() { close(release) })
	deadline := time.Now().Add(5 * time.Second)
	for {
		status, receipt, _ = f.call(t, "GET", lookup, nil, "")
		mustOK(t, status, receipt)
		if receipt["text"] == "retained output" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("original did not finish after browser response: %v", receipt)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if receipt["status"] != "completed" || receipt["charged_atg"] != "0.015" || receipt["request_id"] != requestID || receipt["result_url"] != "/api/v1/me/requests/"+requestID+"/result" || calls.Load() != 1 {
		t.Fatalf("wrong recovered outcome: %v", receipt)
	}
	encoded, err := json.Marshal(receipt)
	if err != nil || bytes.Contains(encoded, []byte(prompt)) || bytes.Contains(encoded, []byte(secret)) {
		t.Fatal("lookup exposed input or key credentials")
	}

	status, receipt, _ = f.call(t, "POST", "/v1/me/keys/"+selected.ID+"/enable", map[string]int64{"version": selected.Version}, "")
	mustOK(t, status, receipt)
	selected.Version = int64(receipt["version"].(float64))
	configureKey([]string{model}, nil, &one, nil)
	status, receipt, _ = callAPI()
	mustPlaygroundError(t, status, receipt, http.StatusTooManyRequests, "request_limit")
	configureKey([]string{model}, nil, nil, nil)
	status, receipt, apiID := callAPI()
	mustOK(t, status, receipt)
	if apiID == requestID || apiID == "" || calls.Load() != 2 {
		t.Fatal("API and playground idempotency shared the same original")
	}
	status, receipt, _ = f.call(t, "POST", postPath, input, idempotency)
	mustOK(t, status, receipt)
	if receipt["request_id"] != requestID || calls.Load() != 2 {
		t.Fatal("terminal replay did not return the original playground result")
	}
	limit := ledger.MustDecimal("0.03")
	configureKey([]string{model}, &limit, nil, nil)
	status, receipt, _ = f.call(t, "POST", postPath, input, uuid.NewString())
	mustPlaygroundError(t, status, receipt, http.StatusTooManyRequests, "request_limit")

	for id, source := range map[string]usage.RequestSource{requestID: usage.SourcePlayground, apiID: usage.SourceAPI} {
		status, receipt, _ := f.call(t, "GET", "/v1/me/requests/"+id, nil, "")
		mustOK(t, status, receipt)
		if receipt["source"] != string(source) || receipt["key_name"] != selected.Name || receipt["components"] == nil {
			t.Fatalf("request history lost key or source: %v", receipt)
		}
	}
	status, list, _ := f.call(t, "GET", "/v1/me/requests", nil, "")
	mustOK(t, status, list)
	items := list["items"].([]any)
	if len(items) != 2 {
		t.Fatal("billing list lost either request", list)
	}
	for _, item := range items {
		row := item.(map[string]any)
		if row["key_name"] != selected.Name || row["net_charged_atg"] != "0.015" || row["components"] != nil || row["allocations"] != nil || row["result_url"] != nil {
			t.Fatal("billing list returned a misleading or non-summary record", row)
		}
	}
	var count int64
	if err := f.a.DB.Model(&usage.Key{}).Where("customer_id=? AND kind='playground'", customer).Count(&count).Error; err != nil || count != 0 {
		t.Fatalf("playground created a hidden key: %d, %v", count, err)
	}
	f.registered(t, "playground-other@model-task.test")
	f.login(t, "customer", "playground-other@model-task.test", "customer-password-test")
	status, receipt, _ = f.call(t, "GET", lookup, nil, "")
	mustPlaygroundError(t, status, receipt, http.StatusNotFound, "not_found")
	status, receipt, _ = f.call(t, "POST", postPath, input, uuid.NewString())
	mustPlaygroundError(t, status, receipt, http.StatusBadRequest, "playground_key_unavailable")
}

func TestPostgresPlaygroundReturnsCommittedOutcomesWithoutProviderErrors(t *testing.T) {
	f := setupPortal(t)
	model := f.configureExternalCatalog(t, "http://127.0.0.1:19001")
	_, secret := f.modelTaskClient(t, "playground-outcome@model-task.test")
	selected, err := f.a.Usage.AuthenticateKey(t.Context(), f.a.Installation.BrandID, secret)
	if err != nil {
		t.Fatal(err)
	}
	const marker = "opaque-supplier-error"
	panicStarted := make(chan struct{})
	f.a.Usage.Runtime = playgroundRuntimeFunc(func(_ context.Context, _ modelruntime.Attempt, r modelruntime.Request, _ modelruntime.Emit) (modelruntime.Result, error) {
		switch {
		case strings.Contains(string(r.Input), "no output"):
			return modelruntime.Result{State: "completed", Usage: playgroundTestUsage()}, nil
		case strings.Contains(string(r.Input), "failed dispatch"):
			return modelruntime.Result{State: "not_dispatched", ErrorCode: marker, Output: json.RawMessage(`{"text":"` + marker + `"}`)}, errors.New(marker)
		case strings.Contains(string(r.Input), "dispatch panic"):
			close(panicStarted)
			panic(marker)
		default:
			return modelruntime.Result{State: "outcome_unknown", ErrorCode: "upstream_timeout"}, context.DeadlineExceeded
		}
	})
	const postPath = "/v1/me/playground"
	for _, tc := range []struct{ prompt, status, reason, charge string }{
		{"no output", "completed", "", "0.015"},
		{"failed dispatch", "failed", "model_execution_failed", "0"},
		{"still pending", "awaiting_usage", "upstream_timeout", "0"},
		{"dispatch panic", "executing", "", "0"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			businessKey := uuid.NewString()
			input := map[string]any{"key_id": selected.ID, "model": model, "capability": "chat", "input": tc.prompt, "parameters": map[string]int{"max_tokens": 16}}
			status, posted, _ := f.call(t, "POST", postPath, input, businessKey)
			if status != http.StatusOK && status != http.StatusAccepted {
				t.Fatalf("admitted request returned an HTTP failure: %d %v", status, posted)
			}
			lookup := postPath + "/request?key_id=" + selected.ID + "&idempotency_key=" + businessKey
			deadline := time.Now().Add(5 * time.Second)
			for {
				status, receipt, _ := f.call(t, "GET", lookup, nil, "")
				mustOK(t, status, receipt)
				if receipt["status"] == tc.status {
					if receipt["request_id"] != posted["request_id"] || receipt["reason"] != tc.reason || receipt["charged_atg"] != tc.charge || receipt["text"] != nil || receipt["result_url"] != nil {
						t.Fatalf("incorrect or unsafe outcome: %v", receipt)
					}
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("incorrect request status: %v", receipt)
				}
				time.Sleep(10 * time.Millisecond)
			}
			if tc.status == "executing" {
				select {
				case <-panicStarted:
				case <-time.After(5 * time.Second):
					t.Fatal("panic fixture did not reach dispatch")
				}
				if err := f.a.DB.Model(&usage.Request{}).Where("id=?", posted["request_id"]).Update("usage_deadline", time.Now().Add(-time.Minute)).Error; err != nil {
					t.Fatal(err)
				}
				if _, err := f.a.Usage.ResolveTimeout(t.Context(), posted["request_id"].(string)); err != nil {
					t.Fatal(err)
				}
				status, receipt, _ := f.call(t, "GET", lookup, nil, "")
				mustOK(t, status, receipt)
				if receipt["status"] != "free" || receipt["reason"] != "usage_unverified_before_deadline" || receipt["charged_atg"] != "0" {
					t.Fatalf("panicked request did not resolve via the usage deadline: %v", receipt)
				}
			}
		})
	}
}
