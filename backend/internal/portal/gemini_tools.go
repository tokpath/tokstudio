package portal

import (
	"encoding/json"

	"github.com/maximhq/bifrost/core/providers/gemini"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

var geminiPartFields = map[string]string{
	"text": "text", "functionCall": "functionCall", "function_call": "functionCall",
	"functionResponse": "functionResponse", "function_response": "functionResponse",
	"thoughtSignature": "thoughtSignature", "thought_signature": "thoughtSignature",
}

var geminiFunctionCallFields = map[string]string{"id": "id", "name": "name", "args": "args"}
var geminiFunctionResponseFields = map[string]string{"id": "id", "name": "name", "response": "response"}
var geminiToolsFields = map[string]string{
	"functionDeclarations": "functionDeclarations", "function_declarations": "functionDeclarations",
}
var geminiFunctionFields = map[string]string{
	"name": "name", "description": "description", "parameters": "parameters",
	"parametersJsonSchema": "parametersJsonSchema", "parameters_json_schema": "parametersJsonSchema",
}
var geminiToolConfigFields = map[string]string{
	"functionCallingConfig": "functionCallingConfig", "function_calling_config": "functionCallingConfig",
}
var geminiFunctionConfigFields = map[string]string{
	"mode": "mode", "allowedFunctionNames": "allowedFunctionNames", "allowed_function_names": "allowedFunctionNames",
}

func decodeGeminiPart(raw []byte, role string, system bool) (*gemini.Part, error) {
	fields, err := strictModelObject(raw, geminiPartFields)
	if err != nil {
		return nil, err
	}
	signature := fields["thoughtSignature"]
	payloadFields := len(fields)
	if signature != nil {
		payloadFields--
		if system || role != "model" || fields["functionCall"] == nil {
			return nil, modelruntime.ErrUnsupported
		}
	}
	if payloadFields != 1 {
		return nil, modelruntime.ErrInvalidRequest
	}
	normalized, _ := json.Marshal(fields)
	var part gemini.Part
	if json.Unmarshal(normalized, &part) != nil || signature != nil && len(part.ThoughtSignature) == 0 {
		return nil, modelruntime.ErrInvalidRequest
	}
	switch {
	case part.FunctionCall != nil:
		if system || role != "model" {
			return nil, modelruntime.ErrUnsupported
		}
		if _, err := strictModelObject(fields["functionCall"], geminiFunctionCallFields); err != nil {
			return nil, err
		}
		if part.FunctionCall.Name == "" || len(part.FunctionCall.Args) != 0 && !geminiJSONObject(part.FunctionCall.Args) {
			return nil, modelruntime.ErrInvalidRequest
		}
	case part.FunctionResponse != nil:
		if system || role != "user" {
			return nil, modelruntime.ErrUnsupported
		}
		if _, err := strictModelObject(fields["functionResponse"], geminiFunctionResponseFields); err != nil {
			return nil, err
		}
		if part.FunctionResponse.Name == "" || !geminiJSONObject(part.FunctionResponse.Response) {
			return nil, modelruntime.ErrInvalidRequest
		}
	case part.Text == "":
		return nil, modelruntime.ErrInvalidRequest
	}
	return &part, nil
}

func decodeGeminiTools(raw []byte) ([]gemini.Tool, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var entries []json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || len(entries) == 0 {
		return nil, modelruntime.ErrUnsupported
	}
	tools := make([]gemini.Tool, 0, len(entries))
	for _, entry := range entries {
		fields, err := strictModelObject(entry, geminiToolsFields)
		if err != nil {
			return nil, err
		}
		var declarations []json.RawMessage
		if json.Unmarshal(fields["functionDeclarations"], &declarations) != nil || len(declarations) == 0 {
			return nil, modelruntime.ErrInvalidRequest
		}
		var tool gemini.Tool
		for _, declaration := range declarations {
			function, err := decodeGeminiFunction(declaration)
			if err != nil {
				return nil, err
			}
			tool.FunctionDeclarations = append(tool.FunctionDeclarations, function)
		}
		tools = append(tools, tool)
	}
	return tools, nil
}

func decodeGeminiFunction(raw []byte) (*gemini.FunctionDeclaration, error) {
	fields, err := strictModelObject(raw, geminiFunctionFields)
	if err != nil {
		return nil, err
	}
	normalized, _ := json.Marshal(fields)
	var function gemini.FunctionDeclaration
	if json.Unmarshal(normalized, &function) != nil || function.Name == "" {
		return nil, modelruntime.ErrInvalidRequest
	}
	// Both declaration forms must carry the schema into the Chat projection
	// used for routing and estimates.
	parameters := fields["parameters"]
	jsonSchema := fields["parametersJsonSchema"]
	if parameters != nil {
		if jsonSchema != nil {
			return nil, modelruntime.ErrInvalidRequest
		}
		if err := modelruntime.DecodePreserved(parameters, function.Parameters); err != nil {
			return nil, err
		}
		jsonSchema, _ = json.Marshal(function.Parameters)
	}
	if jsonSchema != nil {
		if !geminiJSONObject(jsonSchema) {
			return nil, modelruntime.ErrInvalidRequest
		}
		if err := modelruntime.DecodePreserved(jsonSchema, &schemas.ToolFunctionParameters{}); err != nil {
			return nil, err
		}
	}
	if fields["parametersJsonSchema"] != nil {
		function.ParametersJSONSchema = jsonSchema
	}
	return &function, nil
}

func decodeGeminiFunctionConfig(raw []byte, hasTools bool) (*gemini.ToolConfig, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if !hasTools {
		return nil, modelruntime.ErrUnsupported
	}
	fields, err := strictModelObject(raw, geminiToolConfigFields)
	if err != nil {
		return nil, err
	}
	calling, err := strictModelObject(fields["functionCallingConfig"], geminiFunctionConfigFields)
	if err != nil {
		return nil, err
	}
	normalized, _ := json.Marshal(calling)
	var config gemini.FunctionCallingConfig
	if json.Unmarshal(normalized, &config) != nil {
		return nil, modelruntime.ErrInvalidRequest
	}
	switch config.Mode {
	case "", gemini.FunctionCallingConfigModeAuto, gemini.FunctionCallingConfigModeAny, gemini.FunctionCallingConfigModeNone:
	default:
		return nil, modelruntime.ErrUnsupported
	}
	if len(config.AllowedFunctionNames) == 0 {
		config.AllowedFunctionNames = nil
	} else if config.Mode != gemini.FunctionCallingConfigModeAny {
		return nil, modelruntime.ErrInvalidRequest
	}
	return &gemini.ToolConfig{FunctionCallingConfig: &config}, nil
}

func geminiJSONObject(raw []byte) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && object != nil
}
