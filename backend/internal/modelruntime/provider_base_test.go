package modelruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

func TestBifrostNativeCustomProviderURLs(t *testing.T) {
	type upstreamCall struct{ method, uri, geminiKey, elevenlabsKey, authorization string }
	calls := make(chan upstreamCall, 32)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- upstreamCall{r.Method, r.URL.RequestURI(), r.Header.Get("x-goog-api-key"), r.Header.Get("xi-api-key"), r.Header.Get("Authorization")}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"synthetic response"},"detail":{"message":"synthetic response"}}`)
	}))
	t.Cleanup(server.Close)
	var checked string
	b, err := NewBifrost(t.Context(), BifrostConfig{AllowTestLoopback: true, Providers: []string{"gemini", "elevenlabs"}, Credentials: testCredentials{}, EndpointGuard: func(_ context.Context, raw string) error {
		checked = raw
		if !strings.HasPrefix(raw, server.URL+"/") {
			return ErrInvalidRequest
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	const messages = `[{"role":"user","content":"hello"}]`
	const speechInput = `{"input":"hello"}`
	const voice = `{"voice":"voice_demo","response_format":"mp3"}`
	const geminiVoice = `{"voice":"Kore","response_format":"wav"}`
	const imageEdit = `{"images":[{"image":"iVBORw0KGgo="}],"prompt":"edit"}`
	const audio = `{"file":"c3ludGhldGlj","filename":"input.wav"}`
	const job = "models/veo-3.0-generate-001/operations/fake-operation"
	for _, tc := range []struct {
		name, provider, base, model string
		op                          Operation
		stream                      bool
		input, params, task, uri    string
	}{
		{"Gemini chat", "gemini", "/gemini", "gemini-2.5-flash", Chat, false, messages, ``, "", "/gemini/v1beta/models/gemini-2.5-flash:generateContent"},
		{"Gemini chat stream", "gemini", "/gemini/v1beta/", "gemini-2.5-flash", Chat, true, messages, ``, "", "/gemini/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse"},
		{"Gemini responses", "gemini", "/gemini", "gemini-2.5-flash", Responses, false, messages, ``, "", "/gemini/v1beta/models/gemini-2.5-flash:generateContent"},
		{"Gemini responses stream", "gemini", "/alternate/v1", "gemini-2.5-flash", Responses, true, messages, ``, "", "/alternate/v1/models/gemini-2.5-flash:streamGenerateContent?alt=sse"},
		{"Gemini embedding", "gemini", "/gemini", "gemini-embedding-001", Embedding, false, `["a","b"]`, ``, "", "/gemini/v1beta/models/gemini-embedding-001:batchEmbedContents"},
		{"Gemini Imagen", "gemini", "/gemini", "imagen-4.0-generate-001", Image, false, `{"prompt":"a lake"}`, ``, "", "/gemini/v1beta/models/imagen-4.0-generate-001:predict"},
		{"Gemini image editing", "gemini", "/gemini", "gemini-2.5-flash-image", ImageEdit, false, imageEdit, ``, "", "/gemini/v1beta/models/gemini-2.5-flash-image:generateContent"},
		{"Gemini speech", "gemini", "/gemini", "gemini-2.5-flash-preview-tts", Speech, false, speechInput, geminiVoice, "", "/gemini/v1beta/models/gemini-2.5-flash-preview-tts:generateContent"},
		{"Gemini speech stream", "gemini", "/gemini", "gemini-2.5-flash-preview-tts", Speech, true, speechInput, geminiVoice, "", "/gemini/v1beta/models/gemini-2.5-flash-preview-tts:streamGenerateContent?alt=sse"},
		{"Gemini transcription", "gemini", "/gemini", "gemini-2.5-flash", Transcription, false, audio, `{"file_format":"audio/wav"}`, "", "/gemini/v1beta/models/gemini-2.5-flash:generateContent"},
		{"Gemini transcription stream", "gemini", "/gemini", "gemini-2.5-flash", Transcription, true, audio, `{"file_format":"audio/wav"}`, "", "/gemini/v1beta/models/gemini-2.5-flash:streamGenerateContent?alt=sse"},
		{"Gemini video", "gemini", "/gemini", "veo-3.0-generate-001", Video, false, `{"prompt":"a lake"}`, ``, "", "/gemini/v1beta/models/veo-3.0-generate-001:predictLongRunning"},
		{"Gemini video retrieval", "gemini", "/gemini", "veo-3.0-generate-001", VideoRetrieve, false, `{}`, ``, job, "/gemini/v1beta/" + job},
		{"Gemini video download", "gemini", "/gemini", "veo-3.0-generate-001", VideoDownload, false, `{}`, ``, job, "/gemini/v1beta/" + job},
		{"ElevenLabs speech", "elevenlabs", "/voice/v1/", "eleven_multilingual_v2", Speech, false, speechInput, voice, "", "/voice/v1/text-to-speech/voice_demo?output_format=mp3_44100_128"},
		{"ElevenLabs explicit version speech", "elevenlabs", "/voice/v2/", "eleven_multilingual_v2", Speech, false, speechInput, voice, "", "/voice/v2/text-to-speech/voice_demo?output_format=mp3_44100_128"},
		{"ElevenLabs speech stream", "elevenlabs", "/voice", "eleven_multilingual_v2", Speech, true, speechInput, voice, "", "/voice/v1/text-to-speech/voice_demo/stream?output_format=mp3_44100_128"},
		{"ElevenLabs speech timestamps", "elevenlabs", "/voice", "eleven_multilingual_v2", Speech, false, speechInput, `{"voice":"voice_demo","with_timestamps":true}`, "", "/voice/v1/text-to-speech/voice_demo/with-timestamps?output_format=mp3_44100_128"},
		{"ElevenLabs sound generation", "elevenlabs", "/voice", "eleven_text_to_sound_v2", Speech, false, speechInput, ``, "", "/voice/v1/sound-generation?output_format=mp3_44100_128"},
		{"ElevenLabs transcription", "elevenlabs", "/voice/v1", "scribe_v1", Transcription, false, audio, ``, "", "/voice/v1/speech-to-text"},
		{"ElevenLabs explicit version transcription", "elevenlabs", "/voice/v2", "scribe_v1", Transcription, false, audio, ``, "", "/voice/v2/speech-to-text"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			capability := tc.op
			method := http.MethodPost
			if tc.task != "" {
				capability = Video
				method = http.MethodGet
			}
			a := testAttempt("", testCapability(capability, tc.stream))
			a.Provider, a.UpstreamModel, a.ProviderBaseURL, a.TaskID = tc.provider, tc.model, server.URL+tc.base, tc.task
			r := Request{ID: a.RequestID, PublicModel: a.PublicModel, Operation: tc.op, Stream: tc.stream, Input: json.RawMessage(tc.input), Params: json.RawMessage(tc.params), InputTypes: []string{"text"}}
			out, err := b.Execute(t.Context(), a, r, func(context.Context, Event) error { return nil })
			if checked != a.ProviderBaseURL {
				t.Error("the configured base URL was not checked by the endpoint guard")
			}
			if err == nil || out.ProviderStatus != http.StatusUnauthorized {
				t.Errorf("mock's status was not returned: result=%+v error=%v", out, err)
			}
			select {
			case call := <-calls:
				if call.method != method || call.uri != tc.uri {
					t.Errorf("got %s %s, want %s %s", call.method, call.uri, method, tc.uri)
				}
				const key = "platform-secret-do-not-log"
				if call.authorization != "" || tc.provider == "gemini" && (call.geminiKey != key || call.elevenlabsKey != "") || tc.provider == "elevenlabs" && (call.elevenlabsKey != key || call.geminiKey != "") {
					t.Error("incorrect authentication header")
				}
			default:
				t.Error("no request reached the configured upstream")
			}
		})
	}
	a := testAttempt("", testCapability(Chat, false))
	a.Provider, a.ProviderBaseURL = "gemini", "https://blocked.example/v1beta"
	r := Request{ID: a.RequestID, PublicModel: a.PublicModel, Operation: Chat, Input: json.RawMessage(messages), InputTypes: []string{"text"}}
	if _, err = b.Execute(t.Context(), a, r, nil); !errors.Is(err, ErrInvalidRequest) || checked != a.ProviderBaseURL {
		t.Fatalf("custom endpoint bypassed its guard: %v", err)
	}
}

func TestBifrostNativeDefaultProviderHosts(t *testing.T) {
	hosts := make(chan string, 2)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			t.Errorf("official HTTPS request used %s instead of CONNECT", r.Method)
		}
		hosts <- r.Host
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(proxy.Close)
	client, err := initSDK(t.Context(), runtimeAccount{
		providers: map[schemas.ModelProvider]bool{schemas.Gemini: true, schemas.Elevenlabs: true},
		proxy:     &schemas.ProxyConfig{Type: schemas.HTTPProxy, URL: schemas.NewSecretVar(proxy.URL)},
	})
	if err != nil {
		t.Fatal(err)
	}
	b := &Bifrost{client: client, config: BifrostConfig{
		Providers: []string{"gemini", "elevenlabs"}, Credentials: testCredentials{},
		EndpointGuard: func(context.Context, string) error {
			t.Error("a blank override should use the built-in provider address")
			return ErrInvalidRequest
		},
	}}
	t.Cleanup(b.Close)
	for _, tc := range []struct {
		provider, host, model, input, params string
		op                                   Operation
	}{
		{"gemini", "generativelanguage.googleapis.com:443", "gemini-2.5-flash", `[{"role":"user","content":"hello"}]`, "", Chat},
		{"elevenlabs", "api.elevenlabs.io:443", "eleven_multilingual_v2", `{"input":"hello"}`, `{"voice":"voice_demo"}`, Speech},
	} {
		a := testAttempt("", testCapability(tc.op, false))
		a.Provider, a.UpstreamModel = tc.provider, tc.model
		r := Request{ID: a.RequestID, PublicModel: a.PublicModel, Operation: tc.op, Input: json.RawMessage(tc.input), Params: json.RawMessage(tc.params), InputTypes: []string{"text"}}
		if _, err := b.Execute(t.Context(), a, r, nil); err == nil {
			t.Fatal("the capturing proxy must block the request")
		}
		select {
		case host := <-hosts:
			if host != tc.host {
				t.Errorf("%s default address is %s, want %s", tc.provider, host, tc.host)
			}
		default:
			t.Errorf("no CONNECT request for %s", tc.provider)
		}
	}
}

func TestBifrostCustomOpenRouterUsesConfiguredOriginAndPath(t *testing.T) {
	calls := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer platform-secret-do-not-log" {
			t.Error("custom OpenRouter request had incorrect authentication")
		}
		calls <- r.URL.RequestURI()
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"message":"synthetic response"}}`)
	}))
	t.Cleanup(server.Close)
	endpoint := server.URL + "/gateway/api/v1/chat/completions"
	b, err := NewBifrost(t.Context(), BifrostConfig{
		Providers: []string{"openrouter"}, Credentials: testCredentials{}, AllowTestLoopback: true,
		EndpointGuard: func(_ context.Context, address string) error {
			if address != endpoint {
				return ErrInvalidRequest
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	a := testAttempt(endpoint, testCapability(Chat, false))
	a.Provider, a.UpstreamModel = "openrouter", "vendor/fixture-model"
	request := Request{
		ID: a.RequestID, PublicModel: a.PublicModel, Operation: Chat,
		Input: json.RawMessage(`[{"role":"user","content":"hello"}]`), InputTypes: []string{"text"},
	}
	out, err := b.Execute(t.Context(), a, request, nil)
	if err == nil || out.ProviderStatus != http.StatusUnauthorized {
		t.Fatalf("mock's status was not returned: %+v %v", out, err)
	}
	select {
	case path := <-calls:
		if path != "/gateway/api/v1/chat/completions" {
			t.Fatal("wrong configured endpoint path", path)
		}
	default:
		t.Fatal("configured OpenRouter endpoint received no request")
	}
}
