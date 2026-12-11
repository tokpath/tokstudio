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

	"github.com/maximhq/bifrost/core/schemas"
)

func TestBifrostChatBillsSeparatelyReportedReasoning(t *testing.T) {
	const upstream = "grok-4.7"
	const split = `{"prompt_tokens":1218,"completion_tokens":1,"total_tokens":1280,"prompt_tokens_details":{"text_tokens":1218,"audio_tokens":0,"image_tokens":0,"cached_tokens":1152},"completion_tokens_details":{"reasoning_tokens":61,"audio_tokens":0,"accepted_prediction_tokens":0,"rejected_prediction_tokens":0},"num_sources_used":0,"cost_in_usd_ticks":10800000}`
	included := strings.Replace(split, `"completion_tokens":1,`, `"completion_tokens":62,`, 1)
	for _, sample := range []struct {
		name, usage, trailingUsage string
		wireOutput, billedOutput   int64
		textOnly, usageOnContent   bool
	}{
		{name: "separate reasoning", usage: split, wireOutput: 1, billedOutput: 62},
		{name: "included reasoning", usage: included, wireOutput: 62, billedOutput: 62},
		{name: "explicit text output", usage: strings.Replace(split, `"reasoning_tokens":61,`, `"text_tokens":1,"reasoning_tokens":61,`, 1), wireOutput: 1, billedOutput: 62, textOnly: true},
		{name: "unexplained total", usage: strings.Replace(split, `"total_tokens":1280,`, `"total_tokens":1281,`, 1), billedOutput: -1},
		{name: "underreported total", usage: strings.Replace(included, `"total_tokens":1280,`, `"total_tokens":1279,`, 1), billedOutput: -1},
		{name: "reasoning exceeds canonical output", usage: strings.Replace(split, `"total_tokens":1280,`, `"total_tokens":1219,`, 1), billedOutput: -1},
		{name: "reported zero visible output", usage: strings.Replace(split, `"completion_tokens":1,"total_tokens":1280,`, `"completion_tokens":0,"total_tokens":1279,`, 1), billedOutput: 61},
		{name: "omitted visible output", usage: strings.Replace(split, `"completion_tokens":1,"total_tokens":1280,`, `"total_tokens":1279,`, 1), billedOutput: -1},
		{name: "usage with content", usage: split, wireOutput: 1, billedOutput: 62, usageOnContent: true},
		{name: "counts and reasoning on different frames", usage: strings.Replace(split, `"reasoning_tokens":61,`, "", 1), trailingUsage: `{"completion_tokens_details":{"reasoning_tokens":61}}`, billedOutput: -1, usageOnContent: true},
		{name: "merged totals hide inconsistent final usage", usage: included, trailingUsage: strings.Replace(split, `"total_tokens":1280,`, `"total_tokens":1279,`, 1), billedOutput: -1, usageOnContent: true},
		{name: "merged totals hide final usage without reasoning evidence", usage: included, trailingUsage: `{"prompt_tokens":1218,"completion_tokens":1,"total_tokens":1279}`, billedOutput: -1, usageOnContent: true},
		{name: "merged counts already include final reasoning", usage: included, trailingUsage: split, wireOutput: 62, billedOutput: 62, usageOnContent: true},
	} {
		for _, stream := range []bool{false, true} {
			if sample.usageOnContent && !stream {
				continue
			}
			t.Run(fmt.Sprintf("%s/stream=%t", sample.name, stream), func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					if req.Method != http.MethodPost || req.URL.Path != "/v1/chat/completions" {
						t.Errorf("unexpected upstream operation %s %s", req.Method, req.URL.Path)
					}
					if !stream {
						w.Header().Set("Content-Type", "application/json")
						fmt.Fprintf(w, `{"id":"chat_test","object":"chat.completion","model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":%s}`, upstream, sample.usage)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					send := func(choices, usage string) {
						if usage != "" {
							usage = `,"usage":` + usage
						}
						fmt.Fprintf(w, "data: "+`{"id":"chat_test","object":"chat.completion.chunk","model":%q,"choices":%s%s}`+"\n\n", upstream, choices, usage)
					}
					contentUsage, terminalUsage := "", sample.usage
					if sample.usageOnContent {
						contentUsage, terminalUsage = sample.usage, sample.trailingUsage
					}
					send(`[{"index":0,"delta":{"role":"assistant","content":"ok"}}]`, contentUsage)
					send(`[{"index":0,"delta":{},"finish_reason":"stop"}]`, "")
					if terminalUsage != "" {
						send(`[]`, terminalUsage)
					}
					fmt.Fprint(w, "data: [DONE]\n\n")
				}))
				t.Cleanup(server.Close)
				r, err := DecodeProtocol("request", Chat, fmt.Appendf(nil, `{"model":"public-model","stream":%t,"messages":[{"role":"user","content":"hello"}]}`, stream))
				if err != nil {
					t.Fatal(err)
				}
				profile := DefaultBilling(Chat)
				if sample.textOnly {
					profile.Input[0].Modality, profile.Output[0].Modality = "text", "text"
				}
				a := testAttempt(server.URL+"/v1/chat/completions", profile.Capability(Chat, stream))
				a.UpstreamModel = upstream
				b := newTestRuntime(t)
				cost := &chatReasoningCostProbe{}
				b.config.Costs = cost
				var publicUsage *schemas.BifrostLLMUsage
				readOutput := func(data json.RawMessage) error {
					var reply schemas.BifrostChatResponse
					if err := json.Unmarshal(data, &reply); err != nil {
						return err
					}
					if reply.Usage != nil {
						publicUsage = reply.Usage
					}
					return nil
				}
				out, err := b.Execute(t.Context(), a, r, func(_ context.Context, event Event) error { return readOutput(event.Data) })
				if out.State != "completed" {
					t.Fatalf("execution state %q: %v", out.State, err)
				}
				if sample.billedOutput < 0 {
					if !errors.Is(err, ErrUsageUnknown) || out.Usage.Reliable {
						t.Fatalf("inconsistent usage was accepted: %+v, %v", out.Usage, err)
					}
					return
				}
				if err != nil || out.Usage.InputTokens != "1218" {
					t.Fatalf("usage or input context unavailable: %+v, %v", out.Usage, err)
				}
				if sample.textOnly {
					assertCacheUsage(t, out.Usage, map[string]int64{"input_text_tokens": 66, "cache_text": 1152, "output_text_tokens": sample.billedOutput})
				} else {
					assertCacheUsage(t, out.Usage, map[string]int64{"input": 66, "cache": 1152, "output": sample.billedOutput})
				}
				if !stream {
					if err := readOutput(out.Output); err != nil {
						t.Fatal(err)
					}
				}
				if publicUsage == nil || publicUsage.CompletionTokens != int(sample.wireOutput) ||
					publicUsage.CompletionTokensDetails == nil || publicUsage.CompletionTokensDetails.ReasoningTokens != 61 {
					t.Fatalf("public usage changed: %+v", publicUsage)
				}
				if cost.usage == nil || cost.usage.CompletionTokens != int(sample.billedOutput) ||
					cost.usage.PromptTokensDetails == nil || cost.usage.PromptTokensDetails.CachedReadTokens != 1152 {
					t.Fatalf("cost observer received inconsistent usage: %+v", cost.usage)
				}
			})
		}
	}
}

type chatReasoningCostProbe struct{ usage *schemas.BifrostLLMUsage }

func (p *chatReasoningCostProbe) Observe(_ context.Context, _ Attempt, response any) *CostObservation {
	if usage := llmTokenUsage(response); usage != nil {
		p.usage = usage
	}
	return nil
}
