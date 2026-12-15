package portal

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/maximhq/bifrost/core/providers/gemini"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

const geminiTextFixture = `{
	"system_instruction":{"parts":[{"text":"Be concise."}]},
	"contents":[
		{"role":"user","parts":[{"text":"One"}]},
		{"role":"model","parts":[{"text":"Two"}]},
		{"role":"user","parts":[{"text":"Three"},{"text":"Four"}]}
	],
	"generation_config":{"max_output_tokens":32,"temperature":0,"top_p":0.5,"stop_sequences":["END"],
		"candidate_count":1,"response_modalities":["TEXT"],"response_mime_type":"text/plain"}
}`

const geminiFunctionFixture = `{
	"contents":[
		{"role":"user","parts":[{"text":"Weather in Montréal?"}]},
		{"role":"model","parts":[{"function_call":{"id":"call-weather","name":"get_weather","args":{"city":"Montréal"}},"thought_signature":"c2ln"}]},
		{"role":"user","parts":[{"function_response":{"id":"call-weather","name":"get_weather","response":{"output":{"celsius":2},"source":"fixture"}}}]}
	],
	"tools":[{"function_declarations":[{"name":"get_weather","parameters_json_schema":{"type":"object","properties":{"city":{"type":"string"}}}}]}],
	"tool_config":{"function_calling_config":{"mode":"ANY","allowed_function_names":["get_weather"]}},
	"generation_config":{"max_output_tokens":64}
}`

