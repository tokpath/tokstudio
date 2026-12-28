package modelruntime

import (
	"encoding/json"
	"slices"
	"strconv"

	"github.com/tidwall/gjson"
)

// EstimatedUsage is intentionally distinguishable from a provider token count.
// No reservation amount, configured maximum or requested number of results is
// ever substituted for metered output.
const EstimatedUsage = "estimated_output"

// TextBytes counts delivered content on the wire. For streaming APIs count
// only deltas, not the cumulative message repeated at the end of a stream.
func TextBytes(raw []byte, stream bool) int64 {
	if len(raw) == 0 {
		return 0
	}
	var size int64
	add := func(v gjson.Result) {
		if v.Type == gjson.String {
			size += int64(len(v.String()))
		}
	}
	count := func(v gjson.Result) {
		add(v.Get("text"))
		add(v.Get("thinking"))
		add(v.Get("partial_json"))
		add(v.Get("arguments"))
		add(v.Get("reasoning_content"))
		content := v.Get("content")
		add(content)
		if content.IsArray() {
			for _, part := range content.Array() {
				add(part.Get("text"))
				if part.Get("type").String() == "tool_use" {
					size += int64(len(part.Get("input").Raw))
				}
				size += int64(len(part.Get("functionCall.args").Raw))
			}
		}
		for _, call := range v.Get("tool_calls").Array() {
			add(call.Get("function.arguments"))
		}
	}
	body := gjson.ParseBytes(raw)
	for _, choice := range body.Get("choices").Array() {
		if stream {
			count(choice.Get("delta"))
		} else {
			count(choice.Get("message"))
		}
	}
	for _, item := range body.Get("candidates").Array() {
		for _, part := range item.Get("content.parts").Array() {
			add(part.Get("text"))
			if part.Get("type").String() == "tool_use" {
				size += int64(len(part.Get("input").Raw))
			}
			size += int64(len(part.Get("functionCall.args").Raw))
		}
	}
	if stream {
		switch body.Get("type").String() {
		case "response.output_text.delta", "response.function_call_arguments.delta", "response.reasoning_summary_text.delta":
			add(body.Get("delta"))
		case "content_block_delta":
			count(body.Get("delta"))
		}
	} else {
		count(body)
		for _, item := range body.Get("output").Array() {
			count(item)
		}
	}
	return size
}

// Recover aggregate counters from successful replies when the upstream
// did not split them by modality. Never infer an image's tokens from its file
// size. Known text alone can be estimated conservatively using UTF-8 bytes.
func FallbackUsage(c Capability, r Request, out Result, streamedBytes int64) Usage {
	unknown := Usage{Source: "unknown"}
	if c.Billing == nil || out.State != "completed" || out.ProviderError || out.TaskFailed {
		return unknown
	}
	text := streamedBytes
	if !r.Stream {
		text = TextBytes(out.Output, false)
	}
	layout := sources(r)
	var inputBytes int64
	for _, s := range layout.text {
		inputBytes += int64(len(s))
	}
	maxIn, maxOut := tokenCeilings(r, text)
	tokenCount := func(v gjson.Result) (int64, bool) { return validCount(v, 1<<30) }
	wire := gjson.GetBytes(out.Output, "usage")
	input, hasInput := tokenCount(wire.Get("input_tokens"))
	output, hasOutput := tokenCount(wire.Get("output_tokens"))
	if !hasInput {
		input, hasInput = tokenCount(wire.Get("prompt_tokens"))
	}
	if !hasOutput {
		output, hasOutput = tokenCount(wire.Get("completion_tokens"))
	}
	// A partially populated success can carry SDK-generated counters. Never
	// relabel them as upstream observations when recovering the other side.
	if wire.Get("estimation.prompt").Bool() || slices.Contains(out.Usage.Omitted, "input") || input > maxIn {
		hasInput = false
	}
	if wire.Get("estimation.completion").Bool() || slices.Contains(out.Usage.Omitted, "output") || output > maxOut {
		hasOutput = false
	}
	if text <= 0 && !hasOutput {
		if hasInput && input > 0 && (r.Operation == Chat || r.Operation == Responses) && out.Usage.Origin != "invalid_provider_count" && !slices.Contains(out.Usage.Omitted, "output") && output <= maxOut {
			m := directMeter{raw: out.Output}
			if u := m.failedUsage(Attempt{Capability: c}, r, nil); u.Reliable {
				u.Origin = "provider_partial_usage"
				return u
			}
		}
		return unknown
	}
	if !hasInput {
		inputBytes += layout.toolHistoryRunes
		for _, key := range []string{"tools", "instructions", "system"} {
			inputBytes += int64(len(gjson.GetBytes(r.Params, key).Raw))
		}
		input = (inputBytes + 3) / 4
	}
	if !hasOutput {
		output = (text + 3) / 4
	}
	if input+output <= 0 {
		return unknown
	}
	quantities := map[string]int64{}
	for _, direction := range []string{"input", "output"} {
		items := c.Billing.Items(direction)
		for _, item := range items {
			if item.Template != "tokens" {
				return unknown
			}
		}
		if len(items) == 0 {
			continue
		}
		total := input
		if direction == "output" {
			total = output
		}
		if len(items) == 1 {
			if items[0].Modality != "text" && items[0].Modality != "all" && !r.Operation.IsImage() {
				return unknown
			}
			quantities[items[0].Key(direction)] = total
			continue
		}
		if !r.Operation.IsImage() {
			return unknown
		}
		var imageKey, textKey string
		for _, item := range items {
			switch item.Modality {
			case "text":
				textKey = item.Key(direction)
			case "image":
				imageKey = item.Key(direction)
			default:
				return unknown
			}
		}
		if textKey == "" || imageKey == "" {
			return unknown
		}
		if direction == "output" {
			quantities[imageKey] = total
			continue
		}
		if len(layout.images) == 0 {
			quantities[textKey] = total
			continue
		}
		textPart := min(total, (inputBytes+3)/4)
		quantities[textKey], quantities[imageKey] = textPart, total-textPart
	}
	// If a reliable cached fraction is available do not charge full input for it.
	if hasInput && len(c.Billing.Input) == 1 {
		item := c.Billing.Input[0]
		for _, key := range []string{"prompt_tokens_details.cached_tokens", "input_tokens_details.cached_tokens", "prompt_tokens_details.cached_read_tokens"} {
			if cached, ok := tokenCount(wire.Get(key)); ok && cached <= input {
				quantities[item.Key("input")] -= cached
				quantities[item.cacheReadKey()] = cached
				break
			}
		}
	}
	result := Usage{Source: EstimatedUsage, Reliable: true, InputTokens: strconv.FormatInt(input, 10)}
	for _, part := range c.Billing.Components(c.Operation) {
		result.Measurements = append(result.Measurements, Measurement{Component: part.Key, Unit: part.Unit, Quantity: strconv.FormatInt(quantities[part.Key], 10)})
	}
	result.Evidence, _ = json.Marshal(map[string]any{"output_text_bytes": text, "reported_input": hasInput, "reported_output": hasOutput})
	return result
}
