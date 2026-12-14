package modelruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

func TestCacheWriteTemplateComponentsAndEstimate(t *testing.T) {
	profile := DefaultBilling(Chat)
	legacy, err := json.Marshal(profile)
	if err != nil || strings.Contains(string(legacy), "cache_write") {
		t.Fatalf("legacy profile changed: %s, %v", legacy, err)
	}
	profile.Input[0].CacheWrite = []string{"5m", "all", "1h"}
	cap := profile.Capability(Chat, false)
	components := profile.Components(Chat)
	if !profile.Valid(Chat) || len(components) != 6 || components[1].Key != "cache" || components[2].Key != "cache_write_5m" ||
		components[3].Key != "cache_write" || components[4].Key != "cache_write_1h" || !cap.Verified() || cap.BillableBounds["cache_write_1h"] != cap.BillableBounds["input"] {
		t.Fatalf("invalid cache components: %+v", cap)
	}
	r, err := DecodeProtocol("request", Chat, []byte(`{"model":"public-model","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	estimate := EstimateUsage(cap, r)
	for key, want := range map[string]int64{"input": 28, "cache": 0, "cache_write": 0, "cache_write_5m": 0, "cache_write_1h": 0} {
		got, ok := new(big.Rat).SetString(estimate[key])
		if !ok || got.Cmp(big.NewRat(want, 1)) != 0 {
			t.Fatalf("estimate %s = %q, want %d", key, estimate[key], want)
		}
	}
	profile.Input[0].CacheWrite = []string{"all", "5m", "30m", "1h", "12h"}
	if !profile.Valid(Chat) {
		t.Fatal("all supported cache write prices rejected")
	}
	for _, config := range [][]string{{"all", "all"}, {"1h", "1h"}, {"24h"}, {""}} {
		profile.Input[0].CacheWrite = config
		if profile.Valid(Chat) {
			t.Fatalf("accepted invalid cache write selection %v", config)
		}
	}
	if (BillingProfile{Input: []BillingItem{{Modality: "text", Template: "characters", CacheWrite: []string{"all"}}}}).Valid(Chat) ||
		(BillingProfile{Output: []BillingItem{{Modality: "all", Template: "tokens", CacheWrite: []string{"all"}}}}).Valid(Chat) {
		t.Fatal("cache writes accepted outside input-token billing")
	}
}

func TestCacheWriteMatchedAndFallbackQuantities(t *testing.T) {
	for _, sample := range []struct {
		name     string
		write    int
		details  *schemas.ChatCachedWriteTokenDetails
		selected []string
		want     map[string]int64
		fallback string
	}{
		{name: "legacy folds writes into input", write: 7, details: &schemas.ChatCachedWriteTokenDetails{CachedWriteTokens5m: 2, CachedWriteTokens1h: 5}, want: map[string]int64{"input": 16, "cache": 4, "output": 3}},
		{name: "flat uses reported total", write: 7, selected: []string{"all"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write": 7, "output": 3}},
		{name: "lifetime uses separate measured buckets", write: 7, details: &schemas.ChatCachedWriteTokenDetails{CachedWriteTokens5m: 2, CachedWriteTokens1h: 5}, selected: []string{"5m", "1h"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write_5m": 2, "cache_write_1h": 5, "output": 3}},
		{name: "unconfigured zero bucket is harmless", write: 7, details: &schemas.ChatCachedWriteTokenDetails{CachedWriteTokens5m: 7}, selected: []string{"5m"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write_5m": 7, "output": 3}},
		{name: "no writes need no lifetime breakdown", selected: []string{"5m"}, want: map[string]int64{"input": 16, "cache": 4, "cache_write_5m": 0, "output": 3}},
		{name: "missing lifetime breakdown", write: 7, selected: []string{"5m", "1h"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write_5m": 0, "cache_write_1h": 0, "output": 3}, fallback: "7"},
		{name: "partial lifetime breakdown", write: 7, details: &schemas.ChatCachedWriteTokenDetails{CachedWriteTokens5m: 2}, selected: []string{"5m", "1h"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write_5m": 2, "cache_write_1h": 0, "output": 3}, fallback: "5"},
		{name: "unconfigured actual lifetime", write: 7, details: &schemas.ChatCachedWriteTokenDetails{CachedWriteTokens5m: 2, CachedWriteTokens1h: 5}, selected: []string{"5m"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write_5m": 2, "output": 3}, fallback: "5"},
		{name: "configured lifetimes and fallback", write: 7, details: &schemas.ChatCachedWriteTokenDetails{CachedWriteTokens5m: 2}, selected: []string{"5m", "all"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write_5m": 2, "cache_write": 0, "output": 3}, fallback: "5"},
		{name: "inconsistent lifetime quantities", write: 7, details: &schemas.ChatCachedWriteTokenDetails{CachedWriteTokens5m: 8}, selected: []string{"5m"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write_5m": 0, "output": 3}, fallback: "7"},
		{name: "flat uses total when details conflict", write: 7, details: &schemas.ChatCachedWriteTokenDetails{CachedWriteTokens5m: 8}, selected: []string{"all"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write": 7, "output": 3}},
		{name: "read and writes exceed input", write: 17, selected: []string{"all"}, want: map[string]int64{"input": 16, "cache": 4, "cache_write": 0, "output": 3}},
		{name: "negative write count", write: -1, selected: []string{"all"}, want: map[string]int64{"input": 16, "cache": 4, "cache_write": 0, "output": 3}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			profile := DefaultBilling(Chat)
			profile.Input[0].CacheWrite = sample.selected
			response := &schemas.BifrostChatResponse{Usage: &schemas.BifrostLLMUsage{
				PromptTokens: 20, CompletionTokens: 3, TotalTokens: 23,
				PromptTokensDetails: &schemas.ChatPromptTokensDetails{CachedReadTokens: 4, CachedWriteTokens: sample.write, CachedWriteTokenDetails: sample.details},
			}}
			usage := extractBilledUsage(response, profile.Capability(Chat, false), Request{
				Operation: Chat, Params: json.RawMessage(`{"prompt_cache_options":{"ttl":"5m"}}`),
			})
			assertCacheUsage(t, usage, sample.want)
			assertCacheWriteFallback(t, usage, "input", sample.fallback)
		})
	}
}

func TestCacheWriteWithoutModalityAttributionUsesOrdinaryInput(t *testing.T) {
	response := &schemas.BifrostChatResponse{Usage: &schemas.BifrostLLMUsage{
		PromptTokens: 20, CompletionTokens: 3, TotalTokens: 23,
		PromptTokensDetails: &schemas.ChatPromptTokensDetails{TextTokens: 9, ImageTokens: 11, CachedWriteTokens: 7},
	}}
	profile := BillingProfile{Input: []BillingItem{
		{Modality: "text", Template: "tokens", CacheWrite: []string{"5m"}},
		{Modality: "image", Template: "tokens", CacheWrite: []string{"all"}},
	}}
	r := Request{Operation: Chat, Input: json.RawMessage(`[{"role":"user","content":[{"type":"text","text":"hello"},{"type":"image_url","image_url":"https://example.test/image.png"}]}]`)}
	usage := extractBilledUsage(response, profile.Capability(Chat, false), r)
	assertCacheUsage(t, usage, map[string]int64{
		"input_text_tokens": 9, "cache_text": 0, "cache_write_text_5m": 0,
		"input_image_tokens": 11, "cache_image": 0, "cache_write_image": 0,
	})
	assertCacheWriteFallback(t, usage, "input_text_tokens", "")
	r.Input = json.RawMessage(`[{"role":"user","content":"hello"}]`)
	response.Usage.PromptTokensDetails.TextTokens = 20
	response.Usage.PromptTokensDetails.ImageTokens = 0
	usage = extractBilledUsage(response, profile.Capability(Chat, false), r)
	assertCacheUsage(t, usage, map[string]int64{
		"input_text_tokens": 13, "cache_text": 0, "cache_write_text_5m": 0,
		"input_image_tokens": 0, "cache_image": 0, "cache_write_image": 0,
	})
	assertCacheWriteFallback(t, usage, "input_text_tokens", "7")
}

func TestCompatibleCacheWriteUsesConfirmedEvidence(t *testing.T) {
	for _, sample := range []struct {
		name, details string
		selected      []string
		want          map[string]int64
		fallback      string
	}{
		{name: "legacy tolerates omitted counters", details: `{"cached_tokens":4}`, want: map[string]int64{"input": 16, "cache": 4, "output": 3}},
		{name: "unreported writes stay ordinary", details: `{"cached_tokens":4}`, selected: []string{"all"}, want: map[string]int64{"input": 16, "cache": 4, "cache_write": 0, "output": 3}},
		{name: "explicit zero writes", details: `{"cached_tokens":4,"cache_write_tokens":0}`, selected: []string{"all"}, want: map[string]int64{"input": 16, "cache": 4, "cache_write": 0, "output": 3}},
		{name: "only native creation alias", details: `{"cached_tokens":4,"cache_creation_input_tokens":7}`, selected: []string{"all"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write": 7, "output": 3}},
		{name: "conflicting totals stay ordinary", details: `{"cached_tokens":4,"cache_write_tokens":7,"cache_creation_input_tokens":8}`, selected: []string{"all"}, want: map[string]int64{"input": 16, "cache": 4, "cache_write": 0, "output": 3}},
		{name: "explicit zero total controls", details: `{"cached_tokens":4,"cache_write_tokens":0,"cache_write_tokens_details":{"ttl_24h_tokens":7}}`, selected: []string{"all"}, want: map[string]int64{"input": 16, "cache": 4, "cache_write": 0, "output": 3}},
		{name: "partial split without total confirms the measured bucket", details: `{"cached_tokens":4,"cache_write_tokens_details":{"ttl_30m_tokens":7}}`, selected: []string{"30m"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write_30m": 7, "output": 3}},
		{name: "unconfigured bucket without total", details: `{"cached_tokens":4,"cache_write_tokens_details":{"ttl_2h_tokens":7,"version":123}}`, selected: []string{"30m"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write_30m": 0, "output": 3}, fallback: "7"},
		{name: "overlapping representation of future bucket", details: `{"cached_tokens":4,"cache_write_tokens":7,"cache_write_tokens_details":{"ttl_30m_tokens":2,"ttl_2h_tokens":5},"cache_creation":{"ephemeral_120m_input_tokens":5}}`, selected: []string{"30m"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write_30m": 2, "output": 3}, fallback: "5"},
		{name: "incompatible aliases for the same bucket", details: `{"cached_tokens":4,"cache_write_tokens":7,"cache_write_tokens_details":{"ttl_5m_tokens":3},"cache_creation":{"ephemeral_5m_input_tokens":4}}`, selected: []string{"5m"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write_5m": 0, "output": 3}, fallback: "7"},
		{name: "inferred writes exceed measured input", details: `{"cached_tokens":4,"cache_write_tokens_details":{"ttl_30m_tokens":17}}`, selected: []string{"30m"}, want: map[string]int64{"input": 16, "cache": 4, "cache_write_30m": 0, "output": 3}},
		{name: "complete split without total", details: `{"cached_tokens":4,"cache_write_tokens_details":{"ttl_30m_tokens":7,"ttl_12h_tokens":0}}`, selected: []string{"30m"}, want: map[string]int64{"input": 9, "cache": 4, "cache_write_30m": 7, "output": 3}},
		{name: "cache reads exceed measured input", details: `{"cached_tokens":21,"cache_write_tokens":7}`, selected: []string{"all"}},
	} {
		t.Run(sample.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"id":"chat_test","object":"chat.completion","model":"upstream-exact-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"prompt_tokens_details":%s,"completion_tokens":3,"total_tokens":23}}`, sample.details)
			}))
			t.Cleanup(server.Close)
			r, err := DecodeProtocol("request", Chat, []byte(`{"model":"public-model","messages":[{"role":"user","content":"hello"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			profile := DefaultBilling(Chat)
			profile.Input[0].CacheWrite = sample.selected
			b := newTestRuntime(t)
			a := testAttempt(server.URL+"/v1/chat/completions", profile.Capability(Chat, false))
			out, err := b.Execute(t.Context(), a, r, nil)
			if sample.want == nil && !errors.Is(err, ErrUsageUnknown) || sample.want != nil && err != nil {
				t.Fatalf("execution %s: %v", out.State, err)
			}
			assertCacheUsage(t, out.Usage, sample.want)
			assertCacheWriteFallback(t, out.Usage, "input", sample.fallback)
		})
	}
}

func TestBifrostMeasuresCacheWritingFromUpstreamProtocol(t *testing.T) {
	const anthropicCache = `"input_tokens":9,"cache_read_input_tokens":4,"cache_creation_input_tokens":7,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":5}`
	const openaiChatCache = `{"cached_tokens":4,"cache_write_tokens":7}`
	const openaiResponsesCache = `{"cached_tokens":4,"cache_write_tokens":7,"cache_write_tokens_details":{"ttl_30m_tokens":2,"ttl_12h_tokens":5}}`
	const qwenChatCache = `{"cached_tokens":4,"cache_write_tokens":7,"cache_creation_input_tokens":7,"cache_creation":{"ephemeral_5m_input_tokens":2,"ephemeral_1h_input_tokens":5}}`
	const qwenResponsesCache = `{"cached_tokens":4,"cache_write_tokens":7,"cache_write_tokens_details":{"ttl_5m_tokens":2,"ttl_1h_tokens":5}}`
	for _, upstream := range []string{"anthropic", "anthropic-explicit-zero", "openai", "qwen"} {
		for _, op := range []Operation{Chat, Responses} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/%t", upstream, op, stream), func(t *testing.T) {
					provider, nativeCache := upstream, anthropicCache
					chatCache, responsesCache := openaiChatCache, openaiResponsesCache
					if upstream == "anthropic-explicit-zero" {
						provider = "anthropic"
						nativeCache = strings.Replace(anthropicCache, `"cache_creation_input_tokens":7`, `"cache_creation_input_tokens":0`, 1)
					}
					if upstream == "qwen" {
						provider = "openai"
						chatCache, responsesCache = qwenChatCache, qwenResponsesCache
					}
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
						send := func(kind, body string) {
							if kind != "" {
								fmt.Fprintf(w, "event: %s\n", kind)
							}
							fmt.Fprintf(w, "data: %s\n\n", body)
						}
						if stream {
							w.Header().Set("Content-Type", "text/event-stream")
						} else {
							w.Header().Set("Content-Type", "application/json")
						}
						if provider == "anthropic" {
							const message = `"id":"msg_test","type":"message","role":"assistant","model":"upstream-exact-model"`
							if stream {
								send("message_start", `{"type":"message_start","message":{`+message+`,"content":[],"usage":{`+nativeCache+`,"output_tokens":0}}}`)
								send("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
								send("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}`)
								send("content_block_stop", `{"type":"content_block_stop","index":0}`)
								send("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":3}}`)
								send("message_stop", `{"type":"message_stop"}`)
							} else {
								fmt.Fprint(w, `{`+message+`,"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{`+nativeCache+`,"output_tokens":3}}`)
							}
							return
						}
						if op == Responses {
							response := `{"id":"resp_test","object":"response","model":"upstream-exact-model","status":"completed","output":[],"usage":{"input_tokens":20,"input_tokens_details":` + responsesCache + `,"output_tokens":3,"total_tokens":23}}`
							if stream {
								send("", `{"type":"response.completed","response":`+response+`}`)
							} else {
								fmt.Fprint(w, response)
							}
							return
						}
						usage := `"usage":{"prompt_tokens":20,"prompt_tokens_details":` + chatCache + `,"completion_tokens":3,"total_tokens":23}`
						if stream {
							const chunk = `"id":"chat_test","object":"chat.completion.chunk","model":"upstream-exact-model"`
							send("", `{`+chunk+`,"choices":[{"index":0,"delta":{"role":"assistant","content":"ok"}}]}`)
							send("", `{`+chunk+`,"choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`)
							send("", `{`+chunk+`,"choices":[],`+usage+`}`)
							send("", "[DONE]")
						} else {
							fmt.Fprint(w, `{"id":"chat_test","object":"chat.completion","model":"upstream-exact-model","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],`+usage+`}`)
						}
					}))
					t.Cleanup(server.Close)
					endpoint := server.URL + "/v1/responses"
					if provider == "anthropic" {
						endpoint = server.URL + "/v1/messages"
					} else if op == Chat {
						endpoint = server.URL + "/v1/chat/completions"
					}
					b, err := NewBifrost(t.Context(), BifrostConfig{
						Providers: []string{provider}, Credentials: testCredentials{}, AllowTestLoopback: true,
						EndpointGuard: func(_ context.Context, target string) error {
							if target != endpoint {
								return ErrInvalidRequest
							}
							return nil
						},
					})
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(b.Close)
					input := `"input":"hello"`
					if op == Chat {
						input = `"messages":[{"role":"user","content":"hello"}]`
					}
					r, err := DecodeProtocol("request", op, fmt.Appendf(nil, `{"model":"public-model","stream":%t,%s}`, stream, input))
					if err != nil {
						t.Fatal(err)
					}
					profile := DefaultBilling(op)
					ttls := []string{"30m", "12h"}
					if provider == "anthropic" || upstream == "qwen" {
						ttls = []string{"5m", "1h"}
					} else if op == Chat {
						ttls = []string{"all"}
					}
					profile.Input[0].CacheWrite = ttls
					a := testAttempt(endpoint, profile.Capability(op, stream))
					a.Provider = provider
					out, err := b.Execute(t.Context(), a, r, func(_ context.Context, event Event) error {
						if strings.Contains(string(event.Data), "extra_fields") {
							t.Fatal("raw provider data returned to the client")
						}
						return nil
					})
					if err != nil || out.State != "completed" {
						t.Fatalf("execution %s: %v", out.State, err)
					}
					want := map[string]int64{"input": 9, "cache": 4, "output": 3}
					if len(ttls) == 1 {
						want["cache_write"] = 7
					} else {
						want["cache_write_"+ttls[0]], want["cache_write_"+ttls[1]] = 2, 5
					}
					if upstream == "anthropic-explicit-zero" {
						want["cache_write_5m"], want["cache_write_1h"] = 0, 0
					}
					assertCacheUsage(t, out.Usage, want)
					assertCacheWriteFallback(t, out.Usage, "input", "")
					wantInputTokens := "20"
					if upstream == "anthropic-explicit-zero" {
						wantInputTokens = "13"
					}
					if out.Usage.InputTokens != wantInputTokens {
						t.Fatalf("input context = %q, want %q", out.Usage.InputTokens, wantInputTokens)
					}
				})
			}
		}
	}
}

