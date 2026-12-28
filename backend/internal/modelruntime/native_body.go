package modelruntime

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	providerutils "github.com/maximhq/bifrost/core/providers/utils"
	"github.com/maximhq/bifrost/core/schemas"
)

// NativeProtocol identifies the protocol used by the HTTP caller.
type NativeProtocol string

const (
	ProtocolOpenAIChat            NativeProtocol = "openai_chat"
	ProtocolOpenAIResponses       NativeProtocol = "openai_responses"
	ProtocolAnthropicMessages     NativeProtocol = "anthropic_messages"
	ProtocolGeminiGenerateContent NativeProtocol = "gemini_generate_content"
)

// NativeBodyFor returns a copy of the request body for the matching protocol.
func (r Request) NativeBodyFor(protocol NativeProtocol) json.RawMessage {
	if r.nativeProtocol == protocol {
		return bytes.Clone(r.nativeBody)
	}
	return nil
}

// SetNativeBody records a validated provider-protocol body alongside the
// canonical input and parameters used by routing and metering.
func (r *Request) SetNativeBody(protocol NativeProtocol, body []byte) error {
	if protocol == "" {
		return ErrInvalidRequest
	}
	if _, err := nativeObject(body); err != nil {
		return err
	}
	r.nativeProtocol, r.nativeBody = protocol, bytes.Clone(body)
	return nil
}

// SetDirectBody records a protocol extension with no equivalent in the
// portable request. Its projection is for admission and metering only.
func (r *Request) SetDirectBody(protocol NativeProtocol, body []byte) error {
	fields, err := nativeObject(body)
	if err != nil || validateNativeControls(protocol, fields) != nil {
		return ErrInvalidRequest
	}
	r.nativeProtocol, r.nativeBody, r.directOnly = protocol, bytes.Clone(body), true
	return nil
}
func (r Request) RequiresDirect() bool { return r.directOnly }

// nativeObject rejects ambiguous top-level keys before a request can be
// interpreted differently by the admission parser and upstream.
func nativeObject(body []byte) (map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	if opening, err := decoder.Token(); err != nil || opening != json.Delim('{') {
		return nil, ErrInvalidRequest
	}
	fields := map[string]json.RawMessage{}
	seen := map[string]bool{}
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok || seen[strings.ToLower(name)] {
			return nil, ErrInvalidRequest
		}
		var value json.RawMessage
		if decoder.Decode(&value) != nil {
			return nil, ErrInvalidRequest
		}
		seen[strings.ToLower(name)] = true
		fields[name] = value
	}
	if closing, err := decoder.Token(); err != nil || closing != json.Delim('}') {
		return nil, ErrInvalidRequest
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, ErrInvalidRequest
	}
	return fields, nil
}

func (r Request) ConversionError() error { return r.conversionErr }

// SupportsProtocolFor reports whether the admitted projection can be sent on
// a particular upstream. Some native fields have no equivalent in the bridge.
func (r Request) SupportsProtocolFor(provider string) bool {
	if r.conversionErr == nil {
		return true
	}
	return nativeTextRoute(Attempt{Provider: provider}, r)
}

func nativeTextRoute(a Attempt, r Request) bool {
	switch r.nativeProtocol {
	case ProtocolOpenAIChat:
		return r.Operation == Chat && (a.Provider == "openai" || a.Provider == "openrouter")
	case ProtocolOpenAIResponses:
		return r.Operation == Responses && (a.Provider == "openai" || a.Provider == "openrouter")
	case ProtocolAnthropicMessages:
		return r.ClientProtocol == Messages && a.Provider == "anthropic" && (r.Operation == Chat || r.Operation == Responses)
	case ProtocolGeminiGenerateContent:
		return a.Provider == "gemini" && (r.Operation == Chat || r.Operation == Responses)
	default:
		return false
	}
}

