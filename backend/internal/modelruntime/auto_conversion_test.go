package modelruntime

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// Exercise the SDK serializers, credentials and tool responses against an
// isolated single-protocol supplier. The schema has no required properties.
func TestAutoConversionOpenAIChatWithOptionalTool(t *testing.T) {
	for _, provider := range []string{"anthropic", "gemini"} {
		t.Run(provider, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(raw), "sys-rule") || !strings.Contains(string(raw), "demo_input") || !strings.Contains(string(raw), "get_status") {
					t.Errorf("lost instructions, message or tool: %s", raw)
				}
				w.Header().Set("Content-Type", "application/json")
				switch provider {
				case "anthropic":
					if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "platform-secret-do-not-log" || gjson.GetBytes(raw, "tools.0.input_schema.type").String() != "object" {
						t.Errorf("incorrect messages: %s %s", r.URL.Path, raw)
					}
					fmt.Fprint(w, `{"id":"msg_test","type":"message","role":"assistant","model":"upstream-exact-model","content":[{"type":"tool_use","id":"tool_a","name":"get_status","input":{}}],"stop_reason":"tool_use","usage":{"input_tokens":9,"output_tokens":6}}`)
				case "gemini":
					if !strings.HasSuffix(r.URL.Path, "/models/upstream-exact-model:generateContent") || r.Header.Get("x-goog-api-key") != "platform-secret-do-not-log" || !strings.Contains(strings.ToLower(string(raw)), "functiondeclarations") {
						t.Errorf("incorrect generateContent: %s %s", r.URL.Path, raw)
					}
					fmt.Fprint(w, `{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"get_status","args":{}}}]},"finishReason":"STOP","index":0}],"usageMetadata":{"promptTokenCount":9,"candidatesTokenCount":6,"totalTokenCount":15},"modelVersion":"upstream-exact-model"}`)
				}
			}))
			t.Cleanup(server.Close)
			b, e := NewBifrost(t.Context(), BifrostConfig{AllowTestLoopback: true, Providers: []string{provider}, Credentials: testCredentials{}, EndpointGuard: func(_ context.Context, path string) error {
				if !strings.HasPrefix(path, server.URL+"/") {
					return ErrInvalidRequest
				}
				return nil
			}})
			if e != nil {
				t.Fatal(e)
			}
			t.Cleanup(b.Close)
			r, e := DecodeProtocol("request", Chat, []byte(`{"model":"public-model","messages":[{"role":"system","content":"sys-rule"},{"role":"user","content":"demo_input"}],"max_tokens":64,"tools":[{"type":"function","function":{"name":"get_status","description":"Get status","parameters":{"type":"object","properties":{},"required":[]}}}]}`))
			if e != nil {
				t.Fatal(e)
			}
			a := testAttempt(server.URL+"/v1/messages", DefaultBilling(Chat).Capability(Chat, false))
			a.Provider = provider
			if provider == "gemini" {
				a.BaseURL = ""
				a.ProviderBaseURL = server.URL + "/v1beta"
			}
			if r.CanPassThrough(provider, Chat, nil) {
				t.Fatal("unexpected native OpenAI support")
			}
			out, e := b.Execute(t.Context(), a, r, nil)
			if e != nil || out.State != "completed" || !out.Usage.Reliable || out.Usage.InputTokens != "9" || gjson.GetBytes(out.Output, "choices.0.message.tool_calls.0.function.name").String() != "get_status" || gjson.GetBytes(out.Output, "choices.0.finish_reason").String() != "tool_calls" || strings.Contains(string(out.Output), "upstream-exact-model") {
				t.Fatalf("conversion failed: %v, %s, %+v %s", e, out.State, out.Usage, out.Output)
			}
		})
	}
}
