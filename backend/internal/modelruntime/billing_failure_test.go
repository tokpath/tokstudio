package modelruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

func TestErrorMeteringUsesOnlyConfirmedDirections(t *testing.T) {
	status := 502
	for _, op := range []Operation{Chat, Responses} {
		a := Attempt{Capability: DefaultBilling(op).Capability(op, true)}
		r := Request{Operation: op}
		for _, tc := range []struct {
			name    string
			counts  schemas.BifrostLLMUsage
			want    string
			omitted string
		}{
			{"confirmed", schemas.BifrostLLMUsage{PromptTokens: 150, CompletionTokens: 50, TotalTokens: 200}, "200", ""},
			{"input only", schemas.BifrostLLMUsage{PromptTokens: 8}, "8", "output"},
			{"output only", schemas.BifrostLLMUsage{CompletionTokens: 6, TotalTokens: 33}, "6", "input"},
			{"estimated output", schemas.BifrostLLMUsage{PromptTokens: 4, CompletionTokens: 60, TotalTokens: 64, Estimation: &schemas.TokenUsageEstimation{Completion: true}}, "4", "output"},
			{"all estimates", schemas.BifrostLLMUsage{PromptTokens: 3, CompletionTokens: 5, TotalTokens: 8, Estimation: &schemas.TokenUsageEstimation{Prompt: true, Completion: true}}, "", ""},
			{"aggregate only", schemas.BifrostLLMUsage{TotalTokens: 50}, "", ""},
			{"negative", schemas.BifrostLLMUsage{PromptTokens: -1, CompletionTokens: 6, TotalTokens: 5}, "", ""},
			{"conflicting", schemas.BifrostLLMUsage{PromptTokens: 3, CompletionTokens: 5, TotalTokens: 2}, "", ""},
		} {
			t.Run(string(op)+"/"+tc.name, func(t *testing.T) {
				out, err := NormalizeBifrostFailure(a, r, Result{}, &schemas.BifrostError{StatusCode: &status, ExtraFields: schemas.BifrostErrorExtraFields{BilledUsage: &tc.counts}})
				u := out.Usage
				if err == nil || !out.ProviderError || u.Reliable != (tc.want != "") {
					t.Fatal(out, err)
				}
				if !u.Reliable {
					return
				}
				sum := new(big.Rat)
				for _, m := range u.Measurements {
					q, ok := new(big.Rat).SetString(m.Quantity)
					if !ok || m.Unit != "token" {
						t.Fatal(m)
					}
					sum.Add(sum, q)
				}
				if sum.FloatString(0) != tc.want || u.Origin != "bifrost_billed_usage" || (tc.omitted == "") != (len(u.Omitted) == 0) || tc.omitted != "" && u.Omitted[0] != tc.omitted {
					t.Fatal(u)
				}
			})
		}
	}
	m := directMeter{raw: json.RawMessage(`{"error":{"message":"unavailable"},"usage":{"prompt_tokens":8}}`)}
	a := Attempt{Capability: DefaultBilling(Chat).Capability(Chat, false)}
	if u := m.failedUsage(a, Request{Operation: Chat}, nil); !u.Reliable || u.InputTokens != "8" || u.Origin != "error_response" {
		t.Fatal(u)
	}
}

