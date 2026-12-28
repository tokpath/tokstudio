package modelruntime

import (
	"encoding/json"
	"math/big"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
)

// A reservation is never a token limit. Reject physically implausible counters
// (including a provider reporting cost ticks as tokens), leaving room for
// tokenizer differences, hidden reasoning, tool wrappers and cached prefixes.
func tokenCeilings(r Request, visible int64) (int64, int64) {
	const outer = int64(1 << 30)
	if r.Operation != Chat && r.Operation != Responses {
		return outer, outer
	}
	input := int64(max(len(r.Input)+len(r.Params)+len(r.WebSocketInput), len(r.nativeBody)))
	if len(r.InputTypes) > 1 || len(r.InputTypes) == 1 && r.InputTypes[0] != "text" || gjson.GetBytes(r.Params, "cachedContent").Exists() || gjson.GetBytes(r.Params, "previous_response_id").Exists() {
		input = max(4*input, 4<<20)
	} else {
		input = max(131072, 4*input+16384)
	}
	output := max(int64(262144), 4*visible+16384)
	n := max(int64(1), min(gjson.GetBytes(r.Params, "n").Int(), int64(128)))
	for _, field := range []string{"max_completion_tokens", "max_tokens", "max_output_tokens"} {
		if size := gjson.GetBytes(r.Params, field).Int(); size > 0 && size < outer {
			output = min(output, max(visible*4+4096, (size*4+4096)*n))
			break
		}
	}
	return min(input, outer), min(output, outer)
}

// Check individual directions before settling either a successful or failed
// attempt. Preserve any independent measurements, including image counts.
func CheckReportedUsage(r Request, out *Result, streamedBytes int64) {
	u := &out.Usage
	if !u.Reliable || len(u.Measurements) == 0 {
		return
	}
	visible := streamedBytes
	if !r.Stream && (r.Operation == Chat || r.Operation == Responses) {
		// The whole envelope is a cheap upper bound. Count actual content only if an estimate is needed.
		visible = int64(len(out.Output))
	}
	maxIn, maxOut := tokenCeilings(r, visible)
	var in, total int64
	var invalidIn, invalidOut bool
	for _, part := range u.Measurements {
		if part.Unit != "token" {
			continue
		}
		q, ok := new(big.Rat).SetString(part.Quantity)
		valid := ok && q.IsInt() && q.Sign() >= 0 && q.Num().IsInt64()
		if strings.HasPrefix(part.Component, "output") {
			if !valid || q.Num().Int64() > maxOut-total {
				invalidOut = true
			} else {
				total += q.Num().Int64()
			}
		} else {
			if !valid || q.Num().Int64() > maxIn-in {
				invalidIn = true
			} else {
				in += q.Num().Int64()
			}
		}
	}
	if u.InputTokens != "" {
		n, ok := new(big.Rat).SetString(u.InputTokens)
		invalidIn = invalidIn || !ok || n.Sign() < 0 || !n.IsInt() || n.Cmp(big.NewRat(maxIn, 1)) > 0
	}
	if !invalidIn && !invalidOut {
		return
	}
	out.PartialUsage = true
	u.Origin = "invalid_provider_count"
	u.Measurements = slices.Clone(u.Measurements)
	if invalidIn {
		u.InputTokens = ""
		u.CacheWriteFallback = nil
		u.Omitted = append(u.Omitted, "input")
	}
	if invalidOut {
		u.Omitted = append(u.Omitted, "output")
	}
	positive := false
	for i, part := range u.Measurements {
		output := strings.HasPrefix(part.Component, "output")
		if part.Unit == "token" && (output && invalidOut || !output && invalidIn) {
			u.Measurements[i].Quantity = "0"
			continue
		}
		if q, ok := new(big.Rat).SetString(part.Quantity); ok && q.Sign() > 0 {
			positive = true
		}
	}
	u.Evidence, _ = json.Marshal(map[string]any{"omitted": u.Omitted, "origin": u.Origin})
	u.Reliable = positive
}

// Complete only missing counters on a successful text response. Keep known
// quantities and price components (including cache writes) byte-for-byte.
func RepairPartialUsage(c Capability, r Request, out Result, streamedBytes int64) Usage {
	u := out.Usage
	if c.Billing == nil || len(u.Omitted) == 0 || out.ProviderError || out.TaskFailed || out.State != "completed" || (r.Operation != Chat && r.Operation != Responses) {
		return u
	}
	estimate := FallbackUsage(c, r, Result{State: "completed", Output: out.Output, Usage: u}, streamedBytes)
	if !estimate.Reliable || estimate.Source != EstimatedUsage {
		return u
	}
	applied := false
	u.Measurements = slices.Clone(u.Measurements)
	for i, p := range u.Measurements {
		dir := "input"
		if strings.HasPrefix(p.Component, "output") {
			dir = "output"
		}
		if !slices.Contains(u.Omitted, dir) {
			continue
		}
		for _, v := range estimate.Measurements {
			if v.Component == p.Component && v.Unit == p.Unit && v.Quantity != "0" {
				u.Measurements[i] = v
				if dir == "input" {
					u.InputTokens = estimate.InputTokens
				}
				applied = true
				break
			}
		}
	}
	if applied {
		u.Source = EstimatedUsage
		u.Reliable = true
		u.Evidence, _ = json.Marshal(map[string]any{"estimated_directions": u.Omitted, "estimate": json.RawMessage(estimate.Evidence), "origin": u.Origin})
	}
	return u
}

func validCount(v gjson.Result, ceiling int64) (int64, bool) {
	if v.Type != gjson.Number {
		return 0, false
	}
	n, e := strconv.ParseInt(v.Raw, 10, 64)
	return n, e == nil && n >= 0 && n <= ceiling
}
