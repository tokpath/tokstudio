package modelruntime

import "github.com/maximhq/bifrost/core/providers/openai"

const (
	ProtocolImageEdit        NativeProtocol = "openai_image_edit"
	ProtocolTranscription    NativeProtocol = "openai_transcription"
	ProtocolVideo            NativeProtocol = "openai_video"
	ProtocolOpenAIEmbedding  NativeProtocol = "openai_embeddings"
	ProtocolOpenAIImage      NativeProtocol = "openai_image_generation"
	ProtocolOpenAISpeech     NativeProtocol = "openai_speech"
	ProtocolElevenLabsSpeech NativeProtocol = "elevenlabs_speech"
)

// These are the wire protocols of the public JSON endpoints. Multipart uploads,
// image edits and video jobs use their existing file and task adapters.
func protocolForOperation(op Operation) NativeProtocol {
	switch op {
	case Video:
		return ProtocolVideo
	case ImageEdit:
		return ProtocolImageEdit
	case Transcription:
		return ProtocolTranscription
	case Chat:
		return ProtocolOpenAIChat
	case Responses:
		return ProtocolOpenAIResponses
	case Messages:
		return ProtocolAnthropicMessages
	case Embedding:
		return ProtocolOpenAIEmbedding
	case Image:
		return ProtocolOpenAIImage
	case Speech:
		return ProtocolOpenAISpeech
	default:
		return ""
	}
}

func nativeMediaRoute(protocol NativeProtocol, a Attempt, r Request) bool {
	switch protocol {
	case ProtocolOpenAIEmbedding:
		if r.Operation != Embedding || (a.Provider != "openai" && a.Provider != "openrouter") {
			return false
		}
		// The public endpoint also accepts Bifrost's structured embedding
		// inputs, which need the SDK converter on an OpenAI wire.
		var input openai.OpenAIEmbeddingInput
		return input.UnmarshalJSON(r.Input) == nil
	case ProtocolOpenAIImage:
		return r.Operation == Image && a.Provider == "openai" && !r.Async
	case ProtocolOpenAISpeech:
		// OpenAI's streaming speech API requires stream_format=sse. The
		// SDK sets it when translating the public stream flag.
		return r.Operation == Speech && (a.Provider == "openai" || a.Provider == "openrouter") && !r.Stream
	case ProtocolElevenLabsSpeech:
		return r.Operation == Speech && a.Provider == "elevenlabs" && !r.Stream
	default:
		return false
	}
}