func TestGeminiTextDecodingRejectsLossyParameters(t *testing.T) {
	request, err := decodeGemini(t.Context(), "request", "public/model", true, []byte(geminiTextFixture))
	if err != nil {
		t.Fatal(err)
	}
	const want = `[{"role":"system","content":"Be concise."},{"role":"user","content":"One"},{"role":"assistant","content":"Two"},{"role":"user","content":[{"type":"text","text":"Three"},{"type":"text","text":"Four"}]}]`
	var messages, expected []schemas.ChatMessage
	if json.Unmarshal(request.Input, &messages) != nil || json.Unmarshal([]byte(want), &expected) != nil || !reflect.DeepEqual(messages, expected) {
		t.Fatalf("text turns were changed: %s", request.Input)
	}
	var params schemas.ChatParameters
	if err := json.Unmarshal(request.Params, &params); err != nil || params.Temperature == nil || *params.Temperature != 0 ||
		params.TopP == nil || *params.TopP != 0.5 || params.MaxCompletionTokens == nil || *params.MaxCompletionTokens != 32 ||
		len(params.Stop) != 1 || params.Stop[0] != "END" || !request.Stream || request.Operation != modelruntime.Chat || request.PublicModel != "public/model" {
		t.Fatalf("text request conversion lost options: %+v, %v", request, err)
	}
	for _, tc := range []struct {
		name, raw string
		want      error
	}{
		{"inline media", `{"contents":[{"parts":[{"inlineData":{"mimeType":"image/png","data":"Zg=="}}]}]}`, modelruntime.ErrUnsupported},
		{"tools", `{"contents":[{"parts":[{"text":"Question"}]}],"tools":[]}`, modelruntime.ErrUnsupported},
		{"built-in tool", `{"contents":[{"parts":[{"text":"Question"}]}],"tools":[{"googleSearch":{}}]}`, modelruntime.ErrUnsupported},
		{"media tool result", `{"contents":[{"parts":[{"functionResponse":{"name":"f","response":{},"parts":[{"fileData":{"fileUri":"https://example.com"}}]}}]}]}`, modelruntime.ErrUnsupported},
		{"ambiguous tool field", `{"contents":[{"parts":[{"functionResponse":{"name":"f","response":{}},"function_response":{"name":"f","response":{}}}]}]}`, modelruntime.ErrInvalidRequest},
		{"lossy tool schema", `{"contents":[{"parts":[{"text":"Question"}]}],"tools":[{"functionDeclarations":[{"name":"f","parametersJsonSchema":{"type":"object","dependentRequired":{"x":["y"]}}}]}]}`, modelruntime.ErrUnsupported},
		{"cache", `{"contents":[{"parts":[{"text":"Question"}]}],"cachedContent":"cachedContents/private"}`, modelruntime.ErrUnsupported},
		{"topK", `{"contents":[{"parts":[{"text":"Question"}]}],"generationConfig":{"topK":5}}`, modelruntime.ErrUnsupported},
		{"other modality", `{"contents":[{"parts":[{"text":"Question"}]}],"generationConfig":{"responseModalities":["IMAGE"]}}`, modelruntime.ErrUnsupported},
		{"candidate count", `{"contents":[{"parts":[{"text":"Question"}]}],"generationConfig":{"candidateCount":2}}`, modelruntime.ErrUnsupported},
		{"assistant prefill", `{"contents":[{"role":"model","parts":[{"text":"Question"}]}]}`, modelruntime.ErrUnsupported},
		{"duplicate aliases", `{"contents":[{"parts":[{"text":"Question"}]}],"generationConfig":{"topP":0.1,"top_p":0.2}}`, modelruntime.ErrInvalidRequest},
		{"duplicate key", `{"contents":[{"parts":[{"text":"Question","text":"Other"}]}]}`, modelruntime.ErrInvalidRequest},
		{"invalid output limit", `{"contents":[{"parts":[{"text":"Question"}]}],"generationConfig":{"maxOutputTokens":0}}`, modelruntime.ErrInvalidRequest},
		{"trailing JSON", `{"contents":[{"parts":[{"text":"Question"}]}]} {}`, modelruntime.ErrInvalidRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := decodeGemini(t.Context(), "request", "public/model", false, []byte(tc.raw))
			if !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestGeminiFunctionHistoryAndNativeRequest(t *testing.T) {
	request, err := decodeGemini(t.Context(), "request", "public/model", false, []byte(geminiFunctionFixture))
	if err != nil {
		t.Fatal(err)
	}
	if string(request.NativeBodyFor(modelruntime.ProtocolGeminiGenerateContent)) != geminiFunctionFixture {
		t.Fatal("native Gemini history changed on admission")
	}
	var messages []schemas.ChatMessage
	if err := json.Unmarshal(request.Input, &messages); err != nil || len(messages) != 3 {
		t.Fatalf("invalid canonical history %s: %v", request.Input, err)
	}
	assistant, result := messages[1], messages[2]
	if assistant.Role != schemas.ChatMessageRoleAssistant || assistant.ChatAssistantMessage == nil ||
		len(assistant.ToolCalls) != 1 || assistant.ToolCalls[0].ID == nil || *assistant.ToolCalls[0].ID != "call-weather_ts_c2ln" ||
		assistant.ToolCalls[0].Function.Arguments != `{"city":"Montréal"}` ||
		len(assistant.ReasoningDetails) != 1 || assistant.ReasoningDetails[0].Data == nil || *assistant.ReasoningDetails[0].Data != "c2ln" ||
		result.Role != schemas.ChatMessageRoleTool || result.ChatToolMessage == nil || result.ToolCallID == nil || *result.ToolCallID != *assistant.ToolCalls[0].ID ||
		result.Content == nil || result.Content.ContentStr == nil || *result.Content.ContentStr != `{"output":{"celsius":2},"source":"fixture"}` {
		t.Fatalf("canonical history lost call arguments, signature, or result: %s", request.Input)
	}
	var params schemas.ChatParameters
	if err := json.Unmarshal(request.Params, &params); err != nil || len(params.Tools) != 1 || params.Tools[0].Function == nil ||
		params.Tools[0].Function.Name != "get_weather" || params.MaxCompletionTokens == nil || *params.MaxCompletionTokens != 64 ||
		params.ToolChoice == nil || params.ToolChoice.ChatToolChoiceStruct == nil || params.ToolChoice.ChatToolChoiceStruct.Function == nil ||
		params.ToolChoice.ChatToolChoiceStruct.Function.Name != "get_weather" {
		t.Fatalf("canonical parameters lost the function schema, choice, or output cap: %s (%v)", request.Params, err)
	}
}

func TestGeminiFunctionSchemasWithNoArguments(t *testing.T) {
	for _, schema := range []string{
		`"parameters":{"type":"OBJECT","properties":{},"required":[]}`,
		`"parametersJsonSchema":{"type":"object","properties":{},"required":[]}`,
	} {
		body := `{"contents":[{"parts":[{"text":"Current time?"}]}],"tools":[{"functionDeclarations":[{"name":"get_time",` + schema + `}]}]}`
		request, err := decodeGemini(t.Context(), "request", "public/model", false, []byte(body))
		var params schemas.ChatParameters
		if err != nil || string(request.NativeBodyFor(modelruntime.ProtocolGeminiGenerateContent)) != body ||
			json.Unmarshal(request.Params, &params) != nil || len(params.Tools) != 1 || params.Tools[0].Function == nil ||
			params.Tools[0].Function.Parameters == nil || params.Tools[0].Function.Parameters.Type != "object" ||
			params.Tools[0].Function.Parameters.Properties.Len() != 0 {
			t.Fatalf("accepted no-argument function schema changed: %s, %s, %v", schema, request.Params, err)
		}
	}
}

func TestGeminiCrossProtocolFunctionStream(t *testing.T) {
	output := newGeminiStreamOutput()
	defer output.close()
	var text strings.Builder
	var calls []*gemini.FunctionCall
	var finished, usage bool
	for _, chunk := range []string{
		`{"id":"cross","choices":[{"index":0,"delta":{"role":"assistant","content":"Looking up."},"finish_reason":null}]}`,
		`{"id":"cross","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call-1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":"}}]},"finish_reason":null}]}`,
		`{"id":"cross","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"Montréal\"}"}}]},"finish_reason":null}]}`,
		`{"id":"cross","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
		`{"id":"cross","choices":[],"usage":{"prompt_tokens":8,"completion_tokens":3,"total_tokens":11}}`,
	} {
		frames, err := output.frames([]byte(chunk), "public/model")
		if err != nil {
			t.Fatal(err)
		}
		for _, frame := range frames {
			var response gemini.GenerateContentResponse
			if json.Unmarshal(frame, &response) != nil || response.ModelVersion != "public/model" || response.ResponseID != "cross" {
				t.Fatalf("invalid Google stream frame: %s", frame)
			}
			usage = usage || response.UsageMetadata != nil && response.UsageMetadata.TotalTokenCount == 11
			for _, candidate := range response.Candidates {
				finished = finished || candidate.FinishReason == gemini.FinishReasonStop
				if candidate.Content == nil {
					continue
				}
				for _, part := range candidate.Content.Parts {
					text.WriteString(part.Text)
					if part.FunctionCall != nil {
						calls = append(calls, part.FunctionCall)
					}
				}
			}
		}
	}
	if text.String() != "Looking up." || !finished || !usage || len(calls) != 1 ||
		calls[0].ID != "call-1" || calls[0].Name != "get_weather" || string(calls[0].Args) != `{"city":"Montréal"}` {
		t.Fatalf("cross-protocol stream lost text, call, finish, or usage: %q %+v %v %v", text.String(), calls, finished, usage)
	}
}

func TestPostgresGeminiNativeTextSharesAuthorizationAndUsage(t *testing.T) {
	f := setupPortal(t)
	f.client.Timeout = 10 * time.Second
	const model = "owner/gemini%2Falias"
	const upstreamModel = "gemini-2.5-flash"
	const upstreamKey = "fixture-gemini-provider-key"
	const extension = `{"contents":[{"parts":[{"text":"Question"}]}],"generationConfig":{"topK":5,"maxOutputTokens":125,"thinkingConfig":{"thinkingBudget":10}}}`
	const candidates = `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Hello"}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":3,"totalTokenCount":11},"modelVersion":"gemini-2.5-flash","responseId":"fixture-reply"}`
	const functionCandidate = `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"functionCall":{"id":"fixture-call","name":"get_weather","args":{"city":"Montréal"}},"thoughtSignature":"c2ln"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":3,"totalTokenCount":11},"modelVersion":"gemini-2.5-flash","responseId":"fixture-tool","extra_fields":{"internal":"private-marker"}}`
	var dispatches atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dispatches.Add(1)
		if r.Header.Get("X-Goog-Api-Key") != upstreamKey {
			t.Error("upstream missed the verified supplier credential")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		var response string
		switch string(raw) {
		case geminiTextFixture, extension:
			response = candidates
		case geminiFunctionFixture:
			response = functionCandidate
		default:
			t.Errorf("supplier received a changed Gemini request: %s", raw)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.URL.Path {
		case "/v1beta/models/" + upstreamModel + ":generateContent":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, response)
		case "/v1beta/models/" + upstreamModel + ":streamGenerateContent":
			if r.URL.Query().Get("alt") != "sse" {
				t.Error("supplier stream did not request SSE")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\n", response)
			w.(http.Flusher).Flush()
		default:
			t.Errorf("unexpected upstream path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(upstream.Close)
	seedGeminiTextModel(t, f, model, upstreamModel, upstreamKey, upstream.URL)
	customer, secret := f.modelTaskClient(t, "gemini-client@model-task.test")
	f.a.Usage.ResultStore = &modelTaskTestStore{}
	key, err := f.a.Usage.AuthenticateKey(t.Context(), f.a.Installation.BrandID, secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Usage.UpdateKey(t.Context(), customer, key.ID, key.Version, usage.KeyInput{
		Name: key.Name, Period: ledger.Lifetime, Timezone: "UTC", ModelIDs: []string{model},
	}); err != nil {
		t.Fatal(err)
	}
	directory, err := http.NewRequestWithContext(t.Context(), http.MethodGet, f.server.URL+"/v1/models?view=detail&limit=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	directory.Header.Set("Authorization", "Bearer "+secret)
	directoryResponse, err := f.client.Do(directory)
	if err != nil {
		t.Fatal(err)
	}
	var advertised struct {
		Data []struct {
			ID           string
			Capabilities []openAPIModelEntry
		}
	}
	err = json.NewDecoder(directoryResponse.Body).Decode(&advertised)
	directoryResponse.Body.Close()
	if err != nil || directoryResponse.StatusCode != http.StatusOK || len(advertised.Data) != 1 || advertised.Data[0].ID != model {
		t.Fatalf("unexpected detailed directory: %d, %+v (%v)", directoryResponse.StatusCode, advertised, err)
	}
	var syncAdvertised, streamAdvertised bool
	for _, entry := range advertised.Data[0].Capabilities {
		if entry.Protocol == "gemini" && entry.AuthHeader == "x-goog-api-key" {
			syncAdvertised = syncAdvertised || strings.HasSuffix(entry.Path, ":generateContent") && len(entry.Transports) == 1 && entry.Transports[0] == "sync"
			streamAdvertised = streamAdvertised || strings.HasSuffix(entry.Path, ":streamGenerateContent") && len(entry.Transports) == 1 && entry.Transports[0] == "sse" && entry.Query["alt"] == "sse"
		}
	}
	if !syncAdvertised || !streamAdvertised || dispatches.Load() != 0 {
		t.Fatalf("Gemini modes missing or the read triggered a model invocation: %+v", advertised)
	}
	call := func(path, payload, idempotency, host string, nativeKey bool) (int, http.Header, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.server.URL+path, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		if host != "" {
			req.Host = host
		}
		req.Header.Set("Idempotency-Key", idempotency)
		req.Header.Set("Content-Type", "application/json")
		if nativeKey {
			req.Header.Set("X-Goog-Api-Key", secret)
		} else {
			req.Header.Set("Authorization", "Bearer "+secret)
		}
		res, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, res.Header, string(body)
	}
	base := "/v1beta/models/" + url.PathEscape(model)
	generate := base + ":generateContent"
	for _, tc := range []struct {
		path, host, payload, wantStatus string
		key                             bool
		status                          int
	}{
		{generate, "", geminiTextFixture, "UNAUTHENTICATED", false, 401},
		{generate, "unverified-gemini.example.test", geminiTextFixture, "NOT_FOUND", true, 404},
		{"/v1beta/models/some-other-model:generateContent", "", geminiTextFixture, "PERMISSION_DENIED", true, 403},
		{base + ":embedContent", "", geminiTextFixture, "NOT_FOUND", true, 404},
		{base + ":streamGenerateContent", "", geminiTextFixture, "INVALID_ARGUMENT", true, 400},
		{generate, "", `{"contents":[{"parts":[{"text":"Question"}]}],"generationConfig":{"topK":5}}`, "INVALID_ARGUMENT", true, 400},
	} {
		status, _, body := call(tc.path, tc.payload, uuid.NewString(), tc.host, tc.key)
		assertGeminiError(t, status, tc.status, body, tc.wantStatus)
	}
	if dispatches.Load() != 0 {
		t.Fatal("an invalid request reached the supplier")
	}
	var original string
	for range 2 {
		status, headers, body := call(generate, geminiTextFixture, "gemini-plain", "", true)
		var response gemini.GenerateContentResponse
		if status != http.StatusOK || json.Unmarshal([]byte(body), &response) != nil || response.ModelVersion != model ||
			len(response.Candidates) != 1 || response.Candidates[0].Content == nil || len(response.Candidates[0].Content.Parts) != 1 ||
			response.Candidates[0].Content.Parts[0].Text != "Hello" || response.Candidates[0].FinishReason != gemini.FinishReasonMaxTokens ||
			response.UsageMetadata == nil || response.UsageMetadata.TotalTokenCount != 11 {
			t.Fatalf("invalid Gemini response: %d %s", status, body)
		}
		id := headers.Get("X-TokenHub-Request-ID")
		if id == "" || headers.Get("X-TokenHub-Request-Status") != "completed" || original != "" && id != original {
			t.Fatalf("idempotent replay lost its request identity: %v", headers)
		}
		original = id
	}
	if dispatches.Load() != 1 {
		t.Fatal("idempotent generateContent ran twice")
	}
	status, _, body := call(generate, strings.Replace(geminiTextFixture, "Four", "Changed", 1), "gemini-plain", "", true)
	assertGeminiError(t, status, http.StatusConflict, body, "ABORTED")
	stream := base + ":streamGenerateContent?alt=sse"
	status, headers, body := call(stream, geminiTextFixture, "gemini-sse", "", true)
	streamID := headers.Get("X-TokenHub-Request-ID")
	if status != http.StatusOK || headers.Get("Content-Type") != "text/event-stream" || streamID == "" || strings.Contains(body, "[DONE]") {
		t.Fatalf("invalid Gemini SSE response: %d %v %s", status, headers, body)
	}
	var output strings.Builder
	var sawUsage, sawFinish bool
	for _, event := range strings.Split(strings.TrimSpace(body), "\n\n") {
		data, ok := strings.CutPrefix(event, "data: ")
		var frame gemini.GenerateContentResponse
		if !ok || json.Unmarshal([]byte(data), &frame) != nil || frame.ModelVersion != model {
			t.Fatalf("invalid Gemini SSE event: %s", event)
		}
		for _, c := range frame.Candidates {
			sawFinish = sawFinish || c.FinishReason == gemini.FinishReasonMaxTokens
			if c.Content != nil {
				for _, part := range c.Content.Parts {
					output.WriteString(part.Text)
				}
			}
		}
		sawUsage = sawUsage || frame.UsageMetadata != nil && frame.UsageMetadata.TotalTokenCount == 11
	}
	if output.String() != "Hello" || !sawUsage || !sawFinish {
		t.Fatalf("Gemini stream lost text, terminal reason, or usage: %s", body)
	}
	status, headers, body = call(stream, geminiTextFixture, "gemini-sse", "", true)
	assertGeminiError(t, status, http.StatusGone, body, "FAILED_PRECONDITION")
	if headers.Get("X-TokenHub-Request-ID") != streamID {
		t.Fatalf("stream replay lost its request identity: %v", headers)
	}
	assertFunction := func(raw string) {
		t.Helper()
		var response gemini.GenerateContentResponse
		if json.Unmarshal([]byte(raw), &response) != nil || response.ModelVersion != model || response.ResponseID != "fixture-tool" ||
			len(response.Candidates) != 1 || response.Candidates[0].Content == nil || len(response.Candidates[0].Content.Parts) != 1 ||
			response.Candidates[0].Content.Parts[0].FunctionCall == nil || response.Candidates[0].Content.Parts[0].FunctionCall.ID != "fixture-call" ||
			string(response.Candidates[0].Content.Parts[0].ThoughtSignature) != "sig" || strings.Contains(raw, "private-marker") {
			t.Fatalf("Gemini function response lost its signature, identity, or privacy: %s", raw)
		}
	}
	for range 2 {
		status, _, body = call(generate, geminiFunctionFixture, "gemini-function", "", true)
		if status != http.StatusOK {
			t.Fatalf("Gemini function request or replay: %d %s", status, body)
		}
		assertFunction(body)
	}
	status, _, body = call(stream, geminiFunctionFixture, "gemini-function-sse", "", true)
	if status != http.StatusOK {
		t.Fatalf("Gemini function stream: %d %s", status, body)
	}
	var functionFrames int
	for _, line := range strings.Split(strings.TrimSpace(body), "\n\n") {
		if frame, ok := strings.CutPrefix(line, "data: "); ok && strings.Contains(frame, `"functionCall"`) {
			assertFunction(frame)
			functionFrames++
		}
	}
	if functionFrames != 1 {
		t.Fatalf("expected one native function frame, received %d: %s", functionFrames, body)
	}
	rows, err := f.a.Usage.ListRequests(t.Context(), customer, 10, nil)
	if err != nil || len(rows) != 4 || dispatches.Load() != 4 {
		t.Fatalf("requests=%+v, dispatches=%d, err=%v", rows, dispatches.Load(), err)
	}
	for _, row := range rows {
		if row.Source != usage.SourceAPI || row.ModelID != model || row.Status != "completed" || row.ChargedATG.String() != "0.011" {
			t.Fatalf("native request bypassed shared settlement: %+v", row)
		}
	}
	if err := f.a.DB.Exec("UPDATE tokenhub_model_pools SET forwarding='direct'").Error; err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{generate, stream} {
		status, headers, body := call(path, extension, uuid.NewString(), "", true)
		if status != 200 || headers.Get("X-TokenHub-Request-ID") == "" || path == generate && headers.Get("X-TokenHub-Request-Status") != "completed" || !strings.Contains(body, "Hello") {
			t.Fatalf("direct Gemini: %d %s", status, body)
		}
	}
	rows, err = f.a.Usage.ListRequests(t.Context(), customer, 10, nil)
	if err != nil || len(rows) != 6 || dispatches.Load() != 6 || rows[0].ChargedATG.String() != "0.011" || rows[1].ChargedATG.String() != "0.011" {
		t.Fatalf("direct Gemini usage: %+v %v", rows, err)
	}
}

func assertGeminiError(t *testing.T, status, expected int, body, wantCode string) {
	t.Helper()
	var failure struct {
		Error struct {
			Code    int
			Status  string
			Message string
		}
	}
	if status != expected || json.Unmarshal([]byte(body), &failure) != nil || failure.Error.Code != expected ||
		failure.Error.Status != wantCode || failure.Error.Message == "" {
		t.Fatalf("wanted Gemini error %d %s, got %d %s", expected, wantCode, status, body)
	}
}

func seedGeminiTextModel(t *testing.T, f *testApp, model, supplierModel, supplierKey, endpoint string) {
	t.Helper()
	seedGeminiModel(t, f, model, supplierModel, supplierKey, endpoint, false)
}

func seedGeminiModel(t *testing.T, f *testApp, model, supplierModel, supplierKey, endpoint string, images bool) {
	t.Helper()
	ctx, cat, platform := t.Context(), f.a.Catalog, f.a.Installation.OperatorID
	provider, credential := uuid.NewString(), uuid.NewString()
	public := catalog.PublicModel{ID: model, Identity: model, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
	if images {
		public.Forwarding = catalog.ForwardDirect
		public.Capabilities = []modelruntime.Capability{{Operation: modelruntime.Image}, {Operation: modelruntime.ImageEdit}}
	}
	if err := cat.SavePublicModel(ctx, platform, public, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.SaveCredential(ctx, platform, credential, provider, "Gemini fixture", supplierKey, true, 0); err != nil {
		t.Fatal(err)
	}
	upstream := catalog.UpstreamModel{
		ID: uuid.NewString(), PublicModelID: model, Identity: model, ProviderID: provider, Provider: "gemini",
		Model: supplierModel, CredentialID: credential, ProviderBaseURL: endpoint, Enabled: true, Healthy: true,
		Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}, {Operation: modelruntime.Chat, Streaming: true}},
	}
	if images {
		upstream.Capabilities = public.Capabilities
	}
	if err := cat.SaveUpstream(ctx, platform, upstream, 0); err != nil {
		t.Fatal(err)
	}
	public.Enabled = true
	if err := cat.SavePublicModel(ctx, platform, public, 1); err != nil {
		t.Fatal(err)
	}
	if err := cat.SetListing(ctx, platform, model, true, 0); err != nil {
		t.Fatal(err)
	}
	price := catalog.PriceVersion{
		ID: uuid.NewString(), Scope: catalog.PriceScope{Kind: "retail", SellerID: platform}, ModelID: model,
		Layer: "regular", EffectiveAt: time.Now().Add(-time.Hour), Published: true, NoticeID: "Gemini text protocol fixture",
		Rule: catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{
			{Key: "input", Unit: "token", Per: "1", Rate: "0.001"},
			{Key: "output", Unit: "token", Per: "1", Rate: "0.001"},
			{Key: "cache", Unit: "token", Per: "1", Rate: "0.001"},
		}},
	}
	if images {
		price.Rule.Components = []catalog.ComponentRate{{Key: "output_image_images", Unit: "image", Per: "1", Rate: "10"}}
	}
	if err := cat.PublishPrice(ctx, platform, price); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresGeminiImagesDirectBillingAndPlayground(t *testing.T) {
	f := setupPortal(t)
	const model = "gemini-picture"
	const secret = "synthetic-upstream"
	const png = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	const generate = `{"contents":[{"parts":[{"text":"sketch"}]}],"generationConfig":{"responseModalities":["TEXT","IMAGE"],"candidateCount":2,"imageConfig":{"imageSize":"1K"}}}`
	const edit = `{"contents":[{"parts":[{"text":"redraw"},{"inline_data":{"mime_type":"image/png","data":"` + png + `"}}]}],"generationConfig":{"responseModalities":["IMAGE"]}}`
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1beta/models/gemini-wire:generateContent" || r.Header.Get("X-Goog-Api-Key") != secret {
			t.Error("wrong model path or header", r.URL.Path)
		}
		raw, _ := io.ReadAll(r.Body)
		switch calls.Add(1) {
		case 1:
			if string(raw) != generate {
				t.Error("rewrote generation")
			}
		case 2:
			if string(raw) != edit {
				t.Error("rewrote edit")
			}
		default:
			if !strings.Contains(string(raw), "responseModalities") || !strings.Contains(string(raw), "inlineData") || strings.Contains(string(raw), "key_id") {
				t.Error("playground did not build a native edit")
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"modelVersion":"gemini-wire","candidates":[{"content":{"parts":[{"text":"ok"},{"thought":true,"inlineData":{"mimeType":"image/png","data":"thought"}},{"inlineData":{"mimeType":"audio/wav","data":"AA=="}},{"inlineData":{"mimeType":"image/png","data":""}},{"inlineData":{"mimeType":"image/png","data":%q}},{"inline_data":{"mime_type":"image/png","data":%q}}]}}]}`, png, png)
	}))
	defer srv.Close()
	seedGeminiModel(t, f, model, "gemini-wire", secret, srv.URL+"/v1beta", true)
	customer, keyText := f.modelTaskClient(t, "gemini-images@synthetic.test")
	key, err := f.a.Usage.AuthenticateKey(t.Context(), f.a.Installation.BrandID, keyText)
	if err != nil {
		t.Fatal(err)
	}
	for i, body := range []string{generate, edit} {
		req, err := http.NewRequestWithContext(t.Context(), "POST", f.server.URL+"/v1beta/models/"+model+":generateContent", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Goog-Api-Key", keyText)
		req.Header.Set("Idempotency-Key", uuid.NewString())
		res, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		wire, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || !strings.Contains(string(wire), png) {
			t.Fatal(res.StatusCode, string(wire))
		}
		var row usage.Request
		if err := f.a.DB.Where("id=?", res.Header.Get("X-TokenHub-Request-ID")).Take(&row).Error; err != nil {
			t.Fatal(err)
		}
		if row.Operation != []modelruntime.Operation{modelruntime.Image, modelruntime.ImageEdit}[i] || row.Status != "completed" || row.ChargedATG.Cmp(ledger.FromInt64(20)) != 0 {
			t.Fatal(row.Operation, row.Status, row.ChargedATG)
		}
	}
	status, out, _ := f.call(t, "POST", "/v1/me/playground", map[string]any{"key_id": key.ID, "model": model, "capability": "image_edit", "input": "redraw", "file": png, "protocol": "gemini"}, uuid.NewString())
	if status != 200 || out["charged_atg"] != "20" || out["images"] == nil || calls.Load() != 3 {
		t.Fatalf("%d %v calls=%d", status, out, calls.Load())
	}
	assets, err := f.a.Ledger.CustomerAssetSummary(t.Context(), nil, f.a.Installation.OperatorID, customer, time.Now())
	if err != nil || assets.HeldATG.Sign() != 0 || assets.AvailableATG.Cmp(ledger.FromInt64(40)) != 0 {
		t.Fatal(err, assets.HeldATG, assets.AvailableATG)
	}
}
