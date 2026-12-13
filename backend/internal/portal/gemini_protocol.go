package portal

import (
	"context"
	"encoding/json"

	"github.com/maximhq/bifrost/core/providers/gemini"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

var geminiRequestFields = map[string]string{
	"contents": "contents", "systemInstruction": "systemInstruction", "system_instruction": "systemInstruction",
	"generationConfig": "generationConfig", "generation_config": "generationConfig",
	"tools": "tools", "toolConfig": "toolConfig", "tool_config": "toolConfig",
}

var geminiGenerationFields = map[string]string{
	"temperature": "temperature", "topP": "topP", "top_p": "topP",
	"maxOutputTokens": "maxOutputTokens", "max_output_tokens": "maxOutputTokens",
	"stopSequences": "stopSequences", "stop_sequences": "stopSequences",
	"candidateCount": "candidateCount", "candidate_count": "candidateCount",
	"responseMimeType": "responseMimeType", "response_mime_type": "responseMimeType",
	"responseModalities": "responseModalities", "response_modalities": "responseModalities",
}

var geminiContentFields = map[string]string{"role": "role", "parts": "parts"}

func decodeGemini(ctx context.Context, id, model string, stream bool, raw []byte) (modelruntime.Request, error) {
	fields, err := strictModelObject(raw, geminiRequestFields)
	if err != nil {
		return modelruntime.Request{}, err
	}
	var turns []json.RawMessage
	if json.Unmarshal(fields["contents"], &turns) != nil || len(turns) == 0 {
		return modelruntime.Request{}, modelruntime.ErrInvalidRequest
	}
	request := gemini.GeminiGenerationRequest{Contents: make([]gemini.Content, 0, len(turns))}
	if system, exists := fields["systemInstruction"]; exists {
		content, _, err := decodeGeminiContent(system, true)
		if err != nil {
			return modelruntime.Request{}, err
		}
		request.SystemInstruction = &content
	}
	hasToolHistory := false
	for _, turn := range turns {
		content, toolHistory, err := decodeGeminiContent(turn, false)
		if err != nil {
			return modelruntime.Request{}, err
		}
		hasToolHistory = hasToolHistory || toolHistory
		request.Contents = append(request.Contents, content)
	}
	// Gemini's Chat converter discards a trailing assistant prefill.
	if request.Contents[len(request.Contents)-1].Role == "model" {
		return modelruntime.Request{}, modelruntime.ErrUnsupported
	}
	request.GenerationConfig, err = decodeGeminiGenerationConfig(fields["generationConfig"])
	if err != nil {
		return modelruntime.Request{}, err
	}
	request.Tools, err = decodeGeminiTools(fields["tools"])
	if err != nil {
		return modelruntime.Request{}, err
	}
	request.ToolConfig, err = decodeGeminiFunctionConfig(fields["toolConfig"], len(request.Tools) > 0)
	if err != nil {
		return modelruntime.Request{}, err
	}
	converted := request.ToBifrostResponsesRequest(schemas.NewBifrostContext(ctx, schemas.NoDeadline)).ToChatRequest()
	converted.Params.Stop = request.GenerationConfig.StopSequences
	if !hasToolHistory {
		// Bifrost's Gemini converter splits text parts into separate messages.
		// Keep all the text parts belonging to a turn together.
		converted.Input = geminiTextMessages(request)
	}
	if len(converted.Input) == 0 {
		return modelruntime.Request{}, modelruntime.ErrInvalidRequest
	}
	input, err := json.Marshal(converted.Input)
	if err != nil {
		return modelruntime.Request{}, err
	}
	params, err := json.Marshal(converted.Params)
	if err != nil {
		return modelruntime.Request{}, err
	}
	result := modelruntime.Request{
		ID: id, PublicModel: model, Operation: modelruntime.Chat, Stream: stream,
		Input: input, Params: params, InputTypes: []string{"text"},
	}
	if err := result.SetNativeBody(modelruntime.ProtocolGeminiGenerateContent, raw); err != nil {
		return modelruntime.Request{}, err
	}
	return result, nil
}

func decodeGeminiContent(raw []byte, system bool) (gemini.Content, bool, error) {
	fields, err := strictModelObject(raw, geminiContentFields)
	if err != nil {
		return gemini.Content{}, false, err
	}
	var content gemini.Content
	if value, exists := fields["role"]; exists && json.Unmarshal(value, &content.Role) != nil {
		return gemini.Content{}, false, modelruntime.ErrInvalidRequest
	}
	if content.Role == "" {
		content.Role = "user"
	}
	if content.Role != "user" && (system && content.Role != "system" || !system && content.Role != "model") {
		return gemini.Content{}, false, modelruntime.ErrUnsupported
	}
	var parts []json.RawMessage
	if json.Unmarshal(fields["parts"], &parts) != nil || len(parts) == 0 {
		return gemini.Content{}, false, modelruntime.ErrInvalidRequest
	}
	hasToolHistory := false
	for _, rawPart := range parts {
		part, err := decodeGeminiPart(rawPart, content.Role, system)
		if err != nil {
			return gemini.Content{}, false, err
		}
		hasToolHistory = hasToolHistory || part.FunctionCall != nil || part.FunctionResponse != nil
		content.Parts = append(content.Parts, part)
	}
	return content, hasToolHistory, nil
}

func geminiTextMessages(request gemini.GeminiGenerationRequest) []schemas.ChatMessage {
	messages := make([]schemas.ChatMessage, 0, len(request.Contents)+1)
	if request.SystemInstruction != nil {
		messages = append(messages, geminiTextMessage(schemas.ChatMessageRoleSystem, *request.SystemInstruction))
	}
	for _, content := range request.Contents {
		role := schemas.ChatMessageRoleUser
		if content.Role == "model" {
			role = schemas.ChatMessageRoleAssistant
		}
		messages = append(messages, geminiTextMessage(role, content))
	}
	return messages
}

func geminiTextMessage(role schemas.ChatMessageRole, content gemini.Content) schemas.ChatMessage {
	message := schemas.ChatMessage{Role: role, Content: &schemas.ChatMessageContent{}}
	if len(content.Parts) == 1 {
		message.Content.ContentStr = &content.Parts[0].Text
		return message
	}
	for _, part := range content.Parts {
		message.Content.ContentBlocks = append(message.Content.ContentBlocks, schemas.ChatContentBlock{Type: schemas.ChatContentBlockTypeText, Text: &part.Text})
	}
	return message
}

func decodeGeminiGenerationConfig(raw []byte) (gemini.GenerationConfig, error) {
	var config gemini.GenerationConfig
	if len(raw) == 0 {
		return config, nil
	}
	fields, err := strictModelObject(raw, geminiGenerationFields)
	if err != nil {
		return config, err
	}
	normalized, err := json.Marshal(fields)
	if err != nil {
		return config, err
	}
	if json.Unmarshal(normalized, &config) != nil {
		return config, modelruntime.ErrInvalidRequest
	}
	if _, specified := fields["maxOutputTokens"]; specified && config.MaxOutputTokens < 1 {
		return config, modelruntime.ErrInvalidRequest
	}
	if config.Temperature != nil && (*config.Temperature < 0 || *config.Temperature > 2) ||
		config.TopP != nil && (*config.TopP < 0 || *config.TopP > 1) || len(config.StopSequences) > 5 {
		return config, modelruntime.ErrInvalidRequest
	}
	if _, specified := fields["candidateCount"]; specified && config.CandidateCount != 1 {
		return config, modelruntime.ErrUnsupported
	}
	if _, specified := fields["responseMimeType"]; specified && config.ResponseMIMEType != "text/plain" {
		return config, modelruntime.ErrUnsupported
	}
	modalities := config.ResponseModalities
	if len(modalities) > 0 && (len(modalities) != 1 || modalities[0] != gemini.ModalityText) {
		return config, modelruntime.ErrUnsupported
	}
	for _, stop := range config.StopSequences {
		if stop == "" {
			return config, modelruntime.ErrInvalidRequest
		}
	}
	config.ResponseMIMEType = "" // Explicit text/plain and the chat default are equivalent.
	return config, nil
}

func geminiModelOutput(raw []byte, model string) ([]byte, error) {
	var native struct {
		ModelVersion   string          `json:"modelVersion"`
		Candidates     json.RawMessage `json:"candidates"`
		PromptFeedback json.RawMessage `json:"promptFeedback"`
	}
	if json.Unmarshal(raw, &native) != nil {
		return nil, &modelruntime.UpstreamFailure{}
	}
	// Native responses have already been sanitized and labeled by modelruntime.
	// The same JSON is stored for idempotent replay.
	if native.ModelVersion == model || native.ModelVersion == "" && (len(native.Candidates) > 0 || len(native.PromptFeedback) > 0) {
		return raw, nil
	}
	var response schemas.BifrostChatResponse
	if json.Unmarshal(raw, &response) != nil || len(response.Choices) != 1 {
		return nil, &modelruntime.UpstreamFailure{}
	}
	response.Model = model
	return json.Marshal(gemini.ToGeminiResponsesResponse(response.ToBifrostResponsesResponse()))
}

type geminiStreamOutput struct {
	chat   *schemas.ChatToResponsesStreamState
	gemini *gemini.BifrostToGeminiStreamState
}

func newGeminiStreamOutput() geminiStreamOutput {
	return geminiStreamOutput{
		chat:   schemas.AcquireChatToResponsesStreamState(),
		gemini: gemini.NewBifrostToGeminiStreamState(),
	}
}

func (s geminiStreamOutput) close() {
	schemas.ReleaseChatToResponsesStreamState(s.chat)
}

func (s geminiStreamOutput) frames(raw []byte, model string) ([]json.RawMessage, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var response schemas.BifrostChatResponse
	if json.Unmarshal(raw, &response) != nil {
		return nil, &modelruntime.UpstreamFailure{}
	}
	response.Model = model
	if len(response.Choices) == 0 {
		usage := gemini.ConvertBifrostResponsesUsageToGeminiUsageMetadata(response.Usage.ToResponsesResponseUsage())
		if usage == nil {
			return nil, nil
		}
		// Some Chat providers send usage in a separate frame after finish_reason.
		body, err := json.Marshal(gemini.GenerateContentResponse{
			ModelVersion: model, ResponseID: response.ID, UsageMetadata: usage,
		})
		return []json.RawMessage{body}, err
	}
	var frames []json.RawMessage
	for _, event := range response.ToBifrostResponsesStreamResponse(s.chat) {
		frame := gemini.ToGeminiResponsesStreamResponse(event, s.gemini)
		if frame == nil {
			continue
		}
		frame.ModelVersion = model
		frame.ResponseID = response.ID
		body, err := json.Marshal(frame)
		if err != nil {
			return nil, err
		}
		frames = append(frames, body)
	}
	if len(frames) == 0 {
		return nil, nil
	}
	return frames, nil
}

// The bridge only accepts fields it can map. In direct mode project text and
// generation bounds for metering without decoding/re-encoding the wire body.
func directGemini(id, model string, stream bool, raw []byte) (modelruntime.Request, error) {
	request := modelruntime.Request{ID: id, PublicModel: model, Operation: modelruntime.Chat, Stream: stream, InputTypes: []string{"text"}}
	if err := request.SetDirectBody(modelruntime.ProtocolGeminiGenerateContent, raw); err != nil {
		return request, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return request, modelruntime.ErrInvalidRequest
	}
	// A provider-side cache belongs to the shared supplier account.
	if fields["cachedContent"] != nil || fields["cached_content"] != nil {
		return request, modelruntime.ErrUnsupported
	}
	aliases := func(src map[string]json.RawMessage, names map[string]string) bool {
		for key, canonical := range names {
			if key == canonical || src[key] == nil {
				continue
			}
			if src[canonical] != nil {
				return false
			}
			src[canonical] = src[key]
		}
		return true
	}
	if !aliases(fields, geminiRequestFields) {
		return request, modelruntime.ErrInvalidRequest
	}
	type turn struct {
		Parts []struct {
			Text string `json:"text"`
		} `json:"parts"`
	}
	var turns []turn
	if json.Unmarshal(fields["contents"], &turns) != nil || len(turns) == 0 {
		return request, modelruntime.ErrInvalidRequest
	}
	if raw := fields["systemInstruction"]; raw != nil {
		var system turn
		if json.Unmarshal(raw, &system) != nil {
			return request, modelruntime.ErrInvalidRequest
		}
		turns = append(turns, system)
	}
	var projection []map[string]string
	for _, t := range turns {
		if len(t.Parts) == 0 {
			return request, modelruntime.ErrInvalidRequest
		}
		for _, part := range t.Parts {
			if part.Text != "" {
				projection = append(projection, map[string]string{"content": part.Text})
			}
		}
	}
	params := map[string]json.RawMessage{}
	if raw := fields["generationConfig"]; raw != nil {
		var cfg map[string]json.RawMessage
		if json.Unmarshal(raw, &cfg) != nil || !aliases(cfg, geminiGenerationFields) {
			return request, modelruntime.ErrInvalidRequest
		}
		for k, v := range map[string]string{"maxOutputTokens": "max_completion_tokens", "candidateCount": "n"} {
			if val := cfg[k]; val != nil {
				var n int32
				if json.Unmarshal(val, &n) != nil || n < 1 {
					return request, modelruntime.ErrInvalidRequest
				}
				params[v] = val
			}
		}
	}
	if tools := fields["tools"]; tools != nil {
		params["tools"] = tools
	}
	request.Input, _ = json.Marshal(projection)
	request.Params, _ = json.Marshal(params)
	return request, nil
}
