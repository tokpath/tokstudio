package modelruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tokpath/tokstudio/backend/internal/subscriptionauth"
)

// BifrostConfig permits platform-owned credentials only. EndpointGuard must
// enforce the platform's URL allowlist and DNS/private-network policy for a
// configured endpoint. It is deliberately not supplied by customer requests.
type BifrostConfig struct {
	Costs                     CostMeter
	Providers                 []string
	Credentials               CredentialSource
	Subscriptions             SubscriptionCredentialSource
	EndpointGuard             func(context.Context, string) error
	ResourceGuard             func(context.Context, string) error
	AllowTestLoopback         bool
	subscriptionTestEndpoints map[string]string
}
type Bifrost struct {
	client          *bifrost.Bifrost
	config          BifrostConfig
	egress          *egressProxy
	providerClients providerBaseClients
}

func NewBifrost(ctx context.Context, c BifrostConfig) (*Bifrost, error) {
	if c.Credentials == nil {
		return nil, ErrInvalidRequest
	}
	providers := map[schemas.ModelProvider]bool{}
	for _, name := range c.Providers {
		p := schemas.ModelProvider(name)
		switch p {
		case schemas.OpenAI, schemas.Anthropic, schemas.Gemini, schemas.OpenRouter, schemas.Elevenlabs:
		default:
			return nil, fmt.Errorf("unsupported configured provider %q", name)
		}
		providers[p] = true
	}
	egress, e := newEgressProxy(c.AllowTestLoopback)
	if e != nil {
		return nil, e
	}
	proxy := egress.config()
	client, e := initSDK(ctx, runtimeAccount{providers: providers, proxy: proxy})
	if e != nil {
		egress.close()
		return nil, fmt.Errorf("initialize bifrost: %w", e)
	}
	return &Bifrost{
		client: client, config: c, egress: egress,
		providerClients: providerBaseClients{ctx: ctx, proxy: proxy, clients: make(map[providerBaseRoute]*providerBaseClient)},
	}, nil
}
func (b *Bifrost) Close() {
	if b != nil && b.client != nil {
		b.providerClients.close()
		b.client.Shutdown()
		if b.egress != nil {
			b.egress.close()
		}
	}
}

type runtimeAccount struct {
	providers map[schemas.ModelProvider]bool
	proxy     *schemas.ProxyConfig
	baseURL   string
}

func initSDK(ctx context.Context, account runtimeAccount) (*bifrost.Bifrost, error) {
	return bifrost.Init(ctx, schemas.BifrostConfig{Account: account, Logger: privateLogger{}, Tracer: &schemas.NoOpTracer{}, InitialPoolSize: 0})
}

func (a runtimeAccount) GetConfiguredProviders() ([]schemas.ModelProvider, error) {
	out := make([]schemas.ModelProvider, 0, len(a.providers))
	for p := range a.providers {
		out = append(out, p)
	}
	return out, nil
}
func (a runtimeAccount) GetKeysForProvider(context.Context, schemas.ModelProvider) ([]schemas.Key, error) {
	return nil, fmt.Errorf("an explicitly selected attempt credential is required")
}
func (a runtimeAccount) GetConfigForProvider(p schemas.ModelProvider) (*schemas.ProviderConfig, error) {
	if !a.providers[p] {
		return nil, ErrUnsupported
	}
	network := schemas.DefaultNetworkConfig
	network.MaxRetries = 0
	network.BaseURL = a.baseURL
	workers := schemas.DefaultConcurrencyAndBufferSize
	if a.baseURL != "" {
		workers = schemas.ConcurrencyAndBufferSize{Concurrency: 64, BufferSize: 256}
	}
	return &schemas.ProviderConfig{NetworkConfig: network, ProxyConfig: a.proxy, ConcurrencyAndBufferSize: workers}, nil
}

// The SDK may format bodies, credentials and provider error strings into logs.
// Technical observability comes from Result/attempt facts, never SDK messages.
type privateLogger struct{}

func (privateLogger) Debug(string, ...any)                   {}
func (privateLogger) Info(string, ...any)                    {}
func (privateLogger) Warn(string, ...any)                    {}
func (privateLogger) Error(string, ...any)                   {}
func (privateLogger) Fatal(string, ...any)                   {}
func (privateLogger) SetLevel(schemas.LogLevel)              {}
func (privateLogger) SetOutputType(schemas.LoggerOutputType) {}
func (privateLogger) LogHTTPRequest(schemas.LogLevel, string) schemas.LogEventBuilder {
	return schemas.NoopLogEvent
}

