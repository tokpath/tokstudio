package modelruntime

import "math/big"

func (c Capability) countsImages() bool {
	return c.Operation.IsImage() && c.Billing != nil && c.Billing.Has("output", "image", "images")
}

// A provider can omit its total while still reporting usable text counters.
// Keep the native cache breakdown when the SDK's image schema omits it.
func countedImageTokens(body map[string]any) tokenFacts {
	fields, _ := body["usage"].(map[string]any)
	if native, ok := nativeBody(body)["usage"].(map[string]any); ok {
		fields = native
	}
	var f tokenFacts
	f.input, _ = cacheTokenCount(fields, "input_tokens", "prompt_tokens")
	f.inputDetails, _ = fields["input_tokens_details"].(map[string]any)
	if f.inputDetails == nil {
		f.inputDetails, _ = fields["prompt_tokens_details"].(map[string]any)
	}
	f.output, _ = cacheTokenCount(fields, "output_tokens", "completion_tokens")
	f.outputDetails, _ = fields["output_tokens_details"].(map[string]any)
	if f.outputDetails == nil {
		f.outputDetails, _ = fields["completion_tokens_details"].(map[string]any)
	}
	total, _ := cacheTokenCount(fields, "total_tokens")
	f.inputVerified = f.input != nil && total != nil && total.Cmp(f.input) >= 0
	f.cacheWrites = readCacheWriteFacts(f.inputDetails, true)
	cached, ok := cacheTokenCount(f.inputDetails, "cached_tokens", "cached_read_tokens")
	if !ok {
		return f
	}
	if cached == nil {
		breakdown, _ := f.inputDetails["cached_tokens_details"].(map[string]any)
		cached, ok = cacheTokenCount(breakdown, "text_tokens")
		if !ok {
			return f
		}
	}
	if cached == nil {
		cached = new(big.Rat)
	}
	f.cache = cached
	return f
}

func (f tokenFacts) imageTextPart(direction string, r Request, body map[string]any) (*big.Rat, *big.Rat) {
	if direction == "output" {
		// The aggregate also contains image tokens, already priced by count.
		text, ok := cacheTokenCount(f.outputDetails, "text_tokens")
		if !ok || text != nil && f.output != nil && text.Cmp(f.output) > 0 {
			return nil, nil
		}
		if text == nil {
			text = new(big.Rat)
		}
		return text, nil
	}
	// A text-only breakdown cannot be used as the total for another modality.
	if f.input == nil {
		f.input, _ = cacheTokenCount(f.inputDetails, "text_tokens")
	}
	value, cached := f.part("input", "text", r, body)
	if value == nil || !value.IsInt() || cached == nil || !cached.IsInt() || cached.Cmp(value) > 0 {
		return nil, nil
	}
	return value, cached
}
