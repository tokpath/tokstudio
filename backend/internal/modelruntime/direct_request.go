package modelruntime

import (
	"bytes"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/url"
	"strings"

	providerutils "github.com/maximhq/bifrost/core/providers/utils"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
)

// The queue is private and encrypted. Only the worker needs the original
// protocol and upload bytes; they never belong in public DTOs or usage rows.
type queuedRequest struct {
	Request
	Wire        json.RawMessage `json:"wire,omitempty"`
	Form        []byte          `json:"form,omitempty"`
	ContentType string          `json:"content_type,omitempty"`
}

func (r Request) MarshalQueued() ([]byte, error) {
	return json.Marshal(queuedRequest{r, r.nativeBody, r.multipartBody, r.multipartType})
}
func (r *Request) UnmarshalQueued(body []byte) error {
	var q queuedRequest
	if err := json.Unmarshal(body, &q); err != nil {
		return err
	}
	*r = q.Request
	r.SetMultipart(q.ContentType, q.Form)
	if len(q.Wire) > 0 {
		return r.SetNativeBody(protocolForOperation(r.Operation), q.Wire)
	}
	return nil
}
func (r *Request) SetMultipart(contentType string, raw []byte) {
	r.multipartType, r.multipartBody = contentType, raw
}

func prepareDirectBody(a Attempt, r Request) ([]byte, error) {
	fields, err := nativeObject(r.nativeBody)
	if err != nil {
		return nil, err
	}
	if err = validateNativeControls(r.nativeProtocol, fields); err != nil {
		return nil, err
	}
	if r.nativeProtocol == ProtocolGeminiGenerateContent {
		return r.nativeBody, nil
	}
	model := "model"
	if r.nativeProtocol == ProtocolElevenLabsSpeech {
		model = "model_id"
	}
	body, err := providerutils.SetJSONField(bytes.Clone(r.nativeBody), model, a.UpstreamModel)
	if err != nil {
		return nil, ErrInvalidRequest
	}
	return body, nil
}

// Preserve file bytes, field order and additional form parameters. The same
// validated boundary is used so the Content-Type remains valid.
func (r Request) mappedForm(model string) ([]byte, error) {
	_, params, err := mime.ParseMediaType(r.multipartType)
	if err != nil || params["boundary"] == "" {
		return nil, ErrInvalidRequest
	}
	reader := multipart.NewReader(bytes.NewReader(r.multipartBody), params["boundary"])
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if writer.SetBoundary(params["boundary"]) != nil {
		return nil, ErrInvalidRequest
	}
	found := false
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, ErrInvalidRequest
		}
		target, err := writer.CreatePart(part.Header)
		if err != nil {
			return nil, ErrInvalidRequest
		}
		if part.FormName() == "model" {
			if found || part.FileName() != "" {
				return nil, ErrInvalidRequest
			}
			found = true
			_, err = io.WriteString(target, model)
		} else {
			_, err = io.Copy(target, part)
		}
		if err != nil {
			return nil, ErrInvalidRequest
		}
	}
	if !found || writer.Close() != nil {
		return nil, ErrInvalidRequest
	}
	return body.Bytes(), nil
}

var directPaths = map[NativeProtocol]string{
	ProtocolOpenAIChat: "/chat/completions", ProtocolOpenAIResponses: "/responses",
	ProtocolOpenAIEmbedding: "/embeddings", ProtocolOpenAIImage: "/images/generations",
	ProtocolImageEdit: "/images/edits", ProtocolTranscription: "/audio/transcriptions",
	ProtocolOpenAISpeech: "/audio/speech", ProtocolVideo: "/videos",
	ProtocolAnthropicMessages: "/messages",
}

func directRequest(a Attempt, r Request, base *url.URL, body []byte) (schemas.ModelProvider, *schemas.BifrostPassthroughRequest, error) {
	provider := schemas.OpenAI
	path := directPaths[r.nativeProtocol]
	prefix := strings.TrimRight(base.EscapedPath(), "/")
	if a.BaseURL != "" {
		// Legacy routes store a fully resolved supplier endpoint.
		for _, suffix := range directPaths {
			if strings.HasSuffix(prefix, suffix) {
				prefix = strings.TrimSuffix(prefix, suffix)
				break
			}
		}
	}
	version := ProviderAPIVersion(prefix)
	if version != "" {
		prefix = strings.TrimSuffix(prefix, "/"+version)
	}
	if version == "" || a.Provider == "gemini" && r.nativeProtocol != ProtocolGeminiGenerateContent {
		version = "v1"
	}
	req := &schemas.BifrostPassthroughRequest{Model: a.UpstreamModel, Method: "POST", Body: body, SafeHeaders: map[string]string{"Content-Type": "application/json"}}
	switch r.nativeProtocol {
	case ProtocolAnthropicMessages:
		provider = schemas.Anthropic
	case ProtocolGeminiGenerateContent:
		provider = schemas.Gemini
		if a.Provider != "gemini" || ProviderAPIVersion(base.Path) == "" {
			version = "v1beta"
		}
		name := strings.TrimPrefix(a.UpstreamModel, "models/")
		if name == "" || strings.ContainsAny(name, "/?#\\") || name == "." || name == ".." {
			return "", nil, ErrInvalidRequest
		}
		path = "/models/" + url.PathEscape(name)
		if r.Stream {
			path += ":streamGenerateContent"
			req.RawQuery = "alt=sse"
		} else {
			path += ":generateContent"
		}
	case ProtocolElevenLabsSpeech:
		provider = schemas.Elevenlabs
		voice := gjson.GetBytes(r.Params, "voice").String()
		if voice == "" || strings.ContainsAny(voice, "/?#\\") || voice == "." || voice == ".." {
			return "", nil, ErrInvalidRequest
		}
		path = "/text-to-speech/" + url.PathEscape(voice)
	default:
		if path == "" {
			return "", nil, ErrUnsupported
		}
		req.UpstreamURL = base.Scheme + "://" + base.Host
	}
	if len(r.multipartBody) > 0 {
		mapped, err := r.mappedForm(a.UpstreamModel)
		if err != nil {
			return "", nil, err
		}
		req.Body = mapped
		req.SafeHeaders["Content-Type"] = r.multipartType
	}
	req.Path = prefix + "/" + version + path
	return provider, req, nil
}
