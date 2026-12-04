package portal

import (
	"context"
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
	"gorm.io/gorm"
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

func TestPostgresGeminiNativeTextSharesAuthorizationAndUsage(t *testing.T) {
	f := setupPortal(t)
	f.client.Timeout = 10 * time.Second
	const model = "owner/gemini%2Falias"
	const upstreamModel = "gemini-2.5-flash"
	const upstreamKey = "fixture-gemini-provider-key"
	const candidates = `{"candidates":[{"index":0,"content":{"role":"model","parts":[{"text":"Hello"}]},"finishReason":"MAX_TOKENS"}],"usageMetadata":{"promptTokenCount":8,"candidatesTokenCount":3,"totalTokenCount":11},"modelVersion":"gemini-2.5-flash","responseId":"fixture-reply"}`
	var dispatches atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dispatches.Add(1)
		if r.Header.Get("X-Goog-Api-Key") != upstreamKey {
			t.Error("upstream missed the verified supplier credential")
		}
		var in gemini.GeminiGenerationRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.SystemInstruction == nil ||
			len(in.SystemInstruction.Parts) != 1 || in.SystemInstruction.Parts[0].Text != "Be concise." ||
			len(in.Contents) != 3 || in.Contents[1].Role != "model" || len(in.Contents[2].Parts) != 2 ||
			in.Contents[2].Parts[0].Text != "Three" || in.Contents[2].Parts[1].Text != "Four" ||
			in.GenerationConfig.MaxOutputTokens != 32 || in.GenerationConfig.Temperature == nil ||
			*in.GenerationConfig.Temperature != 0 || in.GenerationConfig.TopP == nil || *in.GenerationConfig.TopP != 0.5 ||
			len(in.GenerationConfig.StopSequences) != 1 || in.GenerationConfig.StopSequences[0] != "END" {
			t.Errorf("supplier received a changed request: %+v %v", in, err)
		}
		switch r.URL.Path {
		case "/v1beta/models/" + upstreamModel + ":generateContent":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, candidates)
		case "/v1beta/models/" + upstreamModel + ":streamGenerateContent":
			if r.URL.Query().Get("alt") != "sse" {
				t.Error("supplier stream did not request SSE")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\n", candidates)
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
	rows, err := f.a.Usage.ListRequests(t.Context(), customer, 10, nil)
	if err != nil || len(rows) != 2 || dispatches.Load() != 2 {
		t.Fatalf("requests=%+v, dispatches=%d, err=%v", rows, dispatches.Load(), err)
	}
	for _, row := range rows {
		if row.Source != usage.SourceAPI || row.ModelID != model || row.Status != "completed" || row.ChargedATG.String() != "0.011" {
			t.Fatalf("native request bypassed shared settlement: %+v", row)
		}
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
	ctx, cat, platform := t.Context(), f.a.Catalog, f.a.Installation.OperatorID
	provider, credential := uuid.NewString(), uuid.NewString()
	public := catalog.PublicModel{ID: model, Identity: model, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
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
	if err := cat.PublishPrice(ctx, platform, price, func(ctx context.Context, db *gorm.DB, _ catalog.PriceVersion) error {
		_, err := f.a.Cooperation.Coverage(ctx, db, platform, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
