package modelruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDirectProtocolPathsAndUsage(t *testing.T) {
	const geminiRequest = `{"contents":[{"parts":[{"text":"hello"}]}],"generationConfig":{"topK":5}}`
	const geminiResult = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]}}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":2,"totalTokenCount":5},"modelVersion":"aliased","vendor":true}`
	const speechRequest = `{"text":"hello","model_id":"public-model","voice_settings":{"stability":0.5}}`
	const chat = `{"model":"public-model","messages":[{"role":"user","content":"hello"}]}`
	b := newTestRuntime(t)
	for _, tc := range []struct {
		name                      string
		op                        Operation
		canonical                 string
		native                    NativeProtocol
		body, path, header, reply string
		stream                    bool
	}{
		{"gemini-gen", Image, `{"model":"public-model","prompt":"test"}`, ProtocolGeminiGenerateContent, `{"contents":[{"parts":[{"text":"test"}]}],"generationConfig":{"responseModalities":["IMAGE"]}}`, "/proxy/v1beta/models/upstream-exact-model:generateContent", "x-goog-api-key", `{"modelVersion":"upstream-exact-model","candidates":[{"content":{"parts":[{"inlineData":{"data":"dGVzdA==","mimeType":"image/png"}}]}}]}`, false},
		{"gemini", Chat, chat, ProtocolGeminiGenerateContent, geminiRequest, "/proxy/v1beta/models/upstream-exact-model:generateContent", "x-goog-api-key", geminiResult, false},
		{"gemini-sse", Chat, chat, ProtocolGeminiGenerateContent, geminiRequest, "/proxy/v1beta/models/upstream-exact-model:streamGenerateContent?alt=sse", "x-goog-api-key", geminiResult, true},
		{"speech", Speech, `{"model":"public-model","input":"hello","voice":"alloy","response_format":"mp3","speed":1.2}`, "", "", "/proxy/v1/audio/speech", "Authorization", "binaryvoice", false},
		{"eleven", Speech, `{"model":"public-model","input":"hello","voice":"JBFqnCBsd6RMkjVDRZzb","response_format":"mp3"}`, ProtocolElevenLabsSpeech, speechRequest, "/proxy/v1/text-to-speech/JBFqnCBsd6RMkjVDRZzb", "xi-api-key", "binaryvoice", false},
		{"responses", Responses, `{"model":"public-model","input":"hello","tools":[{"type":"function","name":"echo","parameters":{"type":"object","required":[]}}]}`, "", "", "/proxy/v1/responses", "Authorization", `{"id":"resp","model":"private","output":[{"type":"message","content":[{"type":"output_text","text":"hi"}]}],"usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}`, false},
		{"image", Image, `{"model":"public-model","prompt":"hello","custom":true}`, "", "", "/proxy/v1/images/generations", "Authorization", `{"data":[{"b64_json":"dGVzdA==","vendor":true}]}`, false},
		{"embed", Embedding, `{"model":"public-model","input":"hello"}`, "", "", "/proxy/v1/embeddings", "Authorization", `{"data":[{"index":0,"embedding":[0.2]}],"usage":{"prompt_tokens":3,"total_tokens":3}}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, err := DecodeProtocol("request", tc.op, []byte(tc.canonical))
			if err != nil {
				t.Fatal(err)
			}
			input.Stream = tc.stream
			expected := tc.canonical
			if tc.native != "" {
				if err = input.SetNativeBody(tc.native, []byte(tc.body)); err != nil {
					t.Fatal(err)
				}
				expected = tc.body
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				raw, _ := io.ReadAll(req.Body)
				if req.RequestURI != tc.path || req.Header.Get(tc.header) == "" || string(raw) != strings.Replace(expected, "public-model", "upstream-exact-model", 1) {
					t.Errorf("invalid forwarding for %s, auth present=%t body=%s", req.RequestURI, req.Header.Get(tc.header) != "", string(raw))
				}
				switch {
				case tc.stream:
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, "data: "+tc.reply+"\n\n")
					w.(http.Flusher).Flush()
				case tc.op == Speech:
					w.Header().Set("Content-Type", "audio/mpeg")
					fmt.Fprint(w, tc.reply)
				default:
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, tc.reply)
				}
			}))
			defer server.Close()
			a := testAttempt(server.URL+"/proxy/v1/chat/completions", DefaultBilling(tc.op).Capability(tc.op, tc.stream))
			a.Direct = true
			var events []Event
			out, err := b.Execute(t.Context(), a, input, func(_ context.Context, e Event) error { events = append(events, e); return nil })
			if err != nil || out.State != "completed" || !out.Usage.Reliable {
				t.Fatal(err, out.State, out.Usage, string(out.Output))
			}
			if tc.stream && (len(events) != 1 || !json.Valid(events[0].NativeBody)) {
				t.Fatal(events)
			}
			if tc.op == Speech && string(out.Binary) != tc.reply {
				t.Fatal(out.ContentType)
			}
		})
	}
}

func TestDirectMultipartReplayChangesOnlyModel(t *testing.T) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	_ = w.WriteField("model", "alias")
	_ = w.WriteField("quality", "high")
	content := []byte{0, 1, 255, 13, 10, 3}
	for _, name := range []string{"one.jpg", "two.jpg"} {
		fw, _ := w.CreateFormFile("image[]", name)
		_, _ = fw.Write(content)
	}
	_ = w.Close()
	request, err := DecodeProtocol("request", ImageEdit, []byte(`{"model":"alias","prompt":"edit","image":"https://example.com/one.jpg"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.SetMultipart(w.FormDataContentType(), body.Bytes())
	payload, err := request.MarshalQueued()
	if err != nil {
		t.Fatal(err)
	}
	var replay Request
	if err = replay.UnmarshalQueued(payload); err != nil {
		t.Fatal(err)
	}
	mapped, err := replay.mappedForm("upstream")
	if err != nil || !bytes.Equal(mapped, bytes.Replace(body.Bytes(), []byte("alias"), []byte("upstream"), 1)) {
		t.Fatal(err, "unexpected upload rewrite")
	}
}
