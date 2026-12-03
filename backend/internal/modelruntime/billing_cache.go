package modelruntime

import (
	"encoding/json"
	"math/big"
	"strings"
	"time"
)

type cacheWriteFacts struct {
	total *big.Rat
	byTTL map[time.Duration]*big.Rat
}

func cacheWriteDuration(field string) (time.Duration, bool) {
	for _, format := range []struct{ prefix, suffix string }{
		{"cached_write_tokens_", ""},
		{"ttl_", "_tokens"},
		{"ephemeral_", "_input_tokens"},
	} {
		value, hasPrefix := strings.CutPrefix(field, format.prefix)
		value, hasSuffix := strings.CutSuffix(value, format.suffix)
		if hasPrefix && hasSuffix {
			duration, err := time.ParseDuration(value)
			return duration, err == nil && duration > 0
		}
	}
	return 0, false
}

func cacheTokenCount(details map[string]any, keys ...string) (*big.Rat, bool) {
	var count *big.Rat
	for _, key := range keys {
		if value, exists := details[key]; exists {
			q, ok := numeric(value)
			if !ok || !q.IsInt() || count != nil && q.Cmp(count) != 0 {
				return nil, false
			}
			count = q
		}
	}
	return count, true
}

func readCacheWriteFacts(details map[string]any, fromRaw bool) cacheWriteFacts {
	total, valid := cacheTokenCount(details, "cached_write_tokens", "cache_write_tokens", "cache_creation_input_tokens")
	if !valid {
		return cacheWriteFacts{}
	}
	if total != nil && total.Sign() == 0 {
		if fromRaw {
			return cacheWriteFacts{total: total}
		}
		// Bifrost can serialize a missing write counter as zero.
		total = nil
	}
	out := cacheWriteFacts{total: total}
	split := map[time.Duration]*big.Rat{}
	for _, key := range []string{"cached_write_token_details", "cache_write_tokens_details", "cache_creation"} {
		if details[key] == nil {
			continue
		}
		values, ok := details[key].(map[string]any)
		if !ok {
			return out
		}
		for field, value := range values {
			ttl, recognized := cacheWriteDuration(field)
			if !recognized {
				continue
			}
			q, ok := numeric(value)
			if !ok || !q.IsInt() {
				return out
			}
			if previous := split[ttl]; previous != nil && previous.Cmp(q) != 0 {
				return out
			}
			split[ttl] = q
		}
	}
	sum := new(big.Rat)
	for _, q := range split {
		sum.Add(sum, q)
	}
	if total == nil {
		// A reported bucket establishes that quantity even if the provider
		// omits aggregate writes or other buckets.
		total = sum
	}
	if sum.Cmp(total) > 0 {
		return out
	}
	return cacheWriteFacts{total: total, byTTL: split}
}

func meterCacheWrites(item BillingItem, writes cacheWriteFacts, r Request, input *big.Rat, facts map[string]*big.Rat) *big.Rat {
	if writes.total == nil || writes.total.Sign() == 0 || input.Cmp(writes.total) < 0 {
		return nil
	}
	if item.Modality != "all" {
		kinds := sources(r).kinds()
		// Cache counters from these providers measure the entire prompt. A
		// mixed prompt needs a modality split before writes can be attributed.
		if len(kinds) != 1 || kinds[0] != item.Modality {
			return nil
		}
	}
	input.Sub(input, writes.total)
	if len(item.CacheWrite) == 1 && item.CacheWrite[0] == "all" {
		facts[item.CacheWriteKey("all")] = writes.total
		return nil
	}
	unmatched := new(big.Rat).Set(writes.total)
	for _, ttl := range item.CacheWrite {
		duration, _ := time.ParseDuration(ttl)
		if q := writes.byTTL[duration]; q != nil {
			facts[item.CacheWriteKey(ttl)] = q
			unmatched.Sub(unmatched, q)
		}
	}
	return unmatched
}

func nativeTokenDetails(body map[string]any, joinedChatFrames bool, anthropic *anthropicCacheEvidence) map[string]any {
	extra, _ := body["extra_fields"].(map[string]any)
	if text, ok := extra["raw_response"].(string); ok && joinedChatFrames {
		// Bifrost joins the finish and usage frames on its final Chat chunk.
		frames := strings.Split(text, "\n\n")
		for i := len(frames) - 1; i >= 0; i-- {
			var frame map[string]any
			decoder := json.NewDecoder(strings.NewReader(frames[i]))
			decoder.UseNumber()
			if decoder.Decode(&frame) == nil {
				if details := standardTokenDetails(frame); details != nil {
					return details
				}
			}
		}
		return nil
	}
	native := nativeBody(body)
	if details := standardTokenDetails(native); details != nil {
		return details
	}
	anthropic.observe(native)
	return nil
}

func standardTokenDetails(body map[string]any) map[string]any {
	if nested, ok := body["response"].(map[string]any); ok {
		body = nested
	}
	usage, _ := body["usage"].(map[string]any)
	if _, ok := numeric(usage["total_tokens"]); !ok {
		// Anthropic's native input count excludes both cache counters. The
		// SDK already folds those counts in and preserves its write buckets.
		return nil
	}
	if details, ok := usage["prompt_tokens_details"].(map[string]any); ok {
		return details
	}
	if details, ok := usage["input_tokens_details"].(map[string]any); ok {
		return details
	}
	return map[string]any{}
}

// Anthropic reports uncached input separately. Bifrost folds the cache counters
// into input, using the write breakdown when the aggregate is zero or absent.
type anthropicCacheEvidence struct {
	input, writes, split *big.Rat
	compaction           bool
}

func (e *anthropicCacheEvidence) observe(native map[string]any) {
	switch native["type"] {
	case "message_start":
		native, _ = native["message"].(map[string]any)
	case "message", "message_delta":
	default:
		return
	}
	usage, _ := native["usage"].(map[string]any)
	if _, exists := usage["input_tokens"]; exists {
		e.input, _ = cacheTokenCount(usage, "input_tokens")
	}
	if _, exists := usage["cache_creation_input_tokens"]; exists {
		e.writes, _ = cacheTokenCount(usage, "cache_creation_input_tokens")
	}
	if raw, exists := usage["cache_creation"]; exists {
		split, _ := raw.(map[string]any)
		e.split = new(big.Rat)
		for _, field := range []string{"ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens"} {
			count, _ := cacheTokenCount(split, field)
			if count != nil {
				e.split.Add(e.split, count)
			}
		}
	}
	if iterations, _ := usage["iterations"].([]any); len(iterations) > 0 {
		e.compaction = false
		for _, raw := range iterations {
			if iteration, ok := raw.(map[string]any); ok && iteration["type"] == "compaction" {
				e.compaction = true
				break
			}
		}
	}
}

func (e anthropicCacheEvidence) correctWriteZero(tokens *tokenFacts) bool {
	if e.writes == nil || e.writes.Sign() != 0 || e.split == nil || e.split.Sign() == 0 {
		return true
	}
	if e.input == nil || e.compaction {
		return false
	}
	verified := new(big.Rat).Add(e.input, tokens.cache)
	if tokens.input.Cmp(verified) != 0 {
		inferred := new(big.Rat).Add(verified, e.split)
		if tokens.cacheWrites.total == nil || tokens.cacheWrites.total.Cmp(e.split) != 0 || tokens.input.Cmp(inferred) != 0 {
			return false
		}
		tokens.input = verified
	}
	tokens.cacheWrites = cacheWriteFacts{total: new(big.Rat)}
	return true
}
