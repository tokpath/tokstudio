package modelruntime

import (
	"encoding/json"

	"github.com/maximhq/bifrost/core/providers/gemini"
	"github.com/maximhq/bifrost/core/schemas"
)

func geminiProviderBody(response any) any {
	switch v := response.(type) {
	case *schemas.BifrostChatResponse:
		if v != nil {
			return v.ExtraFields.RawResponse
		}
	case *schemas.BifrostResponsesResponse:
		if v != nil {
			return v.ExtraFields.RawResponse
		}
	case *schemas.BifrostStreamChunk:
		if v == nil {
			return nil
		}
		if v.BifrostChatResponse != nil {
			return v.BifrostChatResponse.ExtraFields.RawResponse
		}
		if v.BifrostResponsesStreamResponse != nil {
			return v.BifrostResponsesStreamResponse.ExtraFields.RawResponse
		}
	}
	return nil
}

// The native response keeps Gemini's tool signatures and protocol fields. The
// typed SDK response continues to supply the trusted usage measurements.
func geminiNativeOutput(response any, model string) json.RawMessage {
	var raw []byte
	switch v := geminiProviderBody(response).(type) {
	case string:
		raw = []byte(v)
	case json.RawMessage:
		raw = v
	case []byte:
		raw = v
	case map[string]any:
		// Gemini's synchronous adapter decodes the captured JSON into a map.
		var err error
		raw, err = json.Marshal(v)
		if err != nil {
			return nil
		}
	}
	if len(raw) == 0 {
		return nil
	}
	var native gemini.GenerateContentResponse
	if json.Unmarshal(raw, &native) != nil ||
		len(native.Candidates) == 0 && native.PromptFeedback == nil && native.UsageMetadata == nil {
		return nil
	}
	native.ModelVersion = model
	body, err := json.Marshal(&native)
	if err != nil {
		return nil
	}
	return body
}

func geminiNativeEvents(events []Event, response *schemas.BifrostStreamChunk, model string) []Event {
	body := geminiNativeOutput(response, model)
	if len(body) == 0 {
		// Bifrost sometimes emits several projected deltas for the same
		// Gemini frame. The raw payload is attached to exactly one delta.
		return nil
	}
	if len(events) == 0 {
		return []Event{{Data: body, NativeBody: body}}
	}
	event := events[0]
	event.NativeBody = body
	return []Event{event}
}

func geminiNativeDeliverable(body json.RawMessage) bool {
	var native gemini.GenerateContentResponse
	if json.Unmarshal(body, &native) != nil {
		return false
	}
	for _, candidate := range native.Candidates {
		if candidate == nil || candidate.Content == nil {
			continue
		}
		for _, part := range candidate.Content.Parts {
			if part != nil && (part.Text != "" || part.FunctionCall != nil || part.FunctionResponse != nil ||
				part.InlineData != nil || part.FileData != nil || part.ExecutableCode != nil || part.CodeExecutionResult != nil) {
				return true
			}
		}
	}
	return false
}
