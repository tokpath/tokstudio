package modelruntime

import (
	"encoding/json"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

// withBilledChatReasoning copies the response when the reported total proves
// that completion tokens exclude the separately reported reasoning tokens.
func withBilledChatReasoning(chat *schemas.BifrostChatResponse) *schemas.BifrostChatResponse {
	if chat == nil || chat.Usage == nil || chat.Usage.CompletionTokensDetails == nil {
		return chat
	}
	usage := chat.Usage
	if usage.PromptTokens == 0 && !usage.PromptTokensExplicitZero ||
		usage.CompletionTokens == 0 && !usage.CompletionTokensExplicitZero ||
		usage.Estimation != nil && (usage.Estimation.Prompt || usage.Estimation.Completion) {
		return chat
	}
	reasoning := usage.CompletionTokensDetails.ReasoningTokens
	output, ok := billedChatOutputTokens(usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens, reasoning)
	if !ok || output == usage.CompletionTokens {
		return chat
	}

	billed := *usage
	billed.CompletionTokens = output
	details := *usage.CompletionTokensDetails
	image := 0
	if details.ImageTokens != nil {
		image = *details.ImageTokens
	}
	// Adjust an explicit text count only when the modality details account
	// for exactly the originally reported completion tokens.
	remaining := usage.CompletionTokens - details.AudioTokens
	if details.TextTokens > 0 && details.AudioTokens >= 0 && image >= 0 && remaining >= image && details.TextTokens == remaining-image {
		details.TextTokens += reasoning
		billed.CompletionTokensDetails = &details
	}
	measured := *chat
	measured.Usage = &billed
	return &measured
}

func billedChatOutputTokens(prompt, completion, total, reasoning int) (int, bool) {
	if prompt < 0 || completion < 0 || total < prompt || reasoning < 0 {
		return 0, false
	}
	output := total - prompt
	return output, reasoning <= output && (output == completion || output-completion == reasoning)
}

type chatWireUsage struct {
	Prompt     *int `json:"prompt_tokens"`
	Completion *int `json:"completion_tokens"`
	Total      *int `json:"total_tokens"`
	Reasoning  int  `json:"reasoning_tokens"`
	Details    struct {
		Reasoning int `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

func (u *chatWireUsage) complete() bool {
	return u != nil && u.Prompt != nil && u.Completion != nil && u.Total != nil
}

func (u *chatWireUsage) matches(usage *schemas.BifrostLLMUsage) bool {
	reasoning := u.Details.Reasoning
	if reasoning == 0 {
		reasoning = u.Reasoning
	}
	output, ok := billedChatOutputTokens(*u.Prompt, *u.Completion, *u.Total, reasoning)
	return ok && *u.Prompt == usage.PromptTokens && *u.Total == usage.TotalTokens && output == usage.CompletionTokens &&
		(reasoning == 0 || reasoning == usage.CompletionTokensDetails.ReasoningTokens)
}

func (s *billingStream) chatMeteringChunk(chunk *schemas.BifrostStreamChunk) (*schemas.BifrostStreamChunk, bool) {
	chat := chunk.BifrostChatResponse
	if chat == nil {
		return chunk, false
	}
	if chat.ExtraFields.RawResponseFormat == schemas.RawResponseFormatOpenAIChatCompletionChunk {
		s.chatWireSeen = true
		raw, _ := chat.ExtraFields.RawResponse.(string)
		if strings.Contains(raw, `"usage"`) || strings.Contains(raw, `\u`) {
			gjson.ForEachLine(raw, func(frame gjson.Result) bool {
				native := frame.Get("usage")
				if !native.IsObject() {
					return true
				}
				if s.chatWireUsage != nil || native.Get("completion_tokens_details.reasoning_tokens").Int() > 0 || native.Get("reasoning_tokens").Int() > 0 {
					var usage chatWireUsage
					if json.Unmarshal([]byte(native.Raw), &usage) != nil {
						usage = chatWireUsage{}
					}
					s.chatWireUsage = &usage
				}
				return true
			})
		}
	}

	measured := withBilledChatReasoning(chat)
	usage := chat.Usage
	terminalReasoning := s.chatWireSeen && usage != nil && usage.CompletionTokensDetails != nil && usage.CompletionTokensDetails.ReasoningTokens > 0
	if terminalReasoning {
		// Bifrost merges counters across frames and may raise total_tokens.
		// Check one complete provider frame against those accumulated counts.
		if !s.chatWireUsage.complete() {
			return chunk, terminalReasoning
		}
		if !s.chatWireUsage.matches(measured.Usage) {
			unverified := *chat
			unverified.Usage = nil
			measured = &unverified
		}
	}
	if measured == chat {
		return chunk, terminalReasoning
	}
	copy := *chunk
	copy.BifrostChatResponse = measured
	return &copy, terminalReasoning
}
