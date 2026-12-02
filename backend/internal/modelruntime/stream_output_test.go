package modelruntime

import (
	"encoding/json"
	"testing"
)

func TestStreamFrameOnlyCountsDeliveredContent(t *testing.T) {
	for _, sample := range []struct {
		name, data string
		want       bool
	}{
		{"role", `{"choices":[{"delta":{"role":"assistant"}}]}`, false},
		{"usage only", `{"choices":[],"usage":{"prompt_tokens":5,"completion_tokens":2}}`, false},
		{"empty finish", `{"choices":[{"delta":{},"finish_reason":"stop"}]}`, false},
		{"text", `{"choices":[{"delta":{"content":"word"}}]}`, true},
		{"tool", `{"choices":[{"delta":{"tool_calls":[{"function":{"arguments":"{}"}}]}}]}`, true},
		{"responses delta", `{"type":"response.output_text.delta","delta":"word"}`, true},
		{"responses created", `{"type":"response.created","response":{"output":[]}}`, false},
		{"responses completed content", `{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"word"}]}]}}`, true},
		{"messages text", `{"type":"content_block_delta","delta":{"text":"word"}}`, true},
		{"speech", `{"type":"speech.audio.delta","audio":"YWJj"}`, true},
		{"transcription", `{"type":"transcript.text.delta","delta":"word"}`, true},
		{"image preview", `{"type":"image_generation.partial_image","b64_json":"YWJj"}`, false},
		{"final image", `{"type":"image_generation.completed","b64_json":"YWJj"}`, true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			got := (Event{Data: json.RawMessage(sample.data)}).HasDeliverableOutput()
			if got != sample.want {
				t.Fatalf("delivery=%t, want %t", got, sample.want)
			}
		})
	}
}
