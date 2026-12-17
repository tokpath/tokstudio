package portal

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	geminiprovider "github.com/maximhq/bifrost/core/providers/gemini"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

const supplierProbePrompt = "Reply OK."
const supplierMediaPrompt = "A blue square."

func supplierMediaOperation(operation modelruntime.Operation) bool {
	switch operation {
	case modelruntime.Image, modelruntime.ImageEdit, modelruntime.Speech, modelruntime.Transcription, modelruntime.Video:
		return true
	default:
		return false
	}
}

func supplierProbeSupported(adapter string, operation modelruntime.Operation) bool {
	switch adapter {
	case "anthropic":
		return operation == modelruntime.Chat
	case "elevenlabs":
		return operation == modelruntime.Speech || operation == modelruntime.Transcription
	case "gemini":
		return operation != modelruntime.Responses
	case "openrouter":
		return operation != modelruntime.Image && operation != modelruntime.ImageEdit && operation != modelruntime.Video
	case "openai":
		return true
	default:
		return false
	}
}

type supplierProbe struct {
	path, contentType string
	body              []byte
	response          string
	preflightStatus   int
}

func jsonSupplierProbe(path, expected string, body any) supplierProbe {
	raw, _ := json.Marshal(body)
	return supplierProbe{path: path, contentType: "application/json", body: raw, response: expected}
}

func multipartSupplierProbe(path, expected string, fields map[string]string, fileField, fileName string, file []byte) supplierProbe {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range fields {
		_ = writer.WriteField(key, value)
	}
	if fileField != "" {
		part, _ := writer.CreateFormFile(fileField, fileName)
		_, _ = part.Write(file)
	}
	_ = writer.Close()
	return supplierProbe{path: path, contentType: writer.FormDataContentType(), body: body.Bytes(), response: expected}
}

func supplierTextMessage(prompt string) []map[string]string {
	return []map[string]string{{"role": "user", "content": prompt}}
}

func (s *supplierHTTP) verificationRequest(ctx context.Context, model string, operation modelruntime.Operation) (supplierProbe, string) {
	switch s.adapter {
	case "anthropic":
		return jsonSupplierProbe("/messages", "content", map[string]any{
			"model": model, "max_tokens": 16, "messages": supplierTextMessage(supplierProbePrompt),
		}), ""
	case "gemini":
		return geminiSupplierProbe(model, operation), ""
	case "elevenlabs":
		if operation == modelruntime.Transcription {
			return multipartSupplierProbe("/speech-to-text", "text", map[string]string{"model_id": model}, "file", "sample.wav", supplierProbeAudio()), ""
		}
		if schemas.IsElevenlabsSoundModel(model) {
			return jsonSupplierProbe("/sound-generation", "audio", map[string]any{
				"model_id": model, "text": "A soft click.", "duration_seconds": 0.5,
			}), ""
		}
		voice, code, status := s.supplierVoice(ctx)
		if code != "" {
			return supplierProbe{preflightStatus: status}, code
		}
		return jsonSupplierProbe("/text-to-speech/"+voice, "audio", map[string]string{"model_id": model, "text": "Hi."}), ""
	default:
		return openAISupplierProbe(model, operation, s.baseURL), ""
	}
}

func openAISupplierProbe(model string, operation modelruntime.Operation, base string) supplierProbe {
	body := map[string]any{"model": model}
	switch operation {
	case modelruntime.Chat:
		body["messages"] = supplierTextMessage(supplierProbePrompt)
		if strings.HasPrefix(base, "https://api.openai.com/") || strings.HasPrefix(model, "gpt-5") || strings.HasPrefix(model, "o1") || strings.HasPrefix(model, "o3") || strings.HasPrefix(model, "o4") {
			body["max_completion_tokens"] = 16
		} else {
			body["max_tokens"] = 16
		}
		return jsonSupplierProbe("/chat/completions", "choices", body)
	case modelruntime.Responses:
		body["input"], body["max_output_tokens"] = supplierProbePrompt, 16
		return jsonSupplierProbe("/responses", "output", body)
	case modelruntime.Embedding:
		body["input"] = "A"
		return jsonSupplierProbe("/embeddings", "embedding", body)
	case modelruntime.Image:
		body["prompt"], body["n"] = supplierMediaPrompt, 1
		if strings.HasPrefix(model, "gpt-image") {
			body["size"], body["quality"] = "1024x1024", "low"
		} else if model == "dall-e-2" {
			body["size"] = "256x256"
		}
		return jsonSupplierProbe("/images/generations", "image", body)
	case modelruntime.ImageEdit:
		fields := map[string]string{"model": model, "prompt": "Make the square blue.", "n": "1"}
		if strings.HasPrefix(model, "gpt-image") {
			fields["size"], fields["quality"] = "1024x1024", "low"
		} else if model == "dall-e-2" {
			fields["size"] = "256x256"
		}
		return multipartSupplierProbe("/images/edits", "image", fields, "image", "sample.png", supplierProbeImage())
	case modelruntime.Speech:
		body["input"], body["voice"], body["response_format"] = "Hi.", "alloy", "wav"
		return jsonSupplierProbe("/audio/speech", "audio", body)
	case modelruntime.Transcription:
		return multipartSupplierProbe("/audio/transcriptions", "text", map[string]string{"model": model}, "file", "sample.wav", supplierProbeAudio())
	case modelruntime.Video:
		return multipartSupplierProbe("/videos", "video", map[string]string{"model": model, "prompt": supplierMediaPrompt, "seconds": "4", "size": "720x1280"}, "", "", nil)
	default:
		return supplierProbe{}
	}
}

