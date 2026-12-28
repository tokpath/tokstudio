package modelruntime

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/maximhq/bifrost/core/providers/anthropic"
	"github.com/maximhq/bifrost/core/providers/gemini"
	"github.com/maximhq/bifrost/core/schemas"
)

// ResponsesFromClient adapts a Chat Completions or Messages request to an
// existing Responses capability.
func ResponsesFromClient(r Request) (Request, error) {
	switch r.Operation {
	case Chat:
		return responsesFromChat(r)
	case Messages:
		return responsesFromMessages(r)
	default:
		return Request{}, ErrUnsupported
	}
}

func responsesFromChat(r Request) (Request, error) {
	var chat schemas.BifrostChatRequest
	if err := DecodePreserved(r.Input, &chat.Input); err != nil {
		return Request{}, err
	}
	if len(chat.Input) == 0 {
		return Request{}, ErrInvalidRequest
	}
	for _, msg := range chat.Input {
		if !member([]string{"system", "developer", "user", "assistant", "tool"}, string(msg.Role)) {
			return Request{}, ErrInvalidRequest
		}
	}
	chat.Model = r.PublicModel
	chat.Params = &schemas.ChatParameters{}
	if err := DecodePreserved(r.Params, chat.Params); err != nil {
		return Request{}, err
	}
	// Keep the bridge conservative about fields Bifrost cannot represent on
	// Responses. A Gemini body can still use a Gemini Responses-metered route.
	if err := bridgeParameters(r.Params, []string{
		"max_completion_tokens", "stream_options", "n", "tools", "tool_choice", "parallel_tool_calls",
		"response_format", "reasoning_effort", "reasoning", "verbosity", "temperature", "top_p", "service_tier",
	}); err != nil {
		if r.nativeProtocol != ProtocolGeminiGenerateContent || !errors.Is(err, ErrUnsupported) {
			return Request{}, err
		}
		r.conversionErr = err
	}
	if chat.Params.N != nil && *chat.Params.N != 1 {
		return Request{}, unsupportedField("n")
	}
	var options struct {
		StreamOptions struct {
			IncludeUsage bool `json:"include_usage"`
		} `json:"stream_options"`
	}
	_ = json.Unmarshal(r.Params, &options)
	r.ClientProtocol, r.IncludeUsage = Chat, options.StreamOptions.IncludeUsage
	converted := chat.ToResponsesRequest()
	if converted.Params.StreamOptions != nil && converted.Params.StreamOptions.IncludeObfuscation == nil {
		converted.Params.StreamOptions = nil
	}
	return bridgeResponsesInput(r, converted)
}

func responsesFromMessages(r Request) (Request, error) {
	return MessagesForOperation(r, Responses)
}

