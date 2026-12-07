package modelruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/subscriptionauth"
)

func TestBifrostAnthropicChatAndResponsesUseMessages(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Model    string          `json:"model"`
			Messages json.RawMessage `json:"messages"`
			Stream   bool            `json:"stream"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Model != "claude-fable-5" ||
			!strings.Contains(string(body.Messages), "hello") || req.URL.Path != "/v1/messages" ||
			req.Header.Get("x-api-key") != "platform-secret-do-not-log" {
			t.Errorf("unexpected Anthropic Messages request to %s: %+v (%v)", req.URL.Path, body, err)
		}
		if !body.Stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"msg_test","type":"message","role":"assistant","model":"claude-fable-5","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":1}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []struct{ kind, data string }{
			{"message_start", `{"type":"message_start","message":{"id":"msg_test","type":"message","role":"assistant","model":"claude-fable-5","content":[],"stop_reason":null,"usage":{"input_tokens":2,"output_tokens":0}}}`},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`},
			{"content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.kind, event.data)
		}
	}))
	t.Cleanup(server.Close)
	endpoint := server.URL + "/v1/messages"
	b, err := NewBifrost(t.Context(), BifrostConfig{
		AllowTestLoopback: true, Providers: []string{"anthropic"}, Credentials: testCredentials{},
		EndpointGuard: func(_ context.Context, url string) error {
			if url != endpoint {
				return ErrInvalidRequest
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	for _, tc := range []struct {
		operation Operation
		body      string
	}{
		{Chat, `{"model":"public-model","messages":[{"role":"user","content":"hello"}],"max_tokens":16,"stream":%t}`},
		{Responses, `{"model":"public-model","input":"hello","max_output_tokens":16,"stream":%t}`},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%t", tc.operation, stream), func(t *testing.T) {
				request, err := DecodeProtocol("request", tc.operation, []byte(fmt.Sprintf(tc.body, stream)))
				if err != nil {
					t.Fatal(err)
				}
				attempt := testAttempt(endpoint, DefaultBilling(tc.operation).Capability(tc.operation, stream))
				attempt.Provider, attempt.UpstreamModel = "anthropic", "claude-fable-5"
				var events strings.Builder
				out, err := b.Execute(t.Context(), attempt, request, func(_ context.Context, event Event) error {
					events.Write(event.Data)
					return nil
				})
				body := string(out.Output)
				if stream {
					body = events.String()
				}
				if err != nil || out.State != "completed" || !out.Usage.Reliable || !strings.Contains(body, `"ok"`) {
					t.Fatalf("state=%s usage=%+v output=%s error=%v", out.State, out.Usage, body, err)
				}
			})
		}
	}
}

func TestMessagesOnChatOnlyModel(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Model     string          `json:"model"`
			Messages  json.RawMessage `json:"messages"`
			MaxTokens int             `json:"max_completion_tokens"`
			Stream    bool            `json:"stream"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.Model != "upstream-exact-model" ||
			body.MaxTokens != 16 || !strings.Contains(string(body.Messages), "be brief") {
			t.Errorf("unexpected upstream chat payload: %+v (%v)", body, err)
		}
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintln(w, `data: {"id":"c","object":"chat.completion.chunk","model":"upstream-exact-model","choices":[{"index":0,"delta":{"role":"assistant","content":"hi"}}]}`)
			fmt.Fprintln(w)
			fmt.Fprintln(w, `data: {"id":"c","object":"chat.completion.chunk","model":"upstream-exact-model","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)
			fmt.Fprint(w, "\n"+"data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c","object":"chat.completion","model":"upstream-exact-model","choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1,"total_tokens":3}}`)
	}))
	defer server.Close()
	runtime := newTestRuntime(t)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			payload := fmt.Sprintf(`{"model":"public-model","messages":[{"role":"user","content":"hello"}],"system":"be brief","max_tokens":16,"stream":%t}`, stream)
			r, err := DecodeProtocol("request", Messages, []byte(payload))
			if err != nil {
				t.Fatal(err)
			}
			r, err = MessagesForOperation(r, Chat)
			if err != nil {
				t.Fatal(err)
			}
			var events strings.Builder
			out, err := runtime.Execute(t.Context(), testAttempt(server.URL, testCapability(Chat, stream)), r, func(_ context.Context, event Event) error {
				events.WriteString(event.Type + " ")
				events.Write(event.Data)
				return nil
			})
			if err != nil || out.State != "completed" || !out.Usage.Reliable {
				t.Fatalf("result state %s usage %+v error %v", out.State, out.Usage, err)
			}
			body := string(out.Output)
			if stream {
				body = events.String()
				if !strings.Contains(body, "message_start") || !strings.Contains(body, "message_stop") {
					t.Fatalf("incomplete stream: %s", body)
				}
			}
			if !strings.Contains(body, `"text":"hi"`) || !strings.Contains(body, "public-model") || strings.Contains(body, "upstream-exact-model") {
				t.Errorf("unexpected Anthropic output: %s", body)
			}
		})
	}
}

