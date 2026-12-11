package modelruntime

import (
	"encoding/json"
	"strings"
)

type streamOutput struct {
	Content     string
	Text        string
	Refusal     string
	Reasoning   string
	Thinking    string
	PartialJSON string `json:"partial_json"`
	Name        string
	Arguments   string
	Audio       struct{ Data, Transcript string }
	Images      []json.RawMessage
	ToolCalls   []struct{ Function, Custom streamToolOutput } `json:"tool_calls"`
}

type streamToolOutput struct{ Name, Arguments, Input string }

func (o streamOutput) present() bool {
	if o.Content != "" || o.Text != "" || o.Refusal != "" || o.Reasoning != "" || o.Thinking != "" ||
		o.PartialJSON != "" || o.Name != "" || o.Arguments != "" || o.Audio.Data != "" || o.Audio.Transcript != "" || len(o.Images) > 0 {
		return true
	}
	for _, call := range o.ToolCalls {
		if call.Function != (streamToolOutput{}) || call.Custom != (streamToolOutput{}) {
			return true
		}
	}
	return false
}

type responseOutputItem struct {
	Name, Arguments, Input, Result string
	Content                        []streamOutput
}

func (o responseOutputItem) present() bool {
	if o.Name != "" || o.Arguments != "" || o.Input != "" || o.Result != "" {
		return true
	}
	for _, part := range o.Content {
		if part.present() {
			return true
		}
	}
	return false
}

// HasDeliverableOutput examines the actual emitted frame. A stream header,
// role, finish reason, usage-only frame, or image preview is not proof of a
// result for settlement recovery.
func (e Event) HasDeliverableOutput() bool {
	if len(e.NativeBody) > 0 {
		return geminiNativeDeliverable(e.NativeBody)
	}
	var frame struct {
		Type, Text, Refusal, Arguments, Input, Audio, URL string
		B64Image                                          string `json:"b64_json"`
		Delta                                             json.RawMessage
		Choices                                           []struct{ Delta streamOutput }
		ContentBlock                                      streamOutput `json:"content_block"`
		Part                                              streamOutput
		Item                                              responseOutputItem
		Response                                          struct{ Output []responseOutputItem }
	}
	if json.Unmarshal(e.Data, &frame) != nil {
		return false
	}
	for _, choice := range frame.Choices {
		if choice.Delta.present() {
			return true
		}
	}
	switch frame.Type {
	case "content_block_start":
		return frame.ContentBlock.present()
	case "content_block_delta":
		var delta streamOutput
		return json.Unmarshal(frame.Delta, &delta) == nil && delta.present()
	case "image_generation.completed", "image_edit.completed":
		return frame.B64Image != "" || frame.URL != ""
	case "speech.audio.delta", "speech.audio.done":
		return frame.Audio != ""
	case "response.output_item.added", "response.output_item.done":
		return frame.Item.present()
	case "response.content_part.added", "response.content_part.done":
		return frame.Part.present()
	case "response.completed", "response.incomplete":
		for _, item := range frame.Response.Output {
			if item.present() {
				return true
			}
		}
	case "response.output_text.done", "response.refusal.done", "transcript.text.done":
		return frame.Text != "" || frame.Refusal != ""
	case "response.function_call_arguments.done", "response.custom_tool_call_input.done":
		return frame.Arguments != "" || frame.Input != ""
	default:
		if strings.HasPrefix(frame.Type, "response.") && strings.HasSuffix(frame.Type, ".delta") || frame.Type == "transcript.text.delta" {
			var delta string
			return json.Unmarshal(frame.Delta, &delta) == nil && delta != ""
		}
	}
	return false
}
