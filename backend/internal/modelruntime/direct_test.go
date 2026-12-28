package modelruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestDirectForwardsClientProtocolAndMetersWithoutAddingOptions(t *testing.T) {
	const payload = `{"model":"public-model","messages":[{"role":"user","content":"你好"}],"tools":[{"type":"function","function":{"name":"clock","parameters":{"type":"object","properties":{},"required":[]}}}],"max_tokens":31,"vendor_flag":{"x":null}}`
	const reply = `{"model":"secret-upstream","id":"call","choices":[{"message":{"role":"assistant","content":"Hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1218,"completion_tokens":1,"total_tokens":1280,"prompt_tokens_details":{"cached_tokens":1152},"completion_tokens_details":{"reasoning_tokens":61}},"vendor_ext":"preserved"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		raw, _ := io.ReadAll(q.Body)
		expected := strings.Replace(payload, "public-model", "upstream-exact-model", 1)
		stream := gjson.GetBytes(raw, "stream").Bool()
		if stream {
			expected = expected[:len(expected)-1] + `,"stream":true}`
		}
		if string(raw) != expected || q.RequestURI != "/proxy/v1/chat/completions" || q.Header.Get("Authorization") != "Bearer platform-secret-do-not-log" || q.Header.Get("x-api-key") != "" {
			t.Error("direct route changed path, authentication type, or body", q.RequestURI, string(raw))
		}
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: "+reply[:100])
			w.(http.Flusher).Flush()
			fmt.Fprint(w, reply[100:]+"\r\n\r\ndata: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, reply)
	}))
	defer server.Close()
	b, err := NewBifrost(t.Context(), BifrostConfig{Providers: []string{"anthropic"}, Credentials: testCredentials{}, EndpointGuard: func(context.Context, string) error { return nil }, AllowTestLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	for _, stream := range []bool{false, true} {
		body := payload
		if stream {
			body = body[:len(body)-1] + `,"stream":true}`
		}
		input, err := DecodeProtocol("request", Chat, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		a := testAttempt(server.URL+"/proxy/v1/messages", DefaultBilling(Chat).Capability(Chat, stream))
		a.Direct, a.Provider = true, "anthropic"
		var frames []Event
		out, err := b.Execute(t.Context(), a, input, func(_ context.Context, e Event) error { frames = append(frames, e); return nil })
		if err != nil || !out.Usage.Reliable || out.Usage.InputTokens != "1218" {
			t.Fatal(stream, err, out.State, out.ErrorCode, out.Usage)
		}
		got := out.Output
		if stream {
			if len(frames) != 1 {
				t.Fatal(len(frames))
			}
			got = frames[0].Data
		}
		if !json.Valid(got) || gjson.GetBytes(got, "vendor_ext").String() != "preserved" || gjson.GetBytes(got, "model").String() != "public-model" {
			t.Fatal(string(got))
		}
		var found, cache bool
		for _, m := range out.Usage.Measurements {
			if strings.HasPrefix(m.Component, "output") && strings.HasPrefix(m.Quantity, "62.") {
				found = true
			}
			if strings.HasPrefix(m.Component, "cache") && strings.HasPrefix(m.Quantity, "1152.") {
				cache = true
			}
		}
		if !found || !cache {
			t.Fatal(out.Usage.Measurements)
		}
	}
}
func TestDirectMessagesRetainsNativeFields(t *testing.T) {
	const payload = `{"model":"public-model","messages":[{"role":"user","content":"test"}],"max_tokens":12,"custom":"ok"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		raw, _ := io.ReadAll(q.Body)
		if q.RequestURI != "/api/v1/messages" || string(raw) != strings.Replace(payload, "public-model", "upstream-exact-model", 1) || q.Header.Get("X-Api-Key") != "platform-secret-do-not-log" || q.Header.Get("Anthropic-Version") != "2023-06-01" || q.Header.Get("Anthropic-Beta") != "tool-use-demo" {
			t.Error("incorrect Messages request", q.RequestURI, string(raw))
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg","model":"private","type":"message","role":"assistant","content":[{"type":"text","text":"Hello"}],"usage":{"input_tokens":5,"cache_read_input_tokens":8,"cache_creation_input_tokens":2,"output_tokens":3}}`)
	}))
	defer server.Close()
	b := newTestRuntime(t)
	input, err := DecodeProtocol("request", Messages, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	if err := input.SetAnthropicHeaders("2023-06-01", "tool-use-demo"); err != nil {
		t.Fatal(err)
	}
	input.ClientProtocol, input.Operation = Messages, Chat
	a := testAttempt(server.URL+"/api/v1/chat/completions", DefaultBilling(Chat).Capability(Chat, false))
	a.Direct = true
	out, err := b.Execute(t.Context(), a, input, nil)
	if err != nil || !out.Usage.Reliable || out.Usage.InputTokens != "15" || gjson.GetBytes(out.Output, "type").String() != "message" {
		t.Fatal(err, out.State, out.ErrorCode, out.Usage, string(out.Output))
	}
}