// MessagesForOperation translates the client payload to the operation that is
// priced for this public model. Both admission and dispatch use this conversion.
func MessagesForOperation(r Request, op Operation) (Request, error) {
	if r.Operation != Messages || (op != Chat && op != Responses) {
		return Request{}, ErrUnsupported
	}
	if len(r.Input) == 0 {
		return Request{}, ErrInvalidRequest
	}
	// The SDK's neutral projection covers these fields. Native Messages
	// can carry additional fields without relying on that projection for
	// the outgoing body.
	bridgeErr := bridgeParameters(r.Params, []string{
		"system", "max_tokens", "tools", "tool_choice",
		"thinking", "output_config", "output_format", "temperature", "top_p",
	})
	if bridgeErr != nil && (r.nativeProtocol != ProtocolAnthropicMessages || !errors.Is(bridgeErr, ErrUnsupported)) {
		return Request{}, bridgeErr
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(r.Params, &body); err != nil || body == nil {
		return Request{}, ErrInvalidRequest
	}
	body["messages"] = r.Input
	body["model"], _ = json.Marshal(r.PublicModel)
	body["stream"], _ = json.Marshal(r.Stream)
	if err := validateNativeControls(ProtocolAnthropicMessages, body); err != nil {
		return Request{}, err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return Request{}, ErrInvalidRequest
	}
	var messages anthropic.AnthropicMessageRequest
	if err := DecodePreserved(raw, &messages); err != nil {
		if r.nativeProtocol != ProtocolAnthropicMessages || !errors.Is(err, ErrUnsupported) {
			return Request{}, err
		}
		bridgeErr = err
	}
	if messages.MaxTokens < 1 || len(messages.Messages) == 0 {
		return Request{}, ErrInvalidRequest
	}
	for _, msg := range messages.Messages {
		if !member([]string{"user", "assistant"}, string(msg.Role)) {
			return Request{}, ErrUnsupported
		}
	}
	r.ClientProtocol = Messages
	bc := schemas.NewBifrostContext(context.Background(), schemas.NoDeadline)
	converted := messages.ToBifrostResponsesRequest(bc)
	if converted == nil || converted.Params == nil {
		return Request{}, ErrInvalidRequest
	}
	r.conversionErr = bridgeErr
	if len(messages.Tools) != len(converted.Params.Tools) {
		r.conversionErr = unsupportedField("tools")
	} else if messages.ToolChoice != nil && converted.Params.ToolChoice == nil {
		r.conversionErr = unsupportedField("tool_choice")
	}
	if op == Responses {
		return bridgeResponsesInput(r, converted)
	}
	chat := converted.ToChatRequest()
	if len(chat.Input) == 0 {
		return Request{}, ErrInvalidRequest
	}
	if len(converted.Params.Tools) != len(chat.Params.Tools) {
		r.conversionErr = unsupportedField("tools")
	} else if converted.Params.ToolChoice != nil && chat.Params.ToolChoice == nil {
		r.conversionErr = unsupportedField("tool_choice")
	}
	r.Operation = Chat
	r.Input, err = json.Marshal(chat.Input)
	if err != nil {
		return Request{}, ErrInvalidRequest
	}
	r.Params, err = json.Marshal(chat.Params)
	if err != nil {
		return Request{}, ErrInvalidRequest
	}
	r.InputTypes = detectInputTypes(r.Input)
	return r, nil
}

// Bifrost omits empty required lists from its typed function schemas. JSON
// Schema treats that field and its omission alike at these schema locations.
func ignoreEmptyToolRequirements(before, destination any) {
	fields, ok := before.(map[string]any)
	if !ok {
		return
	}
	var schemaKey string
	switch destination.(type) {
	case *schemas.ToolFunctionParameters:
		removeEmptyRequired(fields)
		return
	case *gemini.Schema:
		normalizeGeminiToolSchema(fields)
		return
	case *schemas.ChatParameters, *schemas.ResponsesParameters:
		schemaKey = "parameters"
	case *anthropic.AnthropicMessageRequest:
		schemaKey = "input_schema"
	default:
		return
	}
	tools, _ := fields["tools"].([]any)
	for _, value := range tools {
		tool, _ := value.(map[string]any)
		switch destination.(type) {
		case *schemas.ChatParameters:
			if tool["type"] != "function" {
				continue
			}
			tool, _ = tool["function"].(map[string]any)
		case *schemas.ResponsesParameters:
			if tool["type"] != "function" {
				continue
			}
		default:
			if tool["type"] != nil && tool["type"] != "custom" {
				continue
			}
		}
		schema, _ := tool[schemaKey].(map[string]any)
		removeEmptyRequired(schema)
	}
}

func removeEmptyRequired(schema map[string]any) {
	if required, ok := schema["required"].([]any); ok && len(required) == 0 {
		delete(schema, "required")
	}
}

func normalizeGeminiToolSchema(schema map[string]any) {
	removeEmptyRequired(schema)
	if properties, ok := schema["properties"].(map[string]any); ok {
		if len(properties) == 0 {
			delete(schema, "properties")
		}
		for _, property := range properties {
			if child, ok := property.(map[string]any); ok {
				normalizeGeminiToolSchema(child)
			}
		}
	}
	if items, ok := schema["items"].(map[string]any); ok {
		normalizeGeminiToolSchema(items)
	}
	if variants, ok := schema["anyOf"].([]any); ok {
		for _, variant := range variants {
			if child, ok := variant.(map[string]any); ok {
				normalizeGeminiToolSchema(child)
			}
		}
	}
}

func bridgeParameters(raw json.RawMessage, allowed []string) error {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return ErrInvalidRequest
	}
	for key, value := range fields {
		if !member(allowed, key) || string(value) == "null" {
			return unsupportedField(key)
		}
	}
	return nil
}

