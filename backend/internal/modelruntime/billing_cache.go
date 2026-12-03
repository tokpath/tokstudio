package modelruntime

import (
	"encoding/json"
	"math/big"
	"strings"
)

type cacheWriteFacts struct {
	total     *big.Rat
	byTTL     map[string]*big.Rat
	fullSplit bool
	reported  bool
}

var cacheWriteTTLFields = map[string]string{
	"cached_write_tokens_5m":    "5m",
	"cached_write_tokens_30m":   "30m",
	"cached_write_tokens_1h":    "1h",
	"cached_write_tokens_12h":   "12h",
	"ephemeral_5m_input_tokens": "5m",
	"ephemeral_1h_input_tokens": "1h",
	"ttl_5m_tokens":             "5m",
	"ttl_30m_tokens":            "30m",
	"ttl_1h_tokens":             "1h",
	"ttl_12h_tokens":            "12h",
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

func readCacheWriteFacts(details map[string]any) cacheWriteFacts {
	total, valid := cacheTokenCount(details, "cached_write_tokens", "cache_write_tokens", "cache_creation_input_tokens")
	if !valid {
		return cacheWriteFacts{}
	}
	split := map[string]*big.Rat{}
	unrecognized := new(big.Rat)
	for _, key := range []string{"cached_write_token_details", "cache_write_tokens_details", "cache_creation"} {
		if details[key] == nil {
			continue
		}
		values, ok := details[key].(map[string]any)
		if !ok {
			return cacheWriteFacts{}
		}
		for field, value := range values {
			q, ok := numeric(value)
			if !ok || !q.IsInt() {
				return cacheWriteFacts{}
			}
			ttl, recognized := cacheWriteTTLFields[field]
			if !recognized {
				unrecognized.Add(unrecognized, q)
				continue
			}
			if previous := split[ttl]; previous != nil && previous.Cmp(q) != 0 {
				return cacheWriteFacts{}
			}
			split[ttl] = q
		}
	}
	sum := new(big.Rat)
	for _, q := range split {
		sum.Add(sum, q)
	}
	reported := total != nil || len(split) > 0
	if total == nil {
		_, has5m := split["5m"]
		_, has1h := split["1h"]
		_, has30m := split["30m"]
		_, has12h := split["12h"]
		if unrecognized.Sign() > 0 || has5m != has1h || has30m != has12h {
			return cacheWriteFacts{}
		}
		// Older providers may omit optional cache counts. A complete token
		// usage object with neither writes nor write buckets has zero writes.
		total = sum
	}
	if new(big.Rat).Add(sum, unrecognized).Cmp(total) > 0 {
		return cacheWriteFacts{}
	}
	return cacheWriteFacts{total: total, byTTL: split, fullSplit: unrecognized.Sign() == 0 && sum.Cmp(total) == 0, reported: reported}
}

func meterCacheWrites(item BillingItem, writes cacheWriteFacts, r Request, input *big.Rat, facts map[string]*big.Rat) bool {
	if item.Modality != "all" {
		kinds := sources(r).kinds()
		if !member(kinds, item.Modality) {
			return true
		}
		// Cache counters from these providers measure the entire prompt. A
		// mixed prompt needs a modality split before writes can be attributed.
		if len(kinds) > 1 && writes.total != nil && writes.total.Sign() > 0 {
			return false
		}
	}
	if writes.total == nil || input.Cmp(writes.total) < 0 {
		return false
	}
	if writes.total.Sign() == 0 {
		return true
	}
	if item.CacheWrite[0] == "all" {
		facts[item.cacheWriteKey("all")] = writes.total
	} else {
		if !writes.fullSplit {
			return false
		}
		measured := new(big.Rat)
		for _, ttl := range item.CacheWrite {
			if q := writes.byTTL[ttl]; q != nil {
				facts[item.cacheWriteKey(ttl)] = q
				measured.Add(measured, q)
			}
		}
		if measured.Cmp(writes.total) != 0 {
			return false
		}
	}
	input.Sub(input, writes.total)
	return true
}

func nativeTokenDetails(body map[string]any, joinedChatFrames bool) map[string]any {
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
	return standardTokenDetails(nativeBody(body))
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