func TestDirectWebSocketPreservesToolsAndExpandsOnlyHistory(t *testing.T) {
	const wire = `{"model":"public-model","stream":true,"input":[{"role":"user","content":"next"}],"tools":[{"type":"function","name":"tick","parameters":{"type":"object","required":[]}}],"vendor_flag":{"keep":true}}`
	const response = `{"type":"response.completed","response":{"id":"resp_01","status":"completed","model":"private","output":[],"usage":{"input_tokens":12,"output_tokens":5,"total_tokens":17}}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		body, _ := io.ReadAll(q.Body)
		if q.URL.Path != "/v1/responses" || gjson.GetBytes(body, "tools.0.parameters.required").Raw != "[]" || !gjson.GetBytes(body, "vendor_flag.keep").Bool() || gjson.GetBytes(body, "input.0.content").String() != "before" || gjson.GetBytes(body, "input.#").Int() != 2 {
			t.Error("invalid upstream body", q.URL.Path, string(body))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: "+response+"\n\n")
		w.(http.Flusher).Flush()
	}))
	defer server.Close()
	r, err := DecodeProtocol("request", Responses, []byte(wire))
	if err != nil {
		t.Fatal(err)
	}
	r.WebSocketInput = []byte(wire)
	if err = r.ResponsesContext([]json.RawMessage{json.RawMessage(`{"role":"assistant","content":"before"}`)}); err != nil {
		t.Fatal(err)
	}
	a := testAttempt(server.URL+"/v1/responses", DefaultBilling(Responses).Capability(Responses, true))
	a.Direct = true
	out, err := newTestRuntime(t).Execute(t.Context(), a, r, func(context.Context, Event) error { return nil })
	if err != nil || !out.Usage.Reliable || gjson.GetBytes(out.Output, "response.model").String() != "public-model" {
		t.Fatal(err, out.State, string(out.Output), out.Usage)
	}
	r.nativeBody = nil
	if ValidateRequest(a, r) != ErrUnsupported {
		t.Fatal("direct call with lost payload accepted")
	}
}

func TestDirectVideoDoesNotRegenerateOrChargeRequestedDuration(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		paths = append(paths, q.Method+" "+q.URL.Path)
		switch q.Method + " " + q.URL.Path {
		case "POST /v1/videos":
			fmt.Fprint(w, `{"id":"t01","status":"queued","seconds":"8"}`)
		case "GET /v1/videos/t01":
			fmt.Fprint(w, `{"id":"t01","status":"failed","seconds":"8","usage":{"video_seconds":2},"error":"interrupted"}`)
		default:
			t.Error("unexpected call", q.Method, q.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer server.Close()
	r, err := DecodeProtocol("request", Video, []byte(`{"model":"public-model","prompt":"test","seconds":"8"}`))
	if err != nil {
		t.Fatal(err)
	}
	a := testAttempt(server.URL+"/v1/videos", DefaultBilling(Video).Capability(Video, false))
	a.Direct = true
	b := newTestRuntime(t)
	out, err := b.Execute(t.Context(), a, r, nil)
	if err != nil || out.State != "submitted" || out.Usage.Reliable {
		t.Fatal(err, out)
	}
	a.TaskID = out.TaskID
	a.BaseURL += "/" + a.TaskID
	r.Operation = VideoRetrieve
	out, err = b.Execute(t.Context(), a, r, nil)
	if err == nil || !out.TaskFailed || !out.Usage.Reliable || !strings.HasPrefix(out.Usage.Measurements[0].Quantity, "2.") || len(paths) != 2 {
		t.Fatal(err, paths, out)
	}
	if failedVideoUsage(a, r, []byte(`{"seconds":"8"}`)).Reliable {
		t.Fatal("requested duration was billed")
	}
}