func bridgeResponsesInput(r Request, converted *schemas.BifrostResponsesRequest) (Request, error) {
	if converted == nil || len(converted.Input) == 0 {
		return Request{}, ErrInvalidRequest
	}
	var err error
	r.Operation = Responses
	r.Input, err = json.Marshal(converted.Input)
	if err != nil {
		return Request{}, ErrInvalidRequest
	}
	r.Params, err = json.Marshal(converted.Params)
	if err != nil {
		return Request{}, ErrInvalidRequest
	}
	r.InputTypes = detectInputTypes(r.Input)
	return r, nil
}

type responseStreamClient struct {
	request   Request
	ctx       *schemas.BifrostContext
	id        string
	created   int
	chatState *schemas.ChatToResponsesStreamState
}

func (c *responseStreamClient) events(chunk *schemas.BifrostStreamChunk) ([]Event, error) {
	if c.request.ClientProtocol == "" {
		body, err := publicOutput(chunk, c.request.PublicModel)
		return []Event{{Data: body}}, err
	}
	if c.chatState != nil {
		if chunk.BifrostChatResponse == nil {
			return nil, ErrInvalidRequest
		}
		var events []Event
		for _, converted := range chunk.BifrostChatResponse.ToBifrostResponsesStreamResponse(c.chatState) {
			items, err := c.responseEvents(converted)
			if err != nil {
				return nil, err
			}
			events = append(events, items...)
		}
		return events, nil
	}
	return c.responseEvents(chunk.BifrostResponsesStreamResponse)
}

func (c *responseStreamClient) responseEvents(response *schemas.BifrostResponsesStreamResponse) ([]Event, error) {
	if response == nil {
		return nil, ErrInvalidRequest
	}
	if response.Type == schemas.ResponsesStreamResponseTypeFailed || response.Type == schemas.ResponsesStreamResponseTypeError ||
		failedResponsesResponse(response.Response) {
		return nil, &UpstreamFailure{}
	}
	switch c.request.ClientProtocol {
	case Chat:
		reply := response.ToBifrostChatResponse()
		if reply == nil {
			return nil, nil
		}
		if response.Response != nil && response.Response.ID != nil {
			c.id = *response.Response.ID
		}
		if reply.Created != 0 {
			c.created = reply.Created
		}
		reply.ID, reply.Created = c.id, c.created
		usage := reply.Usage
		reply.Usage = nil
		body, err := publicOutput(reply, c.request.PublicModel)
		events := []Event{{Data: body}}
		if err == nil && c.request.IncludeUsage && usage != nil {
			reply.Choices = []schemas.BifrostResponseChoice{}
			reply.Usage = usage
			body, err = publicOutput(reply, c.request.PublicModel)
			events = append(events, Event{Data: body})
		}
		return events, err
	case Messages:
		if response.Response != nil {
			safe := *response.Response
			safe.Model = c.request.PublicModel
			event := *response
			event.Response = &safe
			response = &event
		}
		var events []Event
		for _, item := range anthropic.ToAnthropicResponsesStreamResponse(c.ctx, response) {
			body, err := publicOutput(item, c.request.PublicModel)
			if err != nil {
				return nil, err
			}
			events = append(events, Event{Data: body, Type: string(item.Type)})
		}
		return events, nil
	default:
		return nil, ErrUnsupported
	}
}

func clientModelOutput(ctx context.Context, response any, r Request) (json.RawMessage, error) {
	if r.ClientProtocol == "" {
		return publicOutput(response, r.PublicModel)
	}
	if chat, ok := response.(*schemas.BifrostChatResponse); ok && chat != nil && r.ClientProtocol == Messages {
		safe := *chat
		safe.Model = r.PublicModel
		return publicOutput(anthropic.ToAnthropicChatResponse(&safe), r.PublicModel)
	}
	responses, ok := response.(*schemas.BifrostResponsesResponse)
	if !ok || responses == nil {
		return nil, ErrInvalidRequest
	}
	if failedResponsesResponse(responses) {
		return nil, &UpstreamFailure{}
	}
	switch r.ClientProtocol {
	case Chat:
		return publicOutput(responses.ToBifrostChatResponse(), r.PublicModel)
	case Messages:
		safe := *responses
		safe.Model = r.PublicModel
		return publicOutput(anthropic.ToAnthropicResponsesResponse(schemas.NewBifrostContext(ctx, schemas.NoDeadline), &safe), r.PublicModel)
	default:
		return nil, ErrUnsupported
	}
}

func failedResponsesResponse(response *schemas.BifrostResponsesResponse) bool {
	return response != nil && (response.Error != nil || response.Status != nil && *response.Status == schemas.ResponsesResponseStatusFailed)
}