func (b *Bifrost) Execute(ctx context.Context, a Attempt, r Request, emit Emit) (out Result, err error) {
	out = Result{AttemptID: a.ID, State: "not_dispatched", ErrorCode: "request_not_dispatched", Usage: Usage{Source: "unknown"}}
	defer func() {
		if err == nil {
			return
		}
		var failure *UpstreamFailure
		if errors.As(err, &failure) {
			out.ProviderStatus = SafeProviderStatus(failure.Status)
			out.ErrorCode = failure.Error()
			// A protocol-level failure inside HTTP 200 may follow partial work.
			if out.ProviderStatus == 0 && !out.TaskFailed {
				out.State = "outcome_unknown"
			}
		} else if out.ErrorCode == "" {
			out.ErrorCode = Diagnostic(err)
		}
	}()
	if b == nil || b.client == nil {
		return out, fmt.Errorf("bifrost unavailable")
	}
	if err = ValidateRequest(a, r); err != nil {
		return out, err
	}
	if a.SubscriptionKind != "" {
		if err = ValidateSubscriptionRequest(a.SubscriptionKind, a.SubscriptionOutputLimit, r); err != nil {
			return out, err
		}
	}
	if !time.Now().Before(a.Deadline) {
		return out, context.DeadlineExceeded
	}
	if r.Stream && emit == nil {
		return out, ErrInvalidRequest
	}
	if !member(b.config.Providers, a.Provider) {
		return out, ErrUnsupported
	}
	nativeBody, err := prepareNativeBody(a, r)
	if err != nil {
		return out, err
	}
	resourceInputs := []json.RawMessage{r.Input, r.Params}
	if len(nativeBody) > 0 {
		resourceInputs = []json.RawMessage{nativeBody}
	}
	for _, input := range resourceInputs {
		if err = b.guardResources(ctx, input); err != nil {
			return out, err
		}
	}
	if a.Capability.Billing != nil {
		if r.InputFacts == nil {
			r.InputFacts = b.inputFacts(ctx, r, *a.Capability.Billing)
		}
		out.InputFacts = r.InputFacts
		if r.Operation != VideoRetrieve && r.Operation != VideoDownload {
			for _, item := range a.Capability.Billing.Input {
				if item.Template == "tokens" || r.Operation == Transcription && item.Modality == "audio" && item.Template == "seconds" {
					continue
				}
				for _, component := range item.Components("input") {
					if _, known := r.InputFacts[component.Key]; !known {
						out.State = "not_dispatched"
						out.ErrorCode = "input_quantity_unavailable"
						out.Cost = &CostObservation{Source: "not_dispatched"}
						return out, ErrUsageUnknown
					}
				}
			}
		}
	}
	ctx, cancel := context.WithDeadline(ctx, a.Deadline)
	var releaseClient func()
	defer func() {
		cancel()
		if releaseClient != nil {
			releaseClient()
		}
	}()
	bc := schemas.NewBifrostContext(ctx, schemas.NoDeadline)
	nativeGemini := len(nativeBody) > 0 && r.nativeProtocol == ProtocolGeminiGenerateContent
	cacheWrites := a.Capability.Billing != nil && a.Capability.Billing.hasCacheWrite()
	imageTokenInput := a.Provider == "openai" && r.Operation.IsImage() && a.Capability.Billing != nil &&
		slices.ContainsFunc(a.Capability.Billing.Input, func(item BillingItem) bool { return item.Template == "tokens" })
	if nativeGemini || imageTokenInput || r.Operation == Video || r.Operation == VideoRetrieve || a.Provider == "openrouter" ||
		r.Operation == Chat && r.Stream || cacheWrites && (r.Operation == Chat || r.Operation == Responses) {
		bc.SetValue(schemas.BifrostContextKeyAllowPerRequestRawOverride, true)
		bc.SetValue(schemas.BifrostContextKeySendBackRawResponse, true)
	}
	var platformSecret string
	if a.SubscriptionKind != "" {
		if err = b.subscriptionContext(ctx, bc, a, r.Operation); err != nil {
			out.ErrorCode = Diagnostic(err)
			return out, err
		}
	} else {
		credential, err := b.config.Credentials.ResolveCredential(ctx, a.UpstreamID, a.CredentialID)
		if err != nil || credential.ID != a.CredentialID || strings.TrimSpace(credential.Secret) == "" {
			return out, fmt.Errorf("selected platform credential unavailable")
		}
		endpoint := a.ProviderBaseURL
		if endpoint == "" {
			endpoint = a.BaseURL
		}
		if endpoint == "" {
			endpoint = DefaultProviderBaseURL(a.Provider)
		}
		if credential.BoundBaseURL != "" && !SameProviderOrigin(credential.BoundBaseURL, endpoint) {
			return out, ErrInvalidRequest
		}
		platformSecret = credential.Secret
		bc.SetValue(schemas.BifrostContextKeyDirectKey, schemas.Key{ID: credential.ID, Name: credential.ID, Value: *schemas.NewSecretVar(credential.Secret), Models: schemas.WhiteList{a.UpstreamModel}, Weight: 1})
	}
	provider := schemas.ModelProvider(a.Provider)
	client := b.client
	var elevenVersionedBase string
	if a.ProviderBaseURL != "" {
		if a.BaseURL != "" || a.SubscriptionKind != "" || !UsesNativeBaseURL(a.Provider) {
			return out, ErrInvalidRequest
		}
		u, e := b.checkedEndpoint(ctx, a.ProviderBaseURL)
		if e != nil {
			return out, e
		}
		if provider == schemas.Elevenlabs {
			version := ProviderAPIVersion(strings.TrimRight(u.Path, "/"))
			if version != "" && version != "v1" {
				elevenVersionedBase = strings.TrimRight(u.String(), "/")
			}
		}
		client, releaseClient, err = b.providerClients.acquire(provider, nativeBaseURL(provider, u))
		if err != nil {
			return out, err
		}
	} else if a.BaseURL != "" {
		u, e := b.checkedEndpoint(ctx, a.BaseURL)
		if e != nil {
			return out, e
		}
		endpoint := a.BaseURL
		if provider == schemas.OpenRouter {
			// The OpenRouter adapter concatenates a provider origin and path.
			// Install both from the checked endpoint for this attempt.
			client, releaseClient, err = b.providerClients.acquire(provider, u.Scheme+"://"+u.Host)
			if err != nil {
				return out, err
			}
			endpoint = u.EscapedPath()
		}
		if endpoint == "" {
			err = ErrInvalidRequest
			return out, err
		}
		bc.SetValue(schemas.BifrostContextKeyURLPath, endpoint)
	}
	var response any
	var stream chan *schemas.BifrostStreamChunk
	var failure *schemas.BifrostError
	switch r.Operation {
	case Chat:
		q := schemas.BifrostChatRequest{Provider: provider, Model: a.UpstreamModel, Params: &schemas.ChatParameters{}}
		if err = decodeRequestFields(r.Input, &q.Input, len(nativeBody) > 0); err != nil {
			return out, err
		}
		if len(q.Input) == 0 {
			return out, ErrInvalidRequest
		}
		if len(nativeBody) > 0 && provider == schemas.OpenAI && chatNeedsFileResolution(q.Input) {
			// The OpenAI SDK inlines URL-backed documents on its typed path.
			nativeBody = nil
			if err = DecodePreserved(r.Input, &q.Input); err != nil {
				return out, err
			}
		}
		if err = decodeRequestFields(r.Params, q.Params, len(nativeBody) > 0); err != nil {
			return out, err
		}
		q.RawRequestBody = useNativeBody(bc, nativeBody)
		if a.SubscriptionKind != "" && q.Params.MaxCompletionTokens == nil {
			limit := int(min(a.SubscriptionOutputLimit, SubscriptionDefaultOutputTokens))
			q.Params.MaxCompletionTokens = &limit
		}
		if r.Stream {
			out.State = "failed"
			out.ErrorCode = ""
			stream, failure = client.ChatCompletionStreamRequest(bc, &q)
		} else {
			out.State = "failed"
			out.ErrorCode = ""
			response, failure = client.ChatCompletionRequest(bc, &q)
		}
	case Responses:
		q := schemas.BifrostResponsesRequest{Provider: provider, Model: a.UpstreamModel, Params: &schemas.ResponsesParameters{}}
		q.RawRequestBody = useNativeBody(bc, nativeBody)
		if err = decodeRequestFields(r.Input, &q.Input, len(nativeBody) > 0); err != nil {
			return out, err
		}
		if len(q.Input) == 0 {
			return out, ErrInvalidRequest
		}
		if err = decodeRequestFields(r.Params, q.Params, len(nativeBody) > 0); err != nil {
			return out, err
		}
		if a.SubscriptionKind == subscriptionauth.Codex {
			store := false
			q.Params.Store = &store
			if r.ClientProtocol != "" {
				q.Params.MaxOutputTokens = nil
				for i := range q.Input {
					if item := &q.Input[i]; item.Role != nil && *item.Role == schemas.ResponsesInputMessageRoleSystem {
						item.Role = schemas.Ptr(schemas.ResponsesInputMessageRoleDeveloper)
					}
				}
			}
			if q.Params.Instructions == nil {
				instructions := "You are a helpful assistant."
				q.Params.Instructions = &instructions
			}
			out.State, out.ErrorCode = "failed", ""
			stream, failure = client.ResponsesStreamRequest(bc, &q)
			if !r.Stream && failure == nil {
				response, failure, err = finishSubscriptionResponse(ctx, stream, a)
				if err != nil {
					out.State = "outcome_unknown"
					out.ErrorCode = Diagnostic(err)
					return out, err
				}
			}
		} else if r.Stream {
			out.State = "failed"
			out.ErrorCode = ""
			stream, failure = client.ResponsesStreamRequest(bc, &q)
		} else {
			out.State = "failed"
			out.ErrorCode = ""
			response, failure = client.ResponsesRequest(bc, &q)
		}
	case Embedding:
		if r.Stream {
			return out, ErrUnsupported
		}
		q := schemas.BifrostEmbeddingRequest{Provider: provider, Model: a.UpstreamModel, Params: &schemas.EmbeddingParameters{}}
		q.RawRequestBody = useNativeBody(bc, nativeBody)
		if q.Input, err = embeddingInputs(r.Input); err != nil {
			return out, err
		}
		if err = DecodePreserved(r.Params, q.Params); err != nil {
			return out, err
		}
		out.State = "failed"
		out.ErrorCode = ""
		response, failure = client.EmbeddingRequest(bc, &q)
	case Image:
		q := schemas.BifrostImageGenerationRequest{Provider: provider, Model: a.UpstreamModel, Input: &schemas.ImageGenerationInput{}, Params: &schemas.ImageGenerationParameters{}}
		q.RawRequestBody = useNativeBody(bc, nativeBody)
		if err = DecodePreserved(r.Input, q.Input); err != nil {
			return out, err
		}
		if strings.TrimSpace(q.Input.Prompt) == "" {
			return out, ErrInvalidRequest
		}
		if err = DecodePreserved(r.Params, q.Params); err != nil {
			return out, err
		}
		if r.Stream {
			out.State = "failed"
			out.ErrorCode = ""
			stream, failure = client.ImageGenerationStreamRequest(bc, &q)
		} else {
			out.State = "failed"
			out.ErrorCode = ""
			response, failure = client.ImageGenerationRequest(bc, &q)
		}
	case ImageEdit:
		q := schemas.BifrostImageEditRequest{Provider: provider, Model: a.UpstreamModel, Input: &schemas.ImageEditInput{}, Params: &schemas.ImageEditParameters{}}
		if err = DecodePreserved(r.Input, q.Input); err != nil {
			return out, err
		}
		if err = DecodePreserved(r.Params, q.Params); err != nil {
			return out, err
		}
		if provider == schemas.Gemini && len(q.Params.Mask) > 0 {
			return out, ErrUnsupported
		}
		if err = b.loadEditImages(ctx, q.Input); err != nil {
			return out, err
		}
		out.State, out.ErrorCode = "failed", ""
		if r.Stream {
			stream, failure = client.ImageEditStreamRequest(bc, &q)
		} else {
			response, failure = client.ImageEditRequest(bc, &q)
		}
	case Speech:
		q := schemas.BifrostSpeechRequest{Provider: provider, Model: a.UpstreamModel, Input: &schemas.SpeechInput{}, Params: &schemas.SpeechParameters{}}
		q.RawRequestBody = useNativeBody(bc, nativeBody)
		if err = DecodePreserved(r.Input, q.Input); err != nil {
			return out, err
		}
		if q.Input.Input == "" {
			return out, ErrInvalidRequest
		}
		if err = DecodePreserved(r.Params, q.Params); err != nil {
			return out, err
		}
		if elevenVersionedBase != "" {
			endpoint, e := elevenVersionedSpeechEndpoint(elevenVersionedBase, q, r.Stream)
			if e != nil {
				return out, e
			}
			bc.SetValue(schemas.BifrostContextKeyURLPath, endpoint)
		}
		if r.Stream {
			out.State = "failed"
			out.ErrorCode = ""
			stream, failure = client.SpeechStreamRequest(bc, &q)
		} else {
			out.State = "failed"
			out.ErrorCode = ""
			response, failure = client.SpeechRequest(bc, &q)
		}
	case Transcription:
		q := schemas.BifrostTranscriptionRequest{Provider: provider, Model: a.UpstreamModel, Input: &schemas.TranscriptionInput{}, Params: &schemas.TranscriptionParameters{}}
		if err = DecodePreserved(r.Input, q.Input); err != nil {
			return out, err
		}
		if len(q.Input.File) == 0 {
			return out, ErrInvalidRequest
		}
		if err = DecodePreserved(r.Params, q.Params); err != nil {
			return out, err
		}
		if elevenVersionedBase != "" {
			bc.SetValue(schemas.BifrostContextKeyURLPath, elevenVersionedBase+"/speech-to-text")
		}
		if r.Stream {
			out.State = "failed"
			out.ErrorCode = ""
			stream, failure = client.TranscriptionStreamRequest(bc, &q)
		} else {
			out.State = "failed"
			out.ErrorCode = ""
			response, failure = client.TranscriptionRequest(bc, &q)
		}
	case Video:
		if r.Stream {
			return out, ErrUnsupported
		}
		q := schemas.BifrostVideoGenerationRequest{Provider: provider, Model: a.UpstreamModel, Input: &schemas.VideoGenerationInput{}, Params: &schemas.VideoGenerationParameters{}}
		if err = DecodePreserved(r.Input, q.Input); err != nil {
			return out, err
		}
		if q.Input.Prompt == "" {
			return out, ErrInvalidRequest
		}
		if err = DecodePreserved(r.Params, q.Params); err != nil {
			return out, err
		}
		out.State = "failed"
		out.ErrorCode = ""
		response, failure = client.VideoGenerationRequest(bc, &q)
	case VideoRetrieve:
		if r.Stream || a.TaskID == "" {
			return out, ErrInvalidRequest
		}
		out.State = "failed"
		out.ErrorCode = ""
		response, failure = client.VideoRetrieveRequest(bc, &schemas.BifrostVideoRetrieveRequest{Provider: provider, ID: a.TaskID})
	case VideoDownload:
		if r.Stream || a.TaskID == "" {
			return out, ErrInvalidRequest
		}
		out.State = "failed"
		out.ErrorCode = ""
		if provider == schemas.Gemini {
			var status *schemas.BifrostVideoGenerationResponse
			status, failure = client.VideoRetrieveRequest(bc, &schemas.BifrostVideoRetrieveRequest{Provider: provider, ID: a.TaskID})
			if failure == nil {
				response, err = b.downloadGeminiVideo(ctx, a.ProviderBaseURL, platformSecret, status)
				if err != nil {
					return out, err
				}
			}
		} else {
			response, failure = client.VideoDownloadRequest(bc, &schemas.BifrostVideoDownloadRequest{Provider: provider, ID: a.TaskID})
		}
	default:
		return out, ErrUnsupported
	}
	if failure != nil {
		if a.SubscriptionKind != "" && failure.StatusCode != nil && *failure.StatusCode == 429 {
			out.SubscriptionRetryAt = subscriptionRetryAt(bc)
		}
		return executionFailure(out, failure)
	}
	if r.Stream {
		if stream == nil {
			out.State = "outcome_unknown"
			return out, fmt.Errorf("empty upstream stream")
		}
		measurements := billingStream{}
		streamClient := responseStreamClient{request: r, ctx: schemas.NewBifrostContext(ctx, schemas.NoDeadline)}
		if r.Operation == Chat && r.ClientProtocol == Messages {
			streamClient.chatState = schemas.AcquireChatToResponsesStreamState()
			defer schemas.ReleaseChatToResponsesStreamState(streamClient.chatState)
		}
		if r.Operation.IsImage() {
			defer func() {
				if !out.Usage.Reliable || len(measurements.images) == 0 {
					return
				}
				indexes := make([]int, 0, len(measurements.images))
				for index := range measurements.images {
					indexes = append(indexes, index)
				}
				sort.Ints(indexes)
				images := &schemas.BifrostImageGenerationResponse{}
				for _, index := range indexes {
					images.Data = append(images.Data, measurements.images[index])
				}
				retainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
				defer cancel()
				if retained, e := b.retainImageResponse(retainCtx, images); e == nil {
					out.Output, _ = publicOutput(retained, r.PublicModel)
				}
			}()
		}
		for {
			select {
			case <-ctx.Done():
				out.State = "outcome_unknown"
				return out, ctx.Err()
			case chunk, ok := <-stream:
				if !ok {
					out.State = "completed"
					if !out.Usage.Reliable {
						return out, ErrUsageUnknown
					}
					return out, nil
				}
				if chunk == nil {
					continue
				}
				if chunk.BifrostError != nil {
					if a.SubscriptionKind != "" && chunk.BifrostError.StatusCode != nil && *chunk.BifrostError.StatusCode == 429 {
						out.SubscriptionRetryAt = subscriptionRetryAt(bc)
					}
					return executionFailure(out, chunk.BifrostError)
				}
				if image := chunk.BifrostImageGenerationStreamResponse; imageTokenInput && image != nil {
					retainNativeImageUsage(&image.ExtraFields, completedImageEvent(image))
				}
				if err = verifyRouting(chunk, a); err != nil {
					out.State = "outcome_unknown"
					out.ErrorCode = "route_contract_violation"
					return out, err
				}
				events, e := streamClient.events(chunk)
				if e != nil {
					var failure *UpstreamFailure
					if !errors.As(e, &failure) {
						return out, e
					}
					out.ProviderError = true
				}
				measured := chunk
				var terminalChatReasoning bool
				if r.Operation == Chat {
					measured, terminalChatReasoning = measurements.chatMeteringChunk(chunk)
				}
				usage := measurements.measure(ctx, b, measured, a.Capability, r)
				if b.config.Costs != nil && a.SubscriptionKind == "" {
					observation := measurements.cost(ctx, b.config.Costs, a, measured)
					if observation != nil && (observation.ReportedCost != nil || observation.ReferenceCost != nil || chunk.BifrostImageGenerationStreamResponse != nil) {
						out.Cost = observation
					}
				}
				terminal := chunk.BifrostResponsesStreamResponse
				if usage.Reliable || terminalChatReasoning || cacheWrites && responseStreamCompletion(terminal) && terminal.Response != nil && terminal.Response.Usage != nil {
					out.Usage = usage
				}
				if e != nil {
					return out, e
				}
				if nativeGemini {
					events = geminiNativeEvents(events, chunk, r.PublicModel)
				}
				if len(r.WebSocketInput) > 0 && len(events) == 1 && responseStreamCompletion(chunk.BifrostResponsesStreamResponse) {
					out.Output, out.ContentType = events[0].Data, "application/json"
				}
				for _, event := range events {
					if usage.Reliable {
						event.Usage = &usage
					}
					if e = emit(ctx, event); e != nil {
						out.State = "outcome_unknown"
						return out, e
					}
					out.OutputDelivered = true
				}
			}
		}
	}
	if image, ok := response.(*schemas.BifrostImageGenerationResponse); imageTokenInput && ok && image != nil {
		retainNativeImageUsage(&image.ExtraFields, true)
	}
	if err = verifyRouting(response, a); err != nil {
		out.State = "outcome_unknown"
		out.ErrorCode = "route_contract_violation"
		return out, err
	}
	out, err = b.finishResponse(ctx, response, a, r, out)
	if nativeGemini && err == nil {
		if body := geminiNativeOutput(response, r.PublicModel); len(body) > 0 {
			out.Output = body
		}
	}
	return out, err
}

