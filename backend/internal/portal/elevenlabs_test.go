package portal

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

func TestElevenLabsSpeechInput(t *testing.T) {
	const voice = "JBFqnCBsd6RMkjVDRZzb"
	const body = `{"model_id":"public/speech","text":"您好，世界。"}`
	for _, query := range []string{"", "output_format=mp3_44100_128"} {
		input, err := elevenLabsSpeechInput(voice, query, []byte(body))
		if err != nil || input.Operation != modelruntime.Speech || input.Stream || input.PublicModel != "public/speech" ||
			string(input.Input) != `{"input":"您好，世界。"}` || string(input.Params) != `{"response_format":"mp3","voice":"JBFqnCBsd6RMkjVDRZzb"}` ||
			string(input.NativeBodyFor(modelruntime.ProtocolElevenLabsSpeech)) != body {
			t.Fatalf("unexpected speech request: %+v, %v", input, err)
		}
	}
	for _, tc := range []struct{ name, voice, query, body string }{
		{"voice is a single path segment", "voice/other", "", body},
		{"voice cannot traverse the path", "..", "", body},
		{"one output format", voice, "output_format=mp3_44100_128&output_format=mp3_44100_128", body},
		{"unsupported output format", voice, "output_format=mp3_44100_192", body},
		{"unsupported query", voice, "enable_logging=false", body},
		{"invalid query encoding", voice, "output_format=%0", body},
		{"no implicit supplier model", voice, "", `{"text":"hello"}`},
		{"case-sensitive request fields", voice, "", `{"model_id":"public/speech","TEXT":"hello"}`},
		{"duplicate JSON key", voice, "", `{"model_id":"public/speech","text":"first","text":"last"}`},
		{"empty text", voice, "", `{"model_id":"public/speech","text":"  "}`},
		{"invalid text type", voice, "", `{"model_id":"public/speech","text":42}`},
		{"trailing JSON", voice, "", body + ` {}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := elevenLabsSpeechInput(tc.voice, tc.query, []byte(tc.body)); !errors.Is(err, modelruntime.ErrInvalidRequest) {
				t.Fatalf("got %v, want a rejected request", err)
			}
		})
	}
}

func TestPostgresElevenLabsSpeechSharesAuthorizationAndUsage(t *testing.T) {
	const model = "brand/synthetic-speech"
	const upstreamModel = "eleven_multilingual_v2"
	const upstreamKey = "synthetic-elevenlabs-supplier-key"
	const voice = "JBFqnCBsd6RMkjVDRZzb"
	const prompt = "声学 test"
	const audio = "ID3\x04\x00synthetic audio"
	const path = "/v1/text-to-speech/" + voice
	var dispatches atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dispatch := dispatches.Add(1)
		target := path
		if dispatch == 1 {
			target += "?output_format=mp3_44100_128"
		}
		if r.Method != http.MethodPost || r.URL.RequestURI() != target ||
			r.Header.Get("xi-api-key") != upstreamKey || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected supplier request %s %s", r.Method, r.URL.RequestURI())
		}
		var input struct {
			ModelID  string             `json:"model_id"`
			Text     string             `json:"text"`
			Settings map[string]float64 `json:"voice_settings"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.ModelID != upstreamModel || input.Text != prompt {
			t.Errorf("supplier received a changed request: %+v, %v", input, err)
		}
		if dispatch == 2 && input.Settings["stability"] != 0.5 {
			t.Error("missing voice options")
		}
		w.Header().Set("Content-Type", "audio/mpeg")
		fmt.Fprint(w, audio)
	}))
	t.Cleanup(upstream.Close)
	f := setupPortal(t)
	f.client.Timeout = 10 * time.Second
	seedElevenLabsSpeechModel(t, f, model, upstreamModel, upstreamKey, upstream.URL)
	customer, secret := f.modelTaskClient(t, "elevenlabs-client@model-task.test")
	key, err := f.a.Usage.AuthenticateKey(t.Context(), f.a.Installation.BrandID, secret)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.a.Usage.UpdateKey(t.Context(), customer, key.ID, key.Version, usage.KeyInput{
		Name: key.Name, Period: ledger.Lifetime, Timezone: "UTC", ModelIDs: []string{model},
	}); err != nil {
		t.Fatal(err)
	}
	call := func(route, host, payload, idempotency, header string) (int, http.Header, string) {
		t.Helper()
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, f.server.URL+route, strings.NewReader(payload))
		if err != nil {
			t.Fatal(err)
		}
		request.Host = host
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Idempotency-Key", idempotency)
		if header == "Authorization" {
			request.Header.Set(header, "Bearer "+secret)
		} else {
			request.Header.Set(header, secret)
		}
		response, err := f.client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode, response.Header, string(raw)
	}
	payload := fmt.Sprintf(`{"model_id":%q,"text":%q}`, model, prompt)
	for _, tc := range []struct {
		route, host, payload, header, code string
		status                             int
	}{
		{path, "", payload, "Authorization", "invalid_api_key", http.StatusUnauthorized},
		{path, "unverified-voice.example.test", payload, "xi-api-key", "unknown_brand", http.StatusNotFound},
		{path, "", `{"model_id":"another-model","text":"hello"}`, "xi-api-key", "forbidden", http.StatusForbidden},
		{path + "?output_format=wav_44100", "", payload, "xi-api-key", "invalid_input", http.StatusBadRequest},
	} {
		status, headers, body := call(tc.route, tc.host, tc.payload, uuid.NewString(), tc.header)
		assertElevenLabsError(t, status, tc.status, body, tc.code)
		if headers.Get("X-TokenHub-Request-ID") != "" {
			t.Fatal("invalid request was admitted")
		}
	}
	if dispatches.Load() != 0 {
		t.Fatal("invalid request reached the supplier")
	}
	const idempotency = "elevenlabs-speech"
	var requestID string
	for _, route := range []string{path, path + "?output_format=mp3_44100_128"} {
		status, headers, body := call(route, "", payload, idempotency, "xi-api-key")
		id := headers.Get("X-TokenHub-Request-ID")
		if status != http.StatusOK || body != audio || headers.Get("Content-Type") != "audio/mpeg" ||
			headers.Get("X-TokenHub-Request-Status") != "completed" || id == "" || requestID != "" && requestID != id {
			t.Fatalf("unexpected speech result or replay: %d %v %q", status, headers, body)
		}
		requestID = id
	}
	status, _, body := call("/v1/text-to-speech/different-voice", "", payload, idempotency, "xi-api-key")
	assertElevenLabsError(t, status, http.StatusConflict, body, "version_conflict")
	rows, err := f.a.Usage.ListRequests(t.Context(), customer, 10, nil)
	if err != nil || dispatches.Load() != 1 || len(rows) != 1 {
		t.Fatalf("expected a single metered dispatch, got %d dispatches and %d requests: %v", dispatches.Load(), len(rows), err)
	}
	row := rows[0]
	if row.ID != requestID || row.Operation != modelruntime.Speech || row.ModelID != model || row.Source != usage.SourceAPI ||
		row.Status != "completed" || row.ChargedATG.String() != "0.14" {
		t.Fatalf("speech did not settle through the public model: %+v", row)
	}
	extension := strings.TrimSuffix(payload, "}") + `,"voice_settings":{"stability":0.5}}`
	status, _, body = call(path, "", extension, "unsupported-standard", "xi-api-key")
	if status != 400 || dispatches.Load() != 1 {
		t.Fatalf("should not drop voice settings %d %s", status, body)
	}
	if err := f.a.DB.Exec("UPDATE tokenhub_model_pools SET forwarding='direct'").Error; err != nil {
		t.Fatal(err)
	}
	status, _, body = call(path, "", extension, "voice-options", "xi-api-key")
	if status != 200 || body != audio {
		t.Fatalf("direct speech: %d %s", status, body)
	}
	status, _, body = call(path, "", strings.Replace(extension, "0.5", "0.6", 1), "voice-options", "xi-api-key")
	assertElevenLabsError(t, status, 409, body, "version_conflict")
	rows, err = f.a.Usage.ListRequests(t.Context(), customer, 10, nil)
	if err != nil || dispatches.Load() != 2 || len(rows) != 2 || rows[0].ChargedATG.String() != "0.14" {
		t.Fatalf("direct speech usage: %+v %v", rows, err)
	}
}

