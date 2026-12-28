package modelruntime

import (
	"encoding/json"
	"math/big"
	"testing"
)

func TestOnlyInconsistentCountersAreReplaced(t *testing.T) {
	r, e := DecodeProtocol("id", Chat, []byte(`{"model":"public","messages":[{"role":"user","content":"User"}],"max_completion_tokens":32}`))
	if e != nil {
		t.Fatal(e)
	}
	c := DefaultBilling(Chat).Capability(Chat, false)
	original := Usage{Reliable: true, Source: UsageSourceNormalized, InputTokens: "28", Measurements: []Measurement{
		{Component: "input", Unit: "token", Quantity: "8"}, {Component: "cache", Unit: "token", Quantity: "20"}, {Component: "output", Unit: "token", Quantity: "100000000"},
	}}
	for _, state := range []string{"completed", "failed"} {
		out := Result{State: state, Usage: original, Output: json.RawMessage(`{"choices":[{"message":{"content":"Done"}}],"usage":{"prompt_tokens":28,"completion_tokens":100000000}}`)}
		CheckReportedUsage(r, &out, 0)
		fixed := RepairPartialUsage(c, r, out, 0)
		want := int64(0)
		if state == "completed" {
			want = 1
		}
		if !fixed.Reliable || !out.PartialUsage || qmap(fixed)["input"].Cmp(big.NewRat(8, 1)) != 0 || qmap(fixed)["cache"].Cmp(big.NewRat(20, 1)) != 0 || qmap(fixed)["output"].Cmp(big.NewRat(want, 1)) != 0 {
			t.Fatal(state, fixed)
		}
	}
	r.Input = make([]byte, 1024*1024)
	original.Measurements[0].Quantity = "1000000"
	original.Measurements[2].Quantity = "42"
	original.InputTokens = "1000020"
	complete := Result{State: "completed", Usage: original}
	CheckReportedUsage(r, &complete, 0)
	if complete.PartialUsage || !complete.Usage.Reliable {
		t.Fatal("rejected long input or reasoning")
	}
}

func TestEstimateToolArgumentsWithoutCountingStreamSummary(t *testing.T) {
	if TextBytes([]byte(`{"type":"response.function_call_arguments.delta","delta":"1234"}`), true) != 4 || TextBytes([]byte(`{"type":"response.completed","response":{"output":[{"arguments":"1234"}]}}`), true) != 0 {
		t.Fatal("stream output counted twice")
	}
	r, e := DecodeProtocol("id", Chat, []byte(`{"model":"public","messages":[{"role":"user","content":"User"}],"tools":[{"type":"function","function":{"name":"check","parameters":{"type":"object","required":[]}}}]}`))
	if e != nil {
		t.Fatal(e)
	}
	c := DefaultBilling(Chat).Capability(Chat, false)
	out := Result{State: "completed", Output: json.RawMessage(`{"choices":[{"message":{"tool_calls":[{"function":{"arguments":"{}"}}]}}]}`)}
	u := FallbackUsage(c, r, out, 0)
	if !u.Reliable || qmap(u)["input"].Cmp(big.NewRat(1, 1)) <= 0 || qmap(u)["output"].Sign() <= 0 {
		t.Fatal(u)
	}
}

func TestPartialStreamUsageKeepsMeasuredInput(t *testing.T) {
	r, err := DecodeProtocol("id", Chat, []byte(`{"model":"alias","messages":[{"role":"user","content":"hi"}],"stream":true}`))
	if err != nil {
		t.Fatal(err)
	}
	c := DefaultBilling(Chat).Capability(Chat, true)
	var m directMeter
	m.observe([]byte(`{"usage":{"prompt_tokens":893,"prompt_tokens_details":{"cached_tokens":800}}}`))
	u := m.completedUsage(Attempt{Capability: c}, r, nil)
	reported := qmap(u)
	if !u.Reliable || reported["input"] == nil || reported["cache"] == nil || reported["cache"].Cmp(big.NewRat(800, 1)) != 0 || reported["input"].Cmp(big.NewRat(93, 1)) != 0 {
		t.Fatalf("lost partial counters %+v", u)
	}
	out := Result{State: "completed", Usage: u}
	repaired := RepairPartialUsage(c, r, out, 24)
	if repaired.Source != EstimatedUsage || qmap(repaired)["output"].Cmp(big.NewRat(6, 1)) != 0 || qmap(repaired)["cache"].Cmp(big.NewRat(800, 1)) != 0 {
		t.Fatal(repaired)
	}
	out.State = "failed"
	if qmap(RepairPartialUsage(c, r, out, 24))["output"].Sign() != 0 {
		t.Fatal("charged unverified output on error")
	}
}