func (b *Bifrost) finishResponse(ctx context.Context, response any, a Attempt, r Request, out Result) (Result, error) {
	var err error
	out.Output, err = clientModelOutput(ctx, response, r)
	if err != nil {
		out.State = "outcome_unknown"
		var failure *UpstreamFailure
		if !errors.As(err, &failure) {
			return out, err
		}
		out.ProviderError = true
	}
	measured := b.measurableResponse(ctx, response, a.Capability)
	if chat, ok := measured.(*schemas.BifrostChatResponse); ok && r.Operation == Chat {
		measured = withBilledChatReasoning(chat)
	}
	out.Usage = extractBilledUsage(measured, a.Capability, r)
	if b.config.Costs != nil && a.SubscriptionKind == "" {
		costResponse := measured
		if _, ok := measured.(map[string]any); ok {
			costResponse = response
		}
		out.Cost = b.config.Costs.Observe(ctx, a, costResponse)
	}
	video, _ := response.(*schemas.BifrostVideoGenerationResponse)
	if video != nil && video.Status == schemas.VideoStatusFailed {
		out.State = "failed"
		out.TaskID = NativeVideoTaskID(video.ID, a.Provider)
		out.TaskFailed, out.ProviderError = true, true
		return out, &UpstreamFailure{}
	}
	if err != nil {
		return out, err
	}
	out.State = "completed"
	if r.Operation.IsImage() && r.Async {
		out.Output = nil
		retained, e := b.retainImageResponse(ctx, response)
		if e != nil {
			return out, e
		}
		out.Output, err = publicOutput(retained, r.PublicModel)
		if err != nil {
			return out, err
		}
	}
	if speech, ok := response.(*schemas.BifrostSpeechResponse); ok && speech != nil {
		out.Binary = speech.Audio
		out.ContentType = "audio/mpeg"
		var p struct {
			Format string `json:"response_format"`
		}
		_ = json.Unmarshal(r.Params, &p)
		switch p.Format {
		case "wav":
			out.ContentType = "audio/wav"
		case "flac":
			out.ContentType = "audio/flac"
		case "opus":
			out.ContentType = "audio/opus"
		case "aac":
			out.ContentType = "audio/aac"
		case "pcm":
			out.ContentType = "audio/pcm"
		}
	}
	if download, ok := response.(*schemas.BifrostVideoDownloadResponse); ok && download != nil {
		out.Binary = download.Content
		out.ContentType = download.ContentType
		return out, nil
	}
	if video != nil {
		out.TaskID = NativeVideoTaskID(video.ID, a.Provider)
		if video.Status != schemas.VideoStatusCompleted {
			out.State = "submitted"
			return out, nil
		}
	}
	if !out.Usage.Reliable {
		return out, ErrUsageUnknown
	}
	return out, nil
}