func assertElevenLabsError(t *testing.T, status, expected int, body, code string) {
	t.Helper()
	var response struct {
		Detail struct{ Status, Message string }
	}
	if status != expected || json.Unmarshal([]byte(body), &response) != nil || response.Detail.Status != code || response.Detail.Message == "" {
		t.Fatalf("wanted ElevenLabs error %d %s, got %d %s", expected, code, status, body)
	}
}

func seedElevenLabsSpeechModel(t *testing.T, f *testApp, model, supplierModel, supplierKey, endpoint string) {
	t.Helper()
	ctx, cat, platform := t.Context(), f.a.Catalog, f.a.Installation.OperatorID
	provider, credential := uuid.NewString(), uuid.NewString()
	capabilities := []modelruntime.Capability{{Operation: modelruntime.Speech}}
	public := catalog.PublicModel{ID: model, Identity: model, Capabilities: capabilities}
	if err := cat.SavePublicModel(ctx, platform, public, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := cat.SaveCredential(ctx, platform, credential, provider, "ElevenLabs fixture", supplierKey, true, 0); err != nil {
		t.Fatal(err)
	}
	upstream := catalog.UpstreamModel{
		ID: uuid.NewString(), PublicModelID: model, Identity: model, ProviderID: provider, Provider: "elevenlabs",
		Model: supplierModel, CredentialID: credential, ProviderBaseURL: endpoint, Enabled: true, Healthy: true, Capabilities: capabilities,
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
		Layer: "regular", EffectiveAt: time.Now().Add(-time.Hour), Published: true, NoticeID: "ElevenLabs speech fixture",
		Rule: catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{{Key: "input_text_characters", Unit: "character", Per: "1", Rate: "0.02"}}},
	}
	if err := cat.PublishPrice(ctx, platform, price); err != nil {
		t.Fatal(err)
	}
}