func TestCacheWriteResponsesStreamNeedsMeasuredOutput(t *testing.T) {
	profile := DefaultBilling(Responses)
	profile.Input[0].CacheWrite = []string{"all"}
	c := profile.Capability(Responses, true)
	r := Request{Operation: Responses}
	provider := &schemas.ResponsesResponseUsage{
		InputTokens: 20, TotalTokens: 20,
		InputTokensDetails: &schemas.ResponsesResponseInputTokens{CachedReadTokens: 4, CachedWriteTokens: 7},
	}
	frame := &schemas.BifrostResponsesStreamResponse{
		Type:     schemas.ResponsesStreamResponseTypeInProgress,
		Response: &schemas.BifrostResponsesResponse{Usage: provider},
	}
	stream := billingStream{}
	chunk := &schemas.BifrostStreamChunk{BifrostResponsesStreamResponse: frame}
	assertCacheUsage(t, stream.measure(t.Context(), nil, chunk, c, r), nil)
	frame.Type = schemas.ResponsesStreamResponseTypeCompleted
	provider.OutputTokensExplicitZero = true
	assertCacheUsage(t, stream.measure(t.Context(), nil, chunk, c, r), map[string]int64{"input": 9, "cache": 4, "cache_write": 7, "output": 0})
	provider.Estimation = &schemas.TokenUsageEstimation{Completion: true}
	partial := stream.measure(t.Context(), nil, chunk, c, r)
	assertCacheUsage(t, partial, map[string]int64{"input": 9, "cache": 4, "cache_write": 7, "output": 0})
	if len(partial.Omitted) != 1 || partial.Omitted[0] != "output" || partial.InputTokens != "20" {
		t.Fatalf("estimated output must not erase verified input or appear as verified zero: %+v", partial)
	}
}