// NativeVideoTaskID removes the SDK's provider suffix/URL encoding. Persist this
// native ID together with the pinned upstream and credential for lifecycle calls.
func NativeVideoTaskID(id, provider string) string {
	raw := strings.TrimSuffix(id, ":"+provider)
	decoded, e := url.PathUnescape(raw)
	if e == nil {
		return decoded
	}
	return raw
}

// Never carry a supplier-controlled message, body, header or error code across
// the SDK boundary. Even an ordinary sentence can contain the outbound key.
func executionFailure(out Result, f *schemas.BifrostError) (Result, error) {
	status := 0
	if f != nil && f.StatusCode != nil {
		status = SafeProviderStatus(*f.StatusCode)
	}
	if f != nil {
		if usage := f.ExtraFields.BilledUsage; usage != nil && usage.Estimation == nil {
			// An upstream can report some usage with an error. Incomplete
			// counts cannot be charged through the accepted pricing profile.
			out.PartialUsage = usage.PromptTokens > 0 || usage.CompletionTokens > 0 || usage.TotalTokens > 0 ||
				usage.AudioSeconds != nil && *usage.AudioSeconds > 0 || usage.SearchUnits != nil && *usage.SearchUnits > 0
		}
	}
	out.ProviderStatus = status
	out.ProviderError = providerErrorResponse(f, status)
	failure := &UpstreamFailure{Status: status}
	out.ErrorCode = failure.Error()
	if status == 0 || status == 408 || status == 499 || status >= 500 {
		out.State = "outcome_unknown"
	} else {
		out.State = "failed"
	}
	return out, failure
}

