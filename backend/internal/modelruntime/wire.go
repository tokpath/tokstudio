package modelruntime

import (
	"slices"
	"strings"
)

// An upstream's primary protocol always remains available. Additional wire
// formats describe verified gateway endpoints, never targets supplied by clients.
func ValidNativeProtocols(ps []NativeProtocol) bool {
	for i, p := range ps {
		switch p {
		case ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolAnthropicMessages, ProtocolGeminiGenerateContent:
		default:
			return false
		}
		if slices.Contains(ps[:i], p) {
			return false
		}
	}
	return true
}

func (r Request) WireProtocol() NativeProtocol { return r.nativeProtocol }

// CanPassThrough is evaluated separately for each candidate and billing
// operation. A Chat endpoint is not interchangeable with Responses.
func (r Request) CanPassThrough(provider string, op Operation, extra []NativeProtocol) bool {
	if len(r.nativeBody) == 0 || r.nativeProtocol == "" {
		return false
	}
	openAI := provider == "openai" || provider == "openrouter"
	switch r.nativeProtocol {
	case ProtocolAnthropicMessages:
		return (op == Chat || op == Responses) && (provider == "anthropic" || slices.Contains(extra, r.nativeProtocol))
	case ProtocolGeminiGenerateContent:
		if op.IsImage() {
			return provider == "gemini" && r.GeminiImageOperation() == op
		}
		return (op == Chat || op == Responses) && (provider == "gemini" || slices.Contains(extra, r.nativeProtocol))
	case ProtocolOpenAIChat, ProtocolOpenAIResponses:
		return protocolForOperation(op) == r.nativeProtocol && (openAI || slices.Contains(extra, r.nativeProtocol))
	case ProtocolElevenLabsSpeech:
		return op == Speech && provider == "elevenlabs" && !r.Stream
	case ProtocolOpenAIEmbedding:
		return nativeMediaRoute(r.nativeProtocol, Attempt{Provider: provider}, r)
	case ProtocolTranscription:
		return openAI && op == Transcription && len(r.multipartBody) > 0
	case ProtocolOpenAISpeech:
		return openAI && op == Speech && !r.Stream
	case ProtocolOpenAIImage, ProtocolImageEdit, ProtocolVideo:
		return openAI && protocolForOperation(op) == r.nativeProtocol
	}
	return false
}

// Only protocol negotiating headers belong on the upstream request.
func (r *Request) SetAnthropicHeaders(version, beta string) error {
	if r.nativeProtocol != ProtocolAnthropicMessages {
		return ErrInvalidRequest
	}
	for _, value := range []string{version, beta} {
		if len(value) > 2048 || strings.IndexFunc(value, func(c rune) bool { return c < 32 || c > 126 }) >= 0 {
			return ErrInvalidRequest
		}
	}
	r.AnthropicVersion = version
	r.AnthropicBeta = beta
	return nil
}