func TestCacheWriteFallbackValidatesInputAndQuantity(t *testing.T) {
	profile := DefaultBilling(Chat)
	profile.Input[0].CacheWrite = []string{"5m"}
	c := profile.Capability(Chat, false)
	response := &schemas.BifrostChatResponse{Usage: &schemas.BifrostLLMUsage{
		PromptTokens: 20, CompletionTokens: 3, TotalTokens: 23,
		PromptTokensDetails: &schemas.ChatPromptTokensDetails{CachedWriteTokens: 7},
	}}
	u := extractBilledUsage(response, c, Request{Operation: Chat})
	if err := CheckUsageBounds(c, u); err != nil {
		t.Fatalf("valid write fallback rejected: %v", err)
	}
	for _, sample := range []struct {
		input, quantity string
		want            error
	}{
		{"output", "7", ErrInvalidRequest},
		{"input_text_tokens", "7", ErrInvalidRequest},
		{"input", "0", ErrInvalidRequest},
		{"input", "1.5", ErrInvalidRequest},
		{"input", "131073", ErrBoundExceeded},
	} {
		u.CacheWriteFallback = map[string]string{sample.input: sample.quantity}
		if err := CheckUsageBounds(c, u); !errors.Is(err, sample.want) {
			t.Errorf("fallback %s=%s: got %v, want %v", sample.input, sample.quantity, err, sample.want)
		}
	}
}