// Bifrost also reports synthetic HTTP statuses for transport failures. Those
// errors carry SDK-owned types or a Go error rather than a provider reply.
func providerErrorResponse(f *schemas.BifrostError, status int) bool {
	if f == nil || f.IsBifrostError || f.Error != nil && f.Error.Error != nil {
		return false
	}
	if f.Error != nil && f.Error.Type != nil {
		switch *f.Error.Type {
		case schemas.ProviderConnectionFailed, schemas.RequestCancelled, schemas.RequestTimedOut, schemas.RequestDropped:
			return false
		}
	}
	return status >= 400 || f.Type != nil && (*f.Type == "error" || *f.Type == "response.failed")
}

// DecodePreserved parses a protocol object and rejects fields the SDK cannot retain.
func DecodePreserved(raw json.RawMessage, dst any) error {
	if len(raw) == 0 {
		raw = []byte(`{}`)
	}
	if e := json.Unmarshal(raw, dst); e != nil {
		return fmt.Errorf("%w: invalid SDK schema", ErrInvalidRequest)
	}
	encoded, e := json.Marshal(dst)
	if e != nil {
		return e
	}
	var before, after any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if e = d.Decode(&before); e != nil {
		return e
	}
	d = json.NewDecoder(bytes.NewReader(encoded))
	d.UseNumber()
	if e = d.Decode(&after); e != nil {
		return e
	}
	ignoreEmptyToolRequirements(before, dst)
	if !preserved(before, after) {
		return fmt.Errorf("%w: SDK would change or drop an input field", ErrUnsupported)
	}
	return nil
}
func preserved(before, after any) bool {
	switch b := before.(type) {
	case map[string]any:
		a, ok := after.(map[string]any)
		if !ok {
			return false
		}
		for k, v := range b {
			av, ok := a[k]
			if !ok || !preserved(v, av) {
				return false
			}
		}
		return true
	case []any:
		a, ok := after.([]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for i := range b {
			if !preserved(b[i], a[i]) {
				return false
			}
		}
		return true
	case json.Number:
		a, ok := after.(json.Number)
		if !ok {
			return false
		}
		br, bok := new(big.Rat).SetString(string(b))
		ar, aok := new(big.Rat).SetString(string(a))
		return bok && aok && br.Cmp(ar) == 0
	case string:
		a, ok := after.(string)
		return ok && b == a
	case bool:
		a, ok := after.(bool)
		return ok && b == a
	case nil:
		return after == nil
	default:
		return false
	}
}
func publicOutput(response any, publicModel string) (json.RawMessage, error) {
	raw, e := json.Marshal(response)
	if e != nil {
		return nil, e
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || object == nil {
		return nil, fmt.Errorf("empty upstream response")
	}
	if protocolFailure(object) {
		return nil, &UpstreamFailure{}
	}
	delete(object, "extra_fields")
	delete(object, "prompt")
	if _, ok := object["model"]; ok {
		object["model"], _ = json.Marshal(publicModel)
	}
	if nested, ok := object["response"]; ok && string(nested) != "null" {
		var child map[string]json.RawMessage
		if json.Unmarshal(nested, &child) == nil && child != nil {
			if protocolFailure(child) {
				return nil, &UpstreamFailure{}
			}
			delete(child, "extra_fields")
			if _, ok := child["model"]; ok {
				child["model"], _ = json.Marshal(publicModel)
			}
			object["response"], _ = json.Marshal(child)
		}
	}
	return json.Marshal(object)
}

// Some APIs report errors in HTTP 200 responses or SSE events, including a
// nested Responses payload or an asynchronous video task. Never emit that text.
func protocolFailure(object map[string]json.RawMessage) bool {
	if value := bytes.TrimSpace(object["error"]); len(value) > 0 && !bytes.Equal(value, []byte("null")) {
		return true
	}
	var kind, status string
	_ = json.Unmarshal(object["type"], &kind)
	_ = json.Unmarshal(object["status"], &status)
	return kind == "error" || kind == "response.failed" || status == "failed"
}
func verifyRouting(response any, a Attempt) error {
	raw, e := json.Marshal(response)
	if e != nil {
		return e
	}
	var body struct {
		Extra schemas.BifrostResponseExtraFields `json:"extra_fields"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return ErrInvalidRequest
	}
	r := body.Extra.RoutingInfo
	if r.IsFallback || (r.Provider != "" && string(r.Provider) != a.Provider) || (r.Model != "" && r.Model != a.UpstreamModel) || (r.Key != "" && r.Key != a.CredentialID) || r.ResolvedKeyAlias != nil || (r.ServerSideFallbackModel != nil && *r.ServerSideFallbackModel != a.UpstreamModel) || body.Extra.ConvertedRequestType != "" || len(body.Extra.DroppedCompatPluginParams) > 0 || len(body.Extra.DroppedUnsupportedTools) > 0 {
		return fmt.Errorf("upstream violated verified route or parameter contract")
	}
	return nil
}
func (b *Bifrost) guardResources(ctx context.Context, raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}
	var root any
	if json.Unmarshal(raw, &root) != nil {
		return ErrInvalidRequest
	}
	var walk func(any, string) error
	walk = func(v any, key string) error {
		switch value := v.(type) {
		case map[string]any:
			for k, item := range value {
				if e := walk(item, k); e != nil {
					return e
				}
			}
		case []any:
			for _, item := range value {
				if e := walk(item, key); e != nil {
					return e
				}
			}
		case string:
			if (key == "url" || key == "image_url" || key == "video_url" || key == "input_reference" || key == "video_uri" ||
				key == "input_images" || key == "file_url" || key == "fileUri" || key == "file_uri") &&
				(strings.HasPrefix(value, "http:") || strings.HasPrefix(value, "https:")) {
				u, e := url.Parse(value)
				if e != nil || u.Scheme != "https" || u.User != nil || b.config.ResourceGuard == nil {
					return fmt.Errorf("resource URL is not permitted")
				}
				if e = b.config.ResourceGuard(ctx, value); e != nil {
					return e
				}
			}
		}
		return nil
	}
	return walk(root, "")
}