func geminiSupplierProbe(model string, operation modelruntime.Operation) supplierProbe {
	path := "/models/" + model
	parts := []map[string]any{{"text": supplierProbePrompt}}
	body := map[string]any{"contents": []any{map[string]any{"role": "user", "parts": parts}}}
	switch operation {
	case modelruntime.Chat:
		body["generationConfig"] = map[string]any{"maxOutputTokens": 16}
		return jsonSupplierProbe(path+":generateContent", "candidates", body)
	case modelruntime.Embedding:
		return jsonSupplierProbe(path+":batchEmbedContents", "embeddings", map[string]any{
			"requests": []any{map[string]any{"model": "models/" + model, "content": map[string]any{"parts": []any{map[string]string{"text": "A"}}}}},
		})
	case modelruntime.Image, modelruntime.ImageEdit:
		if schemas.IsImagenModel(model) && operation == modelruntime.ImageEdit {
			body := geminiprovider.ToImagenImageEditRequest(&schemas.BifrostImageEditRequest{
				Model: model, Input: &schemas.ImageEditInput{Prompt: "Make the square blue.", Images: []schemas.ImageInput{{Image: supplierProbeImage()}}},
				Params: &schemas.ImageEditParameters{N: schemas.Ptr(1)},
			})
			return jsonSupplierProbe(path+":predict", "predictions", body)
		}
		if schemas.IsImagenModel(model) {
			return jsonSupplierProbe(path+":predict", "predictions", map[string]any{
				"instances": []any{map[string]string{"prompt": supplierMediaPrompt}}, "parameters": map[string]int{"sampleCount": 1},
			})
		}
		parts[0]["text"] = supplierMediaPrompt
		if operation == modelruntime.ImageEdit {
			parts = append(parts, supplierInlinePart("image/png", supplierProbeImage()))
			body["contents"] = []any{map[string]any{"role": "user", "parts": parts}}
		}
		body["generationConfig"] = map[string]any{"responseModalities": []string{"IMAGE"}}
		return jsonSupplierProbe(path+":generateContent", "inline_image", body)
	case modelruntime.Speech:
		parts[0]["text"] = "Hi."
		body["generationConfig"] = map[string]any{
			"responseModalities": []string{"AUDIO"},
			"speechConfig":       map[string]any{"voiceConfig": map[string]any{"prebuiltVoiceConfig": map[string]string{"voiceName": "Kore"}}},
		}
		return jsonSupplierProbe(path+":generateContent", "inline_audio", body)
	case modelruntime.Transcription:
		parts[0]["text"] = "Transcribe the audio."
		parts = append(parts, supplierInlinePart("audio/wav", supplierProbeAudio()))
		body["contents"] = []any{map[string]any{"role": "user", "parts": parts}}
		body["generationConfig"] = map[string]any{"maxOutputTokens": 16}
		return jsonSupplierProbe(path+":generateContent", "candidates", body)
	case modelruntime.Video:
		return jsonSupplierProbe(path+":predictLongRunning", "video", map[string]any{
			"instances":  []any{map[string]string{"prompt": supplierMediaPrompt}},
			"parameters": map[string]any{"durationSeconds": 4, "sampleCount": 1, "resolution": "720p"},
		})
	default:
		return supplierProbe{}
	}
}

func supplierInlinePart(mimeType string, data []byte) map[string]any {
	return map[string]any{"inlineData": map[string]string{"mimeType": mimeType, "data": base64.StdEncoding.EncodeToString(data)}}
}