func prepareNativeBody(a Attempt, r Request) ([]byte, error) {
	if a.Direct {
		if r.Operation == VideoRetrieve || r.Operation == VideoDownload {
			return nil, nil
		}
		if len(r.nativeBody) == 0 {
			return nil, ErrUnsupported
		}
		return prepareDirectBody(a, r)
	}
	if !r.SupportsProtocolFor(a.Provider) {
		return nil, ErrUnsupported
	}
	if len(r.nativeBody) == 0 || len(r.WebSocketInput) > 0 ||
		!nativeTextRoute(a, r) && !nativeMediaRoute(r.nativeProtocol, a, r) {
		return nil, nil
	}
	fields, err := nativeObject(r.nativeBody)
	if err != nil {
		return nil, err
	}
	if err := validateNativeControls(r.nativeProtocol, fields); err != nil {
		return nil, err
	}
	if nativeNeedsTypedConversion(r.nativeProtocol, fields) {
		if r.conversionErr != nil {
			return nil, r.conversionErr
		}
		return nil, nil
	}
	if r.nativeProtocol == ProtocolGeminiGenerateContent {
		// Gemini selects the model and streaming mode in the verified URL.
		return r.nativeBody, nil
	}
	modelField := "model"
	if r.nativeProtocol == ProtocolElevenLabsSpeech {
		modelField = "model_id"
	}
	body, err := providerutils.SetJSONField(r.nativeBody, modelField, a.UpstreamModel)
	if err != nil {
		return nil, ErrInvalidRequest
	}
	if r.Stream || fields["stream"] != nil {
		body, err = providerutils.SetJSONField(body, "stream", r.Stream)
		if err != nil {
			return nil, ErrInvalidRequest
		}
	}
	if r.nativeProtocol == ProtocolOpenAIChat && r.Stream {
		if options := fields["stream_options"]; options != nil {
			options, err := nativeObject(options)
			if err != nil {
				return nil, err
			}
			for name := range options {
				if compactFieldName(name) == "includeusage" && name != "include_usage" {
					return nil, ErrInvalidRequest
				}
			}
		}
		body, err = providerutils.SetJSONField(body, "stream_options.include_usage", true)
		if err != nil {
			return nil, ErrInvalidRequest
		}
	}
	return body, nil
}

func validateNativeControls(protocol NativeProtocol, fields map[string]json.RawMessage) error {
	for key, value := range fields {
		switch compactFieldName(key) {
		case "model":
			if key != "model" || protocol == ProtocolGeminiGenerateContent || protocol == ProtocolElevenLabsSpeech {
				return ErrInvalidRequest
			}
		case "modelid":
			if key != "model_id" || protocol != ProtocolElevenLabsSpeech {
				return ErrInvalidRequest
			}
		case "stream":
			if key != "stream" || protocol == ProtocolGeminiGenerateContent || protocol == ProtocolElevenLabsSpeech {
				return ErrInvalidRequest
			}
		case "streamoptions":
			if key != "stream_options" {
				return ErrInvalidRequest
			}
		case "store", "background":
			if string(value) != "false" {
				return unsupportedField(key)
			}
		case "fallbacks", "fallbackmodels", "models", "route", "provider", "apikey", "authorization",
			"headers", "baseurl", "extraparams", "previousresponseid", "fallbackcredittoken":
			return unsupportedField(key)
		case "maxtokens", "maxcompletiontokens", "maxoutputtokens", "n":
			if key != "max_tokens" && key != "max_completion_tokens" && key != "max_output_tokens" && key != "n" {
				return ErrInvalidRequest
			}
		}
	}
	return nil
}

// Stateful/provider-managed features and separately metered tools keep the
// SDK's established validation, conversion and metering path.
func nativeNeedsTypedConversion(protocol NativeProtocol, fields map[string]json.RawMessage) bool {
	for key := range fields {
		switch compactFieldName(key) {
		case "conversation", "thread", "cachedcontent", "container", "prompt", "promptid", "plugins", "preset", "transforms":
			if key != "prompt" || protocol != ProtocolOpenAIImage {
				return true
			}
		}
	}
	if protocol != ProtocolOpenAIChat && protocol != ProtocolOpenAIResponses {
		return false
	}
	var tools []struct{ Type string }
	_ = json.Unmarshal(fields["tools"], &tools)
	var choice struct{ Type string }
	_ = json.Unmarshal(fields["tool_choice"], &choice)
	for _, tool := range append(tools, choice) {
		if tool.Type == "image_generation" || tool.Type == "video_generation" {
			return true
		}
	}
	return false
}

func chatNeedsFileResolution(messages []schemas.ChatMessage) bool {
	for _, message := range messages {
		if message.Content == nil {
			continue
		}
		for _, part := range message.Content.ContentBlocks {
			if file := part.File; file != nil && file.FileURL != nil && strings.HasPrefix(*file.FileURL, "https://") &&
				(file.FileID == nil || *file.FileID == "") && (file.FileData == nil || *file.FileData == "") {
				return true
			}
		}
	}
	return false
}

func compactFieldName(name string) string {
	return strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(name), "_", ""), "-", "")
}

func useNativeBody(ctx *schemas.BifrostContext, body []byte) []byte {
	if len(body) > 0 {
		ctx.SetValue(schemas.BifrostContextKeyUseRawRequestBody, true)
	}
	return body
}

func decodeRequestFields(raw json.RawMessage, dst any, native bool) error {
	if !native {
		return DecodePreserved(raw, dst)
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("%w: invalid SDK schema", ErrInvalidRequest)
	}
	return nil
}
