package modelruntime

import (
	"encoding/json"
	"math"
	"strconv"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

// Interrupted stream counters can contain both measured and locally
// tokenized directions. Only the former are proof of billable work.
func interruptedCounts(response any) *schemas.BifrostLLMUsage {
	raw := llmTokenUsage(response)
	switch v := response.(type) {
	case *schemas.BifrostResponsesResponse:
		if v != nil && v.Usage != nil && v.Usage.Estimation != nil {
			raw = v.Usage.ToBifrostLLMUsage()
		}
	case *schemas.BifrostStreamChunk:
		if v != nil && v.BifrostResponsesStreamResponse != nil {
			resp := v.BifrostResponsesStreamResponse.Response
			if resp != nil && resp.Usage != nil && resp.Usage.Estimation != nil {
				raw = resp.Usage.ToBifrostLLMUsage()
			}
		}
	}
	if raw != nil && raw.Estimation != nil && (raw.Estimation.Prompt || raw.Estimation.Completion) {
		return raw
	}
	return nil
}

// NormalizeBifrostFailure processes only counters, never the provider's
// message or untrusted price. The result remains a failed attempt even when
// a nonzero part of its usage can be settled.
func NormalizeBifrostFailure(a Attempt, r Request, out Result, f *schemas.BifrostError) (Result, error) {
	if f != nil && (!out.Usage.Reliable || len(out.Usage.Omitted) > 0 || out.Usage.Source == EstimatedUsage) {
		u := errorUsage(a, r, f.ExtraFields.BilledUsage, "bifrost_billed_usage")
		// An HTTP failure can bypass the SDK's normal body handler.
		// Look at an actual vendor reply only, not a synthetic SDK message.
		if !u.Reliable && !f.IsBifrostError {
			wire := f.ExtraFields.NativeErrorResponse
			if len(wire) == 0 {
				switch raw := f.ExtraFields.RawResponse.(type) {
				case json.RawMessage:
					wire = raw
				case []byte:
					wire = raw
				case string:
					wire = []byte(raw)
				case map[string]any:
					if usage, ok := raw["usage"]; ok {
						wire, _ = json.Marshal(map[string]any{"usage": usage})
					}
				}
			}
			if len(wire) > 0 {
				m := directMeter{}
				m.observe(wire)
				out.PartialUsage = out.PartialUsage || usageInError(wire, nil)
				u = m.failedUsage(a, r, nil)
			}
		}
		if u.Reliable && (!out.Usage.Reliable || len(u.Omitted) == 0 || out.Usage.Source == EstimatedUsage) {
			out.Usage = u
		}
	}
	return executionFailure(out, f)
}

func errorUsage(a Attempt, r Request, raw *schemas.BifrostLLMUsage, origin string) Usage {
	c := a.Capability
	if raw == nil {
		return Usage{}
	}
	if c.Operation == Transcription && raw.AudioSeconds != nil && *raw.AudioSeconds > 0 && !math.IsInf(*raw.AudioSeconds, 0) && c.Billing != nil {
		parts := c.Billing.Components(c.Operation)
		if len(parts) == 1 && parts[0].Unit == "second" {
			q := strconv.FormatFloat(*raw.AudioSeconds, 'f', -1, 64)
			return Usage{Reliable: true, Source: "provider_usage", Origin: origin, Measurements: []Measurement{{Component: parts[0].Key, Unit: "second", Quantity: q}}}
		}
	}
	if c.Operation != Chat && c.Operation != Responses && c.Operation != Embedding {
		return Usage{}
	}
	// The request itself can prove an input size but not that it was processed.
	if c.Billing != nil {
		for _, part := range c.Billing.Components(c.Operation) {
			if part.Unit != "token" {
				return Usage{}
			}
		}
	}
	v := *raw
	if v.PromptTokens < 0 || v.CompletionTokens < 0 || v.TotalTokens < 0 || v.CompletionTokens > math.MaxInt-v.PromptTokens {
		return Usage{}
	}
	if v.Estimation != nil {
		if v.Estimation.Prompt {
			v.PromptTokens, v.PromptTokensExplicitZero, v.PromptTokensDetails = 0, false, nil
		}
		if v.Estimation.Completion {
			v.CompletionTokens, v.CompletionTokensExplicitZero, v.CompletionTokensDetails = 0, false, nil
		}
		if v.Estimation.Prompt || v.Estimation.Completion {
			v.TotalTokens = 0
		}
		v.Estimation = nil
	}
	if v.PromptTokens == 0 && v.CompletionTokens == 0 {
		return Usage{}
	}
	var omitted []string
	if v.PromptTokens == 0 && !v.PromptTokensExplicitZero {
		omitted = append(omitted, "input")
	}
	if v.CompletionTokens == 0 && !v.CompletionTokensExplicitZero && c.Operation != Embedding {
		omitted = append(omitted, "output")
	}
	// Never infer a missing direction by subtracting it from the aggregate.
	if v.TotalTokens == 0 || len(omitted) > 0 {
		if v.TotalTokens > 0 && v.TotalTokens < v.PromptTokens+v.CompletionTokens {
			return Usage{}
		}
		v.TotalTokens = v.PromptTokens + v.CompletionTokens
	}
	u := (&directMeter{}).usage(a, r, &schemas.BifrostPassthroughUsage{LLMUsage: &v})
	if !u.Reliable {
		return Usage{}
	}
	u.Origin, u.Omitted = origin, omitted
	if v.PromptTokens == 0 && !v.PromptTokensExplicitZero {
		u.InputTokens = ""
	}
	// Store only metering facts, not SDK-internal fields or supplier messages.
	u.Evidence, _ = json.Marshal(u.Measurements)
	return u
}

// Never use an unitemized report for billing or send another paid request
// just because a particular vendor's counters are not understood.
func usageInError(body []byte, sdk *schemas.BifrostPassthroughUsage) bool {
	if sdk != nil && sdk.LLMUsage != nil && hasReportedUsage(sdk.LLMUsage) {
		return true
	}
	for _, node := range gjson.GetManyBytes(body, "usage", "response.usage", "usageMetadata", "message.usage") {
		if !node.IsObject() {
			continue
		}
		// Empty or all-zero counters are common on outright rejections.
		report := false
		node.ForEach(func(_, v gjson.Result) bool {
			report = v.Type != gjson.Null && (v.Type != gjson.Number || v.Float() != 0)
			return !report
		})
		if report {
			return true
		}
	}
	return false
}

func hasReportedUsage(u *schemas.BifrostLLMUsage) bool {
	return u != nil && (u.PromptTokens > 0 || u.CompletionTokens > 0 || u.TotalTokens > 0 ||
		u.AudioSeconds != nil && *u.AudioSeconds > 0 || u.SearchUnits != nil && *u.SearchUnits > 0)
}

// An HTTP or SSE error envelope may be the sole source of metering counters.
// A final valid stream meter takes precedence over an incomplete error.
func (m *directMeter) failedUsage(a Attempt, r Request, sdk *schemas.BifrostPassthroughUsage) Usage {
	if len(m.images) > 0 {
		return m.usage(a, r, sdk)
	}
	if sdk != nil && sdk.LLMUsage != nil {
		if u := errorUsage(a, r, sdk.LLMUsage, "passthrough_usage"); u.Reliable {
			return u
		}
	}
	var wire struct {
		Usage *schemas.BifrostLLMUsage `json:"usage"`
	}
	if json.Unmarshal(m.raw, &wire) == nil && wire.Usage != nil {
		if u := errorUsage(a, r, wire.Usage, "error_response"); u.Reliable {
			return u
		}
	}
	if a.Capability.Operation == Responses {
		var native struct {
			Usage *schemas.ResponsesResponseUsage `json:"usage"`
		}
		if json.Unmarshal(m.raw, &native) == nil && native.Usage != nil {
			return errorUsage(a, r, native.Usage.ToBifrostLLMUsage(), "error_response")
		}
	}
	return Usage{}
}

// A job's top-level seconds describes the order, even on failure. Only a
// counter in the terminal usage object is evidence of a partial rendering.
func failedVideoUsage(a Attempt, r Request, body []byte) Usage {
	p := a.Capability.Billing
	if p == nil || !p.Has("output", "video", "seconds") {
		return Usage{}
	}
	var wire struct {
		Usage struct {
			Seconds      json.Number `json:"seconds"`
			VideoSeconds json.Number `json:"video_seconds"`
		} `json:"usage"`
		Size string `json:"size"`
	}
	if json.Unmarshal(body, &wire) != nil {
		return Usage{}
	}
	quantity := wire.Usage.VideoSeconds
	if quantity == "" {
		quantity = wire.Usage.Seconds
	}
	value, ok := numeric(quantity)
	if !ok || value.Sign() <= 0 {
		return Usage{}
	}
	u := Usage{Source: "provider_usage", Origin: "video_task_usage"}
	var key string
	for _, item := range p.Output {
		if item.Modality != "video" || item.Template != "seconds" {
			continue
		}
		selector := r.Params
		if len(item.Variants) > 0 && wire.Size != "" {
			var params map[string]json.RawMessage
			if json.Unmarshal(selector, &params) != nil || params == nil {
				return Usage{}
			}
			var requested string
			_ = json.Unmarshal(params["size"], &requested)
			if requested != "" && requested != "auto" && requested != wire.Size {
				return Usage{}
			}
			params["size"], _ = json.Marshal(wire.Size)
			selector, _ = json.Marshal(params)
		}
		selected, err := item.SelectVariant(selector)
		if err != nil {
			return Usage{}
		}
		key = item.Key("output")
		if selected != "" {
			key += ":" + selected
		}
	}
	for _, component := range p.Components(Video) {
		q := "0"
		if component.Key == key {
			q = value.FloatString(24)
			u.Reliable = true
		} else {
			u.Omitted = append(u.Omitted, component.Key)
		}
		u.Measurements = append(u.Measurements, Measurement{Component: component.Key, Unit: component.Unit, Quantity: q})
	}
	return u
}