func supplierProbeImage() []byte {
	src := image.NewRGBA(image.Rect(0, 0, 256, 256))
	draw.Draw(src, src.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	var buf bytes.Buffer
	_ = png.Encode(&buf, src)
	return buf.Bytes()
}

func supplierProbeAudio() []byte {
	const bytesPerSecond = 32000
	out := make([]byte, 44+bytesPerSecond)
	copy(out, "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(out)-8))
	copy(out[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(out[16:20], 16)
	binary.LittleEndian.PutUint16(out[20:22], 1)
	binary.LittleEndian.PutUint16(out[22:24], 1)
	binary.LittleEndian.PutUint32(out[24:28], 16000)
	binary.LittleEndian.PutUint32(out[28:32], bytesPerSecond)
	binary.LittleEndian.PutUint16(out[32:34], 2)
	binary.LittleEndian.PutUint16(out[34:36], 16)
	copy(out[36:], "data")
	binary.LittleEndian.PutUint32(out[40:44], bytesPerSecond)
	return out
}

func (s *supplierHTTP) supplierVoice(ctx context.Context) (string, string, int) {
	res, err := s.request(ctx, http.MethodGet, "/voices", nil, nil, "", 1<<20)
	if code := supplierVerificationFailure(res.status, err); code != "" {
		return "", code, res.status
	}
	var payload struct {
		Voices []struct {
			VoiceID string `json:"voice_id"`
		} `json:"voices"`
	}
	if json.Unmarshal(res.body, &payload) == nil {
		for _, voice := range payload.Voices {
			id := voice.VoiceID
			if catalog.SupplierRuntimeModel("elevenlabs", id) == id && id != "" && !strings.ContainsAny(id, "/:") && !s.containsSecret(id) {
				return id, "", res.status
			}
		}
	}
	return "", "voice_unavailable", res.status
}

func (s *supplierHTTP) verify(ctx context.Context, model string, operation modelruntime.Operation) catalog.SupplierConnectionVerification {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	status := "failed"
	probe, code := s.verificationRequest(ctx, model, operation)
	httpStatus := probe.preflightStatus
	if code == "" && probe.path == "" {
		code = "unsupported"
	}
	if code == "" {
		res, err := s.request(ctx, http.MethodPost, probe.path, nil, probe.body, probe.contentType, 6<<20)
		httpStatus = res.status
		code = supplierVerificationFailure(res.status, err)
		if code == "" {
			if supplierProbeSucceeded(probe.response, res) {
				status = "verified"
				if operation == modelruntime.Video {
					status, code = "submitted", "submission_accepted"
				}
			} else {
				code = "invalid_response"
			}
		}
	}
	return catalog.SupplierConnectionVerification{Operation: operation, Status: status, Code: code, HTTPStatus: httpStatus, CheckedAt: time.Now().UTC()}
}

func supplierVerificationFailure(status int, err error) string {
	if err == errSupplierResponse {
		return "invalid_response"
	}
	if err == context.DeadlineExceeded {
		return "timeout"
	}
	if err != nil {
		return "network_error"
	}
	switch status {
	case http.StatusUnauthorized:
		return "invalid_credential"
	case http.StatusForbidden:
		return "permission_denied"
	case http.StatusPaymentRequired:
		return "insufficient_credit"
	case http.StatusNotFound:
		return "invalid_model"
	case http.StatusMethodNotAllowed, http.StatusNotImplemented:
		return "unsupported"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout, 524:
		return "timeout"
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "invalid_request"
	}
	if status >= 500 {
		return "upstream_error"
	}
	if status < 200 || status >= 300 {
		return "http_error"
	}
	return ""
}

func supplierProbeSucceeded(expected string, res supplierHTTPResponse) bool {
	if expected == "audio" {
		return strings.HasPrefix(res.contentType, "audio/") && len(res.body) > 8
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(res.body, &fields) != nil || len(fields) == 0 || len(fields["error"]) != 0 && string(fields["error"]) != "null" {
		return false
	}
	var state string
	_ = json.Unmarshal(fields["status"], &state)
	if state == "failed" || state == "cancelled" {
		return false
	}
	switch expected {
	case "video":
		for _, key := range []string{"name", "id"} {
			var id string
			if json.Unmarshal(fields[key], &id) == nil && id != "" {
				return true
			}
		}
	case "text":
		var text *string
		return json.Unmarshal(fields[expected], &text) == nil && text != nil
	case "inline_image", "inline_audio":
		var candidates []struct {
			Content struct {
				Parts []struct {
					Inline struct{ MIMEType, Data string } `json:"inlineData"`
				} `json:"parts"`
			} `json:"content"`
		}
		if json.Unmarshal(fields["candidates"], &candidates) != nil {
			return false
		}
		for _, candidate := range candidates {
			for _, part := range candidate.Content.Parts {
				if part.Inline.Data != "" && strings.HasPrefix(part.Inline.MIMEType, strings.TrimPrefix(expected, "inline_")+"/") {
					return true
				}
			}
		}
	default:
		key := expected
		var evidence []string
		switch expected {
		case "choices":
			evidence = []string{"message"}
		case "content":
			evidence = []string{"text"}
		case "candidates":
			evidence = []string{"content"}
		case "output":
			evidence = []string{"type"}
		case "embedding":
			key, evidence = "data", []string{"embedding"}
		case "embeddings":
			evidence = []string{"values"}
		case "image":
			key, evidence = "data", []string{"url", "b64_json"}
		case "predictions":
			evidence = []string{"bytesBase64Encoded"}
		}
		var items []map[string]json.RawMessage
		if json.Unmarshal(fields[key], &items) == nil {
			for _, item := range items {
				for _, field := range evidence {
					value := string(item[field])
					if value != "" && value != "null" && value != `""` && value != "{}" && value != "[]" {
						return true
					}
				}
			}
		}
	}
	return false
}
