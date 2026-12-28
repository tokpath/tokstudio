package modelruntime

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

func TestWireSelection(t *testing.T) {
	for _, tt := range []struct {
		protocol  NativeProtocol
		op        Operation
		adapter   string
		endpoints []NativeProtocol
		want      bool
	}{
		{ProtocolOpenAIChat, Chat, "openai", nil, true},
		{ProtocolOpenAIChat, Responses, "openai", nil, false},
		{ProtocolOpenAIResponses, Responses, "anthropic", nil, false},
		{ProtocolOpenAIResponses, Responses, "anthropic", []NativeProtocol{ProtocolOpenAIResponses}, true},
		{ProtocolAnthropicMessages, Chat, "openai", nil, false},
		{ProtocolAnthropicMessages, Chat, "openai", []NativeProtocol{ProtocolAnthropicMessages}, true},
		{ProtocolAnthropicMessages, Responses, "anthropic", nil, true},
		{ProtocolGeminiGenerateContent, Chat, "gemini", nil, true},
		{ProtocolGeminiGenerateContent, Chat, "openai", nil, false},
		{ProtocolOpenAIImage, Image, "openai", nil, true},
		{ProtocolImageEdit, ImageEdit, "openai", nil, true},
		{ProtocolElevenLabsSpeech, Speech, "elevenlabs", nil, true},
	} {
		r := Request{Operation: tt.op}
		if err := r.SetNativeBody(tt.protocol, []byte(`{"model":"name"}`)); err != nil {
			t.Fatal(err)
		}
		if r.CanPassThrough(tt.adapter, tt.op, tt.endpoints) != tt.want {
			t.Fatal(tt)
		}
	}
	if ValidNativeProtocols([]NativeProtocol{ProtocolOpenAIChat, ProtocolOpenAIChat}) || ValidNativeProtocols([]NativeProtocol{"*"}) {
		t.Fatal("unvalidated protocol")
	}
}

func TestSanitizeNativeAndSDKEnvelopes(t *testing.T) {
	body := json.RawMessage(`{"type":"response.completed","extra_fields":{"raw_response":"private"},"provider":"private","response":{"model":"private","modelVersion":"private","response_headers":{"x-key":"private"},"usage":{"input_tokens":1,"cost_in_usd_ticks":50,"provider":"private"},"id":"resp_123","output":[{"type":"function_call","call_id":"call_1","arguments":"{\"provider\":\"keep\"}"}]},"message":{"model":"private","debug":"private","content":"keep provider text"}}`)
	for _, f := range []func() (json.RawMessage, error){
		func() (json.RawMessage, error) { return directOutput(body, "public") },
		func() (json.RawMessage, error) { return publicOutput(body, "public") },
	} {
		result, e := f()
		if e != nil || strings.Contains(string(result), "private") || strings.Contains(string(result), "cost_in_usd_ticks") {
			t.Fatalf("%s %v", result, e)
		}
		for path, want := range map[string]string{"response.output.0.arguments": `{"provider":"keep"}`, "response.output.0.call_id": "call_1", "response.id": "resp_123", "response.model": "public", "message.content": "keep provider text", "response.usage.input_tokens": "1", "response.modelVersion": "public"} {
			if got := gjson.GetBytes(result, path).String(); got != want {
				t.Fatalf("%s: %s", path, got)
			}
		}
	}
	if _, e := directOutput([]byte(`{"message":{"error":{"message":"secret"}}}`), "public"); e == nil || strings.Contains(e.Error(), "secret") {
		t.Fatal(e)
	}
	if !containsImageLink([]byte(`{"data":[{"b64_json":"abc"},{"url":"https://example.com/a"}]}`)) {
		t.Fatal("link after inline image missed")
	}
	if strings.Contains(string(publicVideo([]byte(`{"id":"internal","videos":[{"url":"secret"}],"status":"completed"}`), "public")), "secret") {
		t.Fatal("internal video location")
	}
}

func TestPublicEnvelopeKeepsUsageWithoutUpstreamDiagnostics(t *testing.T) {
	body := json.RawMessage(`{
		"usage":{"usage_source":"private","usage_semantic":"estimated","output_tokens":2720,
			"completion_tokens_details":{"image_tokens":2720,"usageSource":"private"}},
		"billing_usage":{"cache_read_tokens":10,"backend":"private"},
		"data":[{"b64_json":"aW1n","upstreamProvider":"private"}],
		"response":{"id":"resp_1","output":[{"internal_chat_message_metadata_passthrough":{"deployment":"private"}}],
			"metadata":{"openai_chatgpt_moderation_metadata":{"channel":"private"},"customer":"foo"}},
		"message":{"diagnostics":{"service":"private"},"content":[{"type":"text","text":"usage_source"},
			{"type":"tool_use","id":"call_1","input":{"usage_source":"client"}}]},
		"timing_metrics":{"engine":"private"},"access_programs":{"route":"private"},
		"usageMetadata":{"promptTokenCount":9,"usage-source":"private"},
		"candidates":[{"content":{"parts":[{"thoughtSignature":"keep"}]}}]
	}`)
	for _, render := range []func() (json.RawMessage, error){
		func() (json.RawMessage, error) { return directOutput(body, "public") },
		func() (json.RawMessage, error) { return publicOutput(body, "public") },
	} {
		raw, err := render()
		if err != nil || strings.Contains(string(raw), "private") {
			t.Fatalf("technical fields escaped: %s %v", raw, err)
		}
		for path, want := range map[string]string{
			"usage.usage_semantic": "estimated", "usage.output_tokens": "2720",
			"usage.completion_tokens_details.image_tokens": "2720", "billing_usage.cache_read_tokens": "10",
			"usageMetadata.promptTokenCount": "9", "data.0.b64_json": "aW1n", "response.id": "resp_1",
			"response.metadata.customer": "foo", "message.content.0.text": "usage_source",
			"message.content.1.input.usage_source": "client", "candidates.0.content.parts.0.thoughtSignature": "keep",
		} {
			if got := gjson.GetBytes(raw, path).String(); got != want {
				t.Fatalf("%s = %q, want %q", path, got, want)
			}
		}
	}
}

func TestResponseMetadataBoundaries(t *testing.T) {
	body := []byte(`{"model":"upstream","metadata":{"providerName":"private","customer":"kept","status":"failed"},"choices":[{"provider":"private","message":{"model":"private","provider_metadata":{"endpoint":"private"},"tool_calls":[{"id":"tool-1","function":{"arguments":"keep"}}]},"delta":{"providerRequestId":"private"}}],"data":[{"upstreamUrl":"private","b64_json":"keep"}],"candidates":[{"content":{"parts":[{"thoughtSignature":"keep","functionCall":{"args":{"provider":"customer value"}}}]}}]}`)
	raw, e := directOutput(body, "public")
	if e != nil || strings.Contains(string(raw), "private") {
		t.Fatal(string(raw), e)
	}
	for path, want := range map[string]string{"model": "public", "metadata.customer": "kept", "choices.0.message.model": "public", "data.0.b64_json": "keep", "candidates.0.content.parts.0.functionCall.args.provider": "customer value", "candidates.0.content.parts.0.thoughtSignature": "keep"} {
		if gjson.GetBytes(raw, path).String() != want {
			t.Fatal(path, string(raw))
		}
	}
}