func TestCacheWriteStreamingUsesTerminalFallbackQuantity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		const body = `{"type":"response.%s","response":{"id":"resp_test","object":"response","model":"upstream-exact-model","status":"%s","output":[],"usage":{"input_tokens":20,"input_tokens_details":{"cached_tokens":4,"cache_write_tokens":7,"cache_write_tokens_details":{"ttl_30m_tokens":%d,"ttl_12h_tokens":%d}},"output_tokens":3,"total_tokens":23}}}`
		fmt.Fprintf(w, "data: "+body+"\n\n", "in_progress", "in_progress", 7, 0)
		fmt.Fprintf(w, "data: "+body+"\n\n", "completed", "completed", 5, 2)
	}))
	t.Cleanup(server.Close)
	r, err := DecodeProtocol("request", Responses, []byte(`{"model":"public-model","input":"hello","stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	profile := DefaultBilling(Responses)
	profile.Input[0].CacheWrite = []string{"30m"}
	b := newTestRuntime(t)
	a := testAttempt(server.URL+"/v1/responses", profile.Capability(Responses, true))
	out, err := b.Execute(t.Context(), a, r, func(_ context.Context, _ Event) error { return nil })
	if err != nil || out.State != "completed" {
		t.Fatalf("execution %s: %v", out.State, err)
	}
	assertCacheUsage(t, out.Usage, map[string]int64{"input": 9, "cache": 4, "cache_write_30m": 5, "output": 3})
	assertCacheWriteFallback(t, out.Usage, "input", "2")
}

func assertCacheUsage(t *testing.T, usage Usage, want map[string]int64) {
	t.Helper()
	if want == nil {
		if usage.Reliable {
			t.Fatalf("usage without complete evidence was accepted: %+v", usage)
		}
		return
	}
	got := qmap(usage)
	if !usage.Reliable || len(got) != len(want) {
		t.Fatalf("expected %v, got %+v", want, usage)
	}
	for key, quantity := range want {
		if got[key] == nil || got[key].Cmp(big.NewRat(quantity, 1)) != 0 {
			t.Fatalf("%s = %v, want %d", key, got[key], quantity)
		}
	}
}

func assertCacheWriteFallback(t *testing.T, usage Usage, input, quantity string) {
	t.Helper()
	var want map[string]string
	if quantity != "" {
		want = map[string]string{input: quantity}
	}
	if !maps.Equal(usage.CacheWriteFallback, want) {
		t.Fatalf("cache write fallback = %v, want %v", usage.CacheWriteFallback, want)
	}
}

func TestContextInputTokensUseTheVerifiedAggregate(t *testing.T) {
	profile := DefaultBilling(Chat)
	profile.Input[0].CacheWrite = []string{"5m", "1h"}
	capability := profile.Capability(Chat, false)
	response := &schemas.BifrostChatResponse{Usage: &schemas.BifrostLLMUsage{
		PromptTokens: 20, CompletionTokens: 1000, TotalTokens: 1020,
		PromptTokensDetails: &schemas.ChatPromptTokensDetails{CachedReadTokens: 4, CachedWriteTokens: 7},
	}}
	usage := extractBilledUsage(response, capability, Request{Operation: Chat})
	if !usage.Reliable || usage.InputTokens != "20" || usage.CacheWriteFallback["input"] != "7" {
		t.Fatal("verified input must include each cache category exactly once", usage)
	}
	capability = DefaultBilling(Chat).Capability(Chat, false)
	response.Usage.Estimation = &schemas.TokenUsageEstimation{Prompt: true, Tokenizer: "test"}
	usage = extractBilledUsage(response, capability, Request{Operation: Chat})
	if !usage.Reliable || usage.InputTokens != "" {
		t.Fatal("estimated input cannot establish a context tier", usage)
	}
	response.Usage.Estimation = &schemas.TokenUsageEstimation{Completion: true, Tokenizer: "test"}
	usage = extractBilledUsage(response, capability, Request{Operation: Chat})
	if !usage.Reliable || usage.InputTokens != "20" {
		t.Fatal("estimated output must not affect the verified input count", usage)
	}
}

func TestContextInputTokensRequireReportedChatZero(t *testing.T) {
	for _, tc := range []struct {
		name, wire, want string
	}{
		{"reported", `{"usage":{"prompt_tokens":0,"completion_tokens":5,"total_tokens":5}}`, "0"},
		{"omitted", `{"usage":{"completion_tokens":5,"total_tokens":5}}`, ""},
		{"estimated", `{"usage":{"prompt_tokens":0,"completion_tokens":5,"total_tokens":5,"estimation":{"prompt":true}}}`, ""},
	} {
		for _, streaming := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/streaming=%t", tc.name, streaming), func(t *testing.T) {
				var chat schemas.BifrostChatResponse
				wire := []byte(tc.wire)
				if err := json.Unmarshal(wire, &chat); err != nil {
					t.Fatal(err)
				}
				chat.Usage.PreserveTokenCountZeros(wire, "usage.prompt_tokens", "usage.completion_tokens")
				var response any = &chat
				if streaming {
					response = &schemas.BifrostStreamChunk{BifrostChatResponse: &chat}
				}
				capability := DefaultBilling(Chat).Capability(Chat, streaming)
				usage := extractBilledUsage(response, capability, Request{Operation: Chat})
				if !usage.Reliable || usage.InputTokens != tc.want {
					t.Fatalf("normalized usage = %+v, want verified context input %q", usage, tc.want)
				}
			})
		}
	}
}