func TestCodexResponsesBridgePreservesClientProtocolAndUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]json.RawMessage
		if r.URL.Path != "/backend-api/codex/responses" || r.Header.Get("ChatGPT-Account-Id") != "mock-account" ||
			json.NewDecoder(r.Body).Decode(&body) != nil || string(body["model"]) != "\"upstream-exact-model\"" ||
			string(body["store"]) != "false" || string(body["stream"]) != "true" || body["max_output_tokens"] != nil ||
			strings.Contains(string(body["input"]), `"role":"system"`) ||
			!strings.Contains(string(body["input"])+string(body["instructions"]), "reply briefly") || !strings.Contains(string(body["input"]), "hello") {
			t.Error("wrong Codex request", body)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []string{
			`{"type":"response.created","response":{"id":"resp_test","object":"response","created_at":123,"status":"in_progress","model":"upstream-exact-model","output":[]}}`,
			`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_test","type":"message","role":"assistant","status":"in_progress","content":[]}}`,
			`{"type":"response.content_part.added","item_id":"msg_test","output_index":0,"content_index":0,"part":{"type":"output_text","text":"","annotations":[]}}`,
			`{"type":"response.output_text.delta","item_id":"msg_test","output_index":0,"content_index":0,"delta":"ok"}`,
			`{"type":"response.output_text.done","item_id":"msg_test","output_index":0,"content_index":0,"text":"ok"}`,
			`{"type":"response.completed","response":{"id":"resp_test","object":"response","created_at":123,"model":"upstream-exact-model","status":"completed","output":[{"id":"msg_test","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"ok","annotations":[]}]}],"usage":{"input_tokens":6,"input_tokens_details":{"cached_tokens":2,"cache_write_tokens":3,"cache_write_tokens_details":{"ttl_30m_tokens":1,"ttl_12h_tokens":2}},"output_tokens":3,"total_tokens":9}}}`,
		} {
			fmt.Fprintf(w, "data: %s\n\n", event)
		}
	}))
	t.Cleanup(server.Close)
	endpoint := server.URL + "/backend-api/codex/responses"
	b, err := NewBifrost(t.Context(), BifrostConfig{
		Providers: []string{"openai"}, Credentials: testCredentials{}, Subscriptions: testSubscriptionCredential{},
		AllowTestLoopback: true, subscriptionTestEndpoints: map[string]string{subscriptionauth.Codex: endpoint},
		EndpointGuard: func(_ context.Context, raw string) error {
			if raw != endpoint {
				return ErrInvalidRequest
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	for _, sample := range []struct {
		protocol                    Operation
		body, response, streamEvent string
	}{
		{Chat, `"messages":[{"role":"system","content":"reply briefly"},{"role":"user","content":"hello"}],"max_completion_tokens":20`,
			`"object":"chat.completion"`, `"object":"chat.completion.chunk"`},
		{Messages, `"messages":[{"role":"user","content":"hello"}],"system":"reply briefly","max_tokens":20`,
			`"type":"message"`, "message_stop"},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%t", sample.protocol, stream), func(t *testing.T) {
				options := ""
				if stream && sample.protocol == Chat {
					options = `,"stream_options":{"include_usage":true}`
				}
				body := fmt.Sprintf(`{"model":"public-model","stream":%t,%s%s}`, stream, sample.body, options)
				r, err := DecodeProtocol("request", sample.protocol, []byte(body))
				if err != nil {
					t.Fatal(err)
				}
				r, err = ResponsesFromClient(r)
				if err != nil {
					t.Fatal(err)
				}
				profile := DefaultBilling(Responses)
				profile.Input[0].CacheWrite = []string{"all", "30m"}
				cap := profile.Capability(Responses, stream)
				a := testAttempt("", cap)
				a.SubscriptionKind, a.SubscriptionAccountID, a.SubscriptionOutputLimit = subscriptionauth.Codex, "account", 20
				var output strings.Builder
				out, err := b.Execute(t.Context(), a, r, func(_ context.Context, event Event) error {
					output.WriteString(event.Type)
					output.Write(event.Data)
					return nil
				})
				if err != nil || out.State != "completed" || !out.Usage.Reliable || out.Cost != nil {
					t.Fatalf("bridge state=%s usage=%+v err=%v", out.State, out.Usage, err)
				}
				assertCacheUsage(t, out.Usage, map[string]int64{"input": 1, "cache": 2, "cache_write_30m": 1, "cache_write": 0, "output": 3})
				assertCacheWriteFallback(t, out.Usage, "input", "2")
				marker := sample.response
				if stream {
					marker = sample.streamEvent
				} else {
					output.Write(out.Output)
				}
				if raw := output.String(); !strings.Contains(raw, marker) || !strings.Contains(raw, "ok") || !strings.Contains(raw, "public-model") ||
					strings.Contains(raw, "upstream-exact-model") {
					t.Fatalf("unexpected client output %s", raw)
				}
				if options != "" && (!strings.Contains(output.String(), `"choices":[]`) || strings.Count(output.String(), `"prompt_tokens":`) != 1) {
					t.Fatal("Chat Completions did not emit a separate, single usage frame", output.String())
				}
				r.Params = json.RawMessage(`{"max_output_tokens":10}`)
				if err := ValidateSubscriptionRequest(subscriptionauth.Codex, 20, r); !errors.Is(err, ErrUnsupported) {
					t.Fatalf("silently changed a requested token cap: %v", err)
				}
			})
		}
	}
}