// A terminal failure can expose official usage in a native envelope while the
// SDK exposes the same information separately for streaming cancellation.
func TestInterruptedCountersAreNeverPromotedToVerifiedUsage(t *testing.T) {
	value := &schemas.BifrostLLMUsage{PromptTokens: 8, CompletionTokens: 98, TotalTokens: 106, Estimation: &schemas.TokenUsageEstimation{Completion: true}}
	for _, op := range []Operation{Chat, Responses} {
		c := DefaultBilling(op).Capability(op, true)
		r := Request{Operation: op, Stream: true}
		chunk := &schemas.BifrostStreamChunk{}
		if op == Chat {
			chunk.BifrostChatResponse = &schemas.BifrostChatResponse{Usage: value}
		} else {
			chunk.BifrostResponsesStreamResponse = &schemas.BifrostResponsesStreamResponse{Response: &schemas.BifrostResponsesResponse{Usage: value.ToResponsesResponseUsage()}}
		}
		u := (&billingStream{}).measure(t.Context(), nil, chunk, c, r)
		if !u.Reliable || u.InputTokens != "8" || len(u.Omitted) != 1 || u.Omitted[0] != "output" || qmap(u)["output"].Sign() != 0 || u.Origin != "bifrost_partial_usage" {
			t.Fatalf("counted estimate on %s: %+v", op, u)
		}
	}
	if value.CompletionTokens != 98 || value.Estimation == nil {
		t.Fatal("mutated SDK-owned usage")
	}
	status := 503
	c := DefaultBilling(Responses).Capability(Responses, false)
	native := json.RawMessage(`{"error":{"message":"secret"},"usage":{"input_tokens":17}}`)
	out, err := NormalizeBifrostFailure(Attempt{Capability: c}, Request{Operation: Responses}, Result{}, &schemas.BifrostError{StatusCode: &status, ExtraFields: schemas.BifrostErrorExtraFields{NativeErrorResponse: native}})
	if err == nil || !out.Usage.Reliable || out.Usage.InputTokens != "17" || len(out.Usage.Omitted) != 1 || out.Usage.Omitted[0] != "output" || strings.Contains(string(out.Usage.Evidence), "secret") {
		t.Fatal(out.Usage, err)
	}
}

func TestDirectHTTPErrorAndInterruptedSSEMeterActualUsage(t *testing.T) {
	var received atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		received.Add(1)
		body, _ := io.ReadAll(q.Body)
		if strings.Contains(string(body), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: "+`{"id":"call","choices":[{"delta":{"content":"ok"}}]}`+"\n\n")
			w.(http.Flusher).Flush()
			fmt.Fprint(w, "data: "+`{"error":{"message":"private"},"usage":{"prompt_tokens":17}}`+"\n\n")
		} else {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(502)
			fmt.Fprint(w, `{"error":{"message":"private"},"usage":{"prompt_tokens":17}}`)
		}
	}))
	defer origin.Close()
	sdk := newTestRuntime(t)
	for _, stream := range []bool{false, true} {
		body := fmt.Sprintf(`{"model":"public-model","messages":[{"role":"user","content":"test"}],"stream":%t}`, stream)
		r, e := DecodeProtocol("request", Chat, []byte(body))
		if e != nil {
			t.Fatal(e)
		}
		a := testAttempt(origin.URL+"/v1/chat/completions", DefaultBilling(Chat).Capability(Chat, stream))
		a.Direct = true
		got, err := sdk.Execute(t.Context(), a, r, func(_ context.Context, event Event) error {
			if strings.Contains(string(event.Data), "private") {
				t.Error("leaked provider error")
			}
			return nil
		})
		if err == nil || !got.Usage.Reliable || got.Usage.InputTokens != "17" || len(got.Usage.Omitted) != 1 || got.Usage.Omitted[0] != "output" || len(got.Output) > 0 {
			t.Errorf("stream=%v state=%v err=%v status=%d usage=%+v", stream, got.State, err, got.ProviderStatus, got.Usage)
		}
	}
	if received.Load() != 2 {
		t.Fatal(received.Load())
	}
}

func TestFallbackDistinguishesReportedInputFromSyntheticOutput(t *testing.T) {
	for _, op := range []Operation{Chat, Responses} {
		profile := DefaultBilling(op)
		c := profile.Capability(op, false)
		req := Request{Operation: op}
		counts := `"prompt_tokens":29,"completion_tokens":9000`
		if op == Responses {
			counts = `"input_tokens":29,"output_tokens":9000`
		}
		for _, text := range []string{"", "abcd"} {
			body := fmt.Sprintf(`{"content":%q,"usage":{%s,"estimation":{"completion":true}}}`, text, counts)
			u := FallbackUsage(c, req, Result{State: "completed", Output: json.RawMessage(body)}, 0)
			if !u.Reliable || u.InputTokens != "29" {
				t.Fatal(op, text, u)
			}
			if text == "" {
				if len(u.Omitted) != 1 || u.Omitted[0] != "output" || qmap(u)["output"].Sign() != 0 || u.Origin != "provider_partial_usage" {
					t.Fatal(op, text, u)
				}
			} else if u.Source != EstimatedUsage || qmap(u)["output"].Cmp(big.NewRat(1, 1)) != 0 {
				t.Fatal(op, text, u)
			}
		}
	}
}
