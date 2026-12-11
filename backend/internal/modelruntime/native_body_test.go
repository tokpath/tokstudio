package modelruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

func TestNativeChatBodyPreservesToolsAndStreamingOptions(t *testing.T) {
	const body = `{"model":"public-model","stream":true,"messages":[{"role":"user","content":"Hi"}],"max_tokens":8,"stream_options":{"include_usage":false,"include_obfuscation":false},"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{},"required":[]}}}],"tool_choice":"required"}`
	r, err := DecodeProtocol("request", Chat, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	for _, provider := range []string{"openai", "openrouter"} {
		a := testAttempt("", testCapability(Chat, true))
		a.Provider = provider
		wire, err := prepareNativeBody(a, r)
		if err != nil {
			t.Fatal(err)
		}
		want := strings.NewReplacer("public-model", a.UpstreamModel, `"include_usage":false`, `"include_usage":true`).Replace(body)
		if string(wire) != want || string(r.NativeBodyFor(ProtocolOpenAIChat)) != body {
			t.Fatalf("%s sent %s", provider, wire)
		}
	}
	a := testAttempt("", testCapability(Chat, true))
	a.Provider = "anthropic"
	if wire, err := prepareNativeBody(a, r); err != nil || wire != nil {
		t.Fatalf("raw body escaped the protocol: %s, %v", wire, err)
	}
	a.Provider, a.SubscriptionKind = "openai", "codex"
	if wire, err := prepareNativeBody(a, r); err != nil || wire != nil {
		t.Fatalf("raw body escaped the subscription gate: %s, %v", wire, err)
	}
}

func TestNativeResponseBodyDoesNotSurviveContextExpansion(t *testing.T) {
	const body = `{"model":"public-model","input":"Hello","max_output_tokens":9}`
	r, err := DecodeProtocol("request", Responses, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	a := testAttempt("", testCapability(Responses, false))
	wire, err := prepareNativeBody(a, r)
	if err != nil || string(wire) != strings.Replace(body, "public-model", a.UpstreamModel, 1) {
		t.Fatalf("wire body = %s, %v", wire, err)
	}
	encoded, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var restored Request
	if err := json.Unmarshal(encoded, &restored); err != nil || restored.NativeBodyFor(ProtocolOpenAIResponses) != nil {
		t.Fatalf("native body must be memory-only: %s, %v", encoded, err)
	}
	if err := r.ResponsesContext([]json.RawMessage{json.RawMessage(`{"role":"assistant","content":"Previous turn"}`)}); err != nil {
		t.Fatal(err)
	}
	if wire, err := prepareNativeBody(a, r); err != nil || wire != nil {
		t.Fatalf("raw body escaped context expansion: %s, %v", wire, err)
	}
}

func TestNativeChatRejectsAmbiguousAndManagedParameters(t *testing.T) {
	for _, fragment := range []string{
		`"model":"smuggled-model"`,
		`"MODEL":"smuggled-model"`,
		`"stream":true,"stream":false`,
		`"stream":null`,
		`"max_tokens":20,"max_completion_tokens":21`,
	} {
		body := `{"model":"public-model","messages":[{"role":"user","content":"Hello"}],` + fragment + "}"
		if _, err := DecodeProtocol("request", Chat, []byte(body)); !errors.Is(err, ErrInvalidRequest) {
			t.Errorf("ambiguous fields %s returned %v", fragment, err)
		}
	}
	for _, fragment := range []string{
		`"provider":{"order":["other"]}`,
		`"models":["other"]`,
		`"apiKey":"replacement"`,
		`"store":true`,
	} {
		body := `{"model":"public-model","messages":[{"role":"user","content":"Hello"}],` + fragment + "}"
		r, err := DecodeProtocol("request", Chat, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := prepareNativeBody(testAttempt("", testCapability(Chat, false)), r); !errors.Is(err, ErrUnsupported) {
			t.Errorf("managed fields %s returned %v", fragment, err)
		}
	}
}

func TestNativeResponsesRetainsTypedPathForExistingManagedFeatures(t *testing.T) {
	for _, fragment := range []string{
		`"conversation":"existing-state"`,
		`"tools":[{"type":"image_generation"}]`,
	} {
		body := `{"model":"public-model","input":"Hello",` + fragment + "}"
		r, err := DecodeProtocol("request", Responses, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		if wire, err := prepareNativeBody(testAttempt("", testCapability(Responses, false)), r); err != nil || wire != nil {
			t.Errorf("managed fields %s selected wire body %s, %v", fragment, wire, err)
		}
		if err := DecodePreserved(r.Params, &schemas.ResponsesParameters{}); err != nil {
			t.Errorf("managed fields %s no longer work through typed path: %v", fragment, err)
		}
	}
}

func TestBifrostTypedResponsesRetainsImageToolMetering(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			MaxOutputTokens int `json:"max_output_tokens"`
			Tools           []struct{ Type string }
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil || body.MaxOutputTokens != 16 ||
			len(body.Tools) != 1 || body.Tools[0].Type != "image_generation" {
			t.Errorf("unexpected typed image tool request: %+v, %v", body, err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"response","object":"response","model":"upstream-exact-model","status":"completed","output":[{"id":"image-call","type":"image_generation_call","status":"completed","result":"aW1hZ2U="}],"usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}`)
	}))
	t.Cleanup(server.Close)
	r, err := DecodeProtocol("request", Responses, []byte(`{"model":"public-model","input":"Draw a picture","max_output_tokens":10,"tools":[{"type":"image_generation"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	profile := BillingProfile{
		Input:  []BillingItem{{Modality: "all", Template: "tokens"}},
		Output: []BillingItem{{Modality: "image", Template: "images"}},
	}
	out, err := newTestRuntime(t).Execute(t.Context(), testAttempt(server.URL+"/v1/responses", profile.Capability(Responses, false)), r, nil)
	if err != nil || out.State != "completed" || !out.Usage.Reliable {
		t.Fatalf("image tool execution: %+v, %v", out.State, err)
	}
	if measured := qmap(out.Usage)["output_image_images"]; measured == nil || measured.Cmp(big.NewRat(1, 1)) != 0 {
		t.Fatalf("expected one billed image, got %+v", out.Usage.Measurements)
	}
}

func TestNativeMessagesKeepsVendorFieldsOnAnthropic(t *testing.T) {
	const body = `{"model":"public-model","max_tokens":20,"messages":[{"role":"user","content":"Hello"}],"top_k":4,"tools":[{"name":"lookup","input_schema":{"type":"object","properties":{},"required":[]}}]}`
	r, err := DecodeProtocol("request", Messages, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range []Operation{Chat, Responses} {
		in, err := MessagesForOperation(r, op)
		if err != nil {
			t.Fatal(err)
		}
		a := testAttempt("", DefaultBilling(op).Capability(op, false))
		if in.SupportsProtocolFor("openai", "") {
			t.Fatal("Messages-only field was admitted to a bridge that would drop it")
		}
		a.Provider = "anthropic"
		wire, err := prepareNativeBody(a, in)
		if err != nil || string(wire) != strings.Replace(body, "public-model", a.UpstreamModel, 1) {
			t.Fatalf("%s native body %s, %v", op, wire, err)
		}
	}
}

func TestBridgeAcceptsEmptyToolRequiredWithoutIgnoringUnknownFields(t *testing.T) {
	for _, op := range []Operation{Chat, Messages} {
		tool := `{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{},"required":[]}}}`
		if op == Messages {
			tool = `{"name":"lookup","input_schema":{"type":"object","properties":{},"required":[]}}`
		}
		body := `{"model":"public-model","max_tokens":20,"messages":[{"role":"user","content":"Hello"}],"tools":[` + tool + "]}"
		r, err := DecodeProtocol("request", op, []byte(body))
		if err != nil {
			t.Fatal(err)
		}
		r, err = ResponsesFromClient(r)
		if err != nil || !r.SupportsProtocolFor("openai", "") || !strings.Contains(string(r.Params), `"name":"lookup"`) {
			t.Fatalf("%s conversion returned %s, %v", op, r.Params, err)
		}
	}
	for _, body := range []string{
		`{"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object","properties":{},"$schema":"unhandled"}}}]}`,
		`{"tools":[{"type":"function","required":[],"function":{"name":"lookup"}}]}`,
	} {
		if err := DecodePreserved(json.RawMessage(body), &schemas.ChatParameters{}); !errors.Is(err, ErrUnsupported) {
			t.Errorf("unhandled field was accepted: %s, %v", body, err)
		}
	}
}

func TestGeminiNativeOutputPreservesThoughtSignature(t *testing.T) {
	const body = `{"modelVersion":"private-model","api_key":"must-not-return","candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"x":1}},"thoughtSignature":"c2ln"}]}}]}`
	reply := &schemas.BifrostChatResponse{ExtraFields: schemas.BifrostResponseExtraFields{RawResponse: body}}
	output := geminiNativeOutput(reply, "public-model")
	if !strings.Contains(string(output), `"thoughtSignature":"c2ln"`) ||
		!strings.Contains(string(output), `"modelVersion":"public-model"`) ||
		strings.Contains(string(output), "private-model") || strings.Contains(string(output), "must-not-return") {
		t.Fatalf("native Gemini response = %s", output)
	}
	if !((Event{NativeBody: output}).HasDeliverableOutput()) {
		t.Fatal("a native function call must count as delivered output")
	}
}

func TestBifrostNativeGeminiResponseAndStream(t *testing.T) {
	const requestBody = `{"contents":[{"role":"user","parts":[{"text":"Hello"}]}],"generationConfig":{"maxOutputTokens":8}}`
	const responseBody = `{"modelVersion":"gemini-native-private","candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"lookup","args":{"x":1}},"thoughtSignature":"c2ln"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":3,"totalTokenCount":8}}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		wire, err := io.ReadAll(req.Body)
		if err != nil || string(wire) != requestBody ||
			req.Header.Get("x-goog-api-key") != "platform-secret-do-not-log" {
			t.Errorf("unexpected native Gemini request: %s, %v", wire, err)
		}
		switch req.URL.RequestURI() {
		case "/native/v1beta/models/gemini-native-private:generateContent":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, responseBody)
		case "/native/v1beta/models/gemini-native-private:streamGenerateContent?alt=sse":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\n", responseBody)
		default:
			t.Errorf("unexpected Gemini URL %s", req.URL.RequestURI())
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	base := server.URL + "/native/v1beta"
	b, err := NewBifrost(t.Context(), BifrostConfig{
		AllowTestLoopback: true, Providers: []string{"gemini"}, Credentials: testCredentials{},
		EndpointGuard: func(_ context.Context, raw string) error {
			if raw != base {
				return ErrInvalidRequest
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			r := Request{
				ID: "request", PublicModel: "public-model", Operation: Chat, Stream: stream,
				Input: json.RawMessage(`[{"role":"user","content":"Hello"}]`), InputTypes: []string{"text"},
				Params: json.RawMessage(`{"max_completion_tokens":8}`),
			}
			if err := r.SetNativeBody(ProtocolGeminiGenerateContent, []byte(requestBody)); err != nil {
				t.Fatal(err)
			}
			a := testAttempt("", DefaultBilling(Chat).Capability(Chat, stream))
			a.Provider, a.UpstreamModel, a.ProviderBaseURL = "gemini", "gemini-native-private", base
			var frames []Event
			out, err := b.Execute(t.Context(), a, r, func(_ context.Context, event Event) error {
				frames = append(frames, event)
				return nil
			})
			if err != nil || out.State != "completed" || !out.Usage.Reliable {
				t.Fatalf("native Gemini execution: %s, %+v, %v", out.State, out.Usage, err)
			}
			body := out.Output
			if stream {
				if len(frames) != 1 || !frames[0].HasDeliverableOutput() {
					t.Fatalf("expected one deliverable Gemini stream frame, got %d", len(frames))
				}
				body = frames[0].NativeBody
			}
			if !strings.Contains(string(body), `"thoughtSignature":"c2ln"`) ||
				!strings.Contains(string(body), `"modelVersion":"public-model"`) ||
				strings.Contains(string(body), "gemini-native-private") {
				t.Fatalf("native Gemini response = %s", body)
			}
		})
	}
}
