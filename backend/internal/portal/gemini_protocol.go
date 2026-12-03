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
var geminiPartFields = map[string]string{"text": "text"}

func decodeGemini(ctx context.Context, id, model string, stream bool, raw []byte) (modelruntime.Request, error) {
	fields, err := strictModelObject(raw, geminiRequestFields)
	if err != nil {
		return modelruntime.Request{}, err
	}
	var turns []json.RawMessage
	if json.Unmarshal(fields["contents"], &turns) != nil || len(turns) == 0 {
		return modelruntime.Request{}, modelruntime.ErrInvalidRequest
	}
	messages := make([]schemas.ChatMessage, 0, len(turns)+1)
	if system, exists := fields["systemInstruction"]; exists {
		message, err := geminiTextMessage(system, true)
		if err != nil {
			return modelruntime.Request{}, err
		}
		messages = append(messages, message)
	}
	for _, turn := range turns {
		message, err := geminiTextMessage(turn, false)
		if err != nil {
			return modelruntime.Request{}, err
		}
		messages = append(messages, message)
	}
	// Gemini's Chat converter discards a trailing assistant prefill.
	if messages[len(messages)-1].Role != schemas.ChatMessageRoleUser {
		return modelruntime.Request{}, modelruntime.ErrUnsupported
	}
	params, err := geminiGenerationParams(ctx, fields["generationConfig"])
	if err != nil {
		return modelruntime.Request{}, err
	}
	input, err := json.Marshal(messages)
	if err != nil {
		return modelruntime.Request{}, err
	}
	return modelruntime.Request{
		ID: id, PublicModel: model, Operation: modelruntime.Chat, Stream: stream,
		Input: input, Params: params, InputTypes: []string{"text"},
	}, nil
}

func geminiTextMessage(raw []byte, system bool) (schemas.ChatMessage, error) {
	fields, err := strictModelObject(raw, geminiContentFields)
	if err != nil {
		return schemas.ChatMessage{}, err
	}
	var role string
	if value, exists := fields["role"]; exists && json.Unmarshal(value, &role) != nil {
		return schemas.ChatMessage{}, modelruntime.ErrInvalidRequest
	}
	message := schemas.ChatMessage{Role: schemas.ChatMessageRoleUser, Content: &schemas.ChatMessageContent{}}
	switch {
	case system && (role == "" || role == "user" || role == "system"):
		message.Role = schemas.ChatMessageRoleSystem
	case !system && role == "model":
		message.Role = schemas.ChatMessageRoleAssistant
	case !system && (role == "" || role == "user"):
	default:
		return schemas.ChatMessage{}, modelruntime.ErrUnsupported
	}
	var parts []json.RawMessage
	if json.Unmarshal(fields["parts"], &parts) != nil || len(parts) == 0 {
		return schemas.ChatMessage{}, modelruntime.ErrInvalidRequest
	}
	// The Gemini-to-Responses SDK converter splits input parts into independent
	// messages. Keep all text parts of a turn grouped in one chat message.
	for _, part := range parts {
		fields, err := strictModelObject(part, geminiPartFields)
		if err != nil {
			return schemas.ChatMessage{}, err
		}
		var text string
		if json.Unmarshal(fields["text"], &text) != nil || text == "" {
			return schemas.ChatMessage{}, modelruntime.ErrInvalidRequest
		}
		if len(parts) == 1 {
			message.Content.ContentStr = &text
		} else {
			message.Content.ContentBlocks = append(message.Content.ContentBlocks, schemas.ChatContentBlock{Type: schemas.ChatContentBlockTypeText, Text: &text})
		}
	}
	return message, nil
}

func geminiGenerationParams(ctx context.Context, raw []byte) (json.RawMessage, error) {
	if len(raw) == 0 {
		return json.RawMessage(`{}`), nil
	}
	fields, err := strictModelObject(raw, geminiGenerationFields)
	if err != nil {
		return nil, err
	}
	normalized, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	var config gemini.GenerationConfig
	if json.Unmarshal(normalized, &config) != nil {
		return nil, modelruntime.ErrInvalidRequest
	}
	if _, specified := fields["maxOutputTokens"]; specified && config.MaxOutputTokens < 1 {
		return nil, modelruntime.ErrInvalidRequest
	}
	if config.Temperature != nil && (*config.Temperature < 0 || *config.Temperature > 2) ||
		config.TopP != nil && (*config.TopP < 0 || *config.TopP > 1) || len(config.StopSequences) > 5 {
		return nil, modelruntime.ErrInvalidRequest
	}
	if _, specified := fields["candidateCount"]; specified && config.CandidateCount != 1 {
		return nil, modelruntime.ErrUnsupported
	}
	if _, specified := fields["responseMimeType"]; specified && config.ResponseMIMEType != "text/plain" {
		return nil, modelruntime.ErrUnsupported
	}
	modalities := config.ResponseModalities
	if len(modalities) > 0 && (len(modalities) != 1 || modalities[0] != gemini.ModalityText) {
		return nil, modelruntime.ErrUnsupported
	}
	for _, stop := range config.StopSequences {
		if stop == "" {
			return nil, modelruntime.ErrInvalidRequest
		}
	}
	config.ResponseMIMEType = "" // Explicit text/plain and the chat default are equivalent.
	request := gemini.GeminiGenerationRequest{GenerationConfig: config}
	converted := request.ToBifrostResponsesRequest(schemas.NewBifrostContext(ctx, schemas.NoDeadline)).ToChatRequest()
	converted.Params.Stop = config.StopSequences
	return json.Marshal(converted.Params)
}

func geminiModelOutput(raw []byte, model string, stream bool) ([]byte, error) {
	if stream && len(raw) == 0 {
		return nil, nil
	}
	var response schemas.BifrostChatResponse
	if json.Unmarshal(raw, &response) != nil {
		return nil, &modelruntime.UpstreamFailure{}
	}
	response.Model = model
	if stream {
		return geminiStreamFrame(response)
	}
	if len(response.Choices) != 1 {
		return nil, &modelruntime.UpstreamFailure{}
	}
	return json.Marshal(gemini.ToGeminiResponsesResponse(response.ToBifrostResponsesResponse()))
}

func geminiStreamFrame(response schemas.BifrostChatResponse) ([]byte, error) {
	frame := gemini.GenerateContentResponse{
		ModelVersion: response.Model,
		ResponseID:   response.ID,
		UsageMetadata: gemini.ConvertBifrostResponsesUsageToGeminiUsageMetadata(
			response.Usage.ToResponsesResponseUsage(),
		),
	}
	for _, choice := range response.Choices {
		candidate := &gemini.Candidate{Index: int32(choice.Index)}
		if choice.ChatStreamResponseChoice != nil && choice.Delta != nil {
			delta := choice.Delta
			if delta.Content != nil && *delta.Content != "" {
				candidate.Content = &gemini.Content{Role: "model", Parts: []*gemini.Part{{Text: *delta.Content}}}
			}
		}
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			candidate.FinishReason = gemini.ConvertBifrostFinishReasonToGemini(*choice.FinishReason)
		}
		if candidate.Content != nil || candidate.FinishReason != "" {
			frame.Candidates = append(frame.Candidates, candidate)
		}
	}
	if len(frame.Candidates) == 0 && frame.UsageMetadata == nil {
		return nil, nil
	}
	return json.Marshal(frame)
}
