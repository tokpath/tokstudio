package modelruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

// Direct mode keeps the client's protocol, irrespective of the standard
// provider adapter on the route. Bifrost owns credentials, transport and the
// native usage decoder; TokenHub still owns endpoint checks and settlement.
func (b *Bifrost) direct(ctx context.Context, bc *schemas.BifrostContext, a Attempt, r Request, body []byte, emit Emit, out Result) (Result, error) {
	raw := a.ProviderBaseURL
	if raw == "" {
		raw = a.BaseURL
	}
	if raw == "" {
		raw = DefaultProviderBaseURL(a.Provider)
	}
	base, err := b.checkedEndpoint(ctx, raw)
	if err != nil {
		return out, err
	}
	provider, req, err := directRequest(a, r, base, body)
	if err != nil {
		return out, err
	}
	client, release, err := b.providerClients.acquire(provider, base.Scheme+"://"+base.Host)
	if err != nil {
		return out, err
	}
	defer release()
	out.State, out.ErrorCode = "outcome_unknown", ""
	if r.Stream {
		stream, failure := client.PassthroughStream(bc, provider, req)
		if failure != nil {
			return NormalizeBifrostFailure(a, r, out, failure)
		}
		return b.directStream(ctx, stream, a, r, emit, out)
	}
	res, failure := client.Passthrough(bc, provider, req)
	if failure != nil {
		return NormalizeBifrostFailure(a, r, out, failure)
	}
	if res == nil {
		return out, &UpstreamFailure{}
	}
	bad := res.StatusCode < 200 || res.StatusCode >= 300
	if r.Operation == VideoDownload && !bad {
		if len(res.Body) == 0 || json.Valid(res.Body) {
			return out, &UpstreamFailure{}
		}
		out.Binary, out.ContentType, out.State = res.Body, "video/mp4", "completed"
		return out, nil
	}
	if r.Operation == Speech && !bad && !json.Valid(res.Body) && len(res.Body) > 0 {
		out.Binary = res.Body
		out.ContentType = "audio/mpeg"
		for name, value := range res.Headers {
			if strings.EqualFold(name, "Content-Type") && strings.HasPrefix(value, "audio/") {
				out.ContentType = value
			}
		}
		out.Usage = extractBilledUsage(&schemas.BifrostSpeechResponse{Audio: res.Body}, a.Capability, r)
		out.State = "completed"
		return out, nil
	}
	countImages := a.Capability.countsImages()
	var meter directMeter
	if !countImages {
		meter.observe(res.Body)
	}
	if bad {
		out.PartialUsage = usageInError(res.Body, res.PassthroughUsage)
		out.Usage = meter.failedUsage(a, r, res.PassthroughUsage)
		out.ProviderError, out.State = true, "failed"
		return out, &UpstreamFailure{Status: res.StatusCode}
	}
	if r.Operation == Video || r.Operation == VideoRetrieve {
		out.TaskID = gjson.GetBytes(res.Body, "id").String()
		if out.TaskID == "" || a.TaskID != "" && a.TaskID != out.TaskID {
			return out, &UpstreamFailure{}
		}
		switch gjson.GetBytes(res.Body, "status").String() {
		case "failed", "cancelled", "canceled", "expired":
			out.State, out.ProviderError, out.TaskFailed = "failed", true, true
			out.Usage = failedVideoUsage(a, r, res.Body)
			return out, &UpstreamFailure{}
		}
	}
	output, err := directOutput(res.Body, a.PublicModel)
	if err != nil {
		out.Usage = meter.failedUsage(a, r, res.PassthroughUsage)
		out.ProviderError = true
		return out, err
	}
	if !countImages {
		out.Usage = meter.usage(a, r, res.PassthroughUsage)
	}
	if countImages {
		// A rejected envelope is not evidence of a delivered picture.
		out.Usage = extractBilledUsage(output, a.Capability, r)
	}
	out.Output, out.State = output, "completed"
	if r.Operation == Video || r.Operation == VideoRetrieve {
		if gjson.GetBytes(output, "status").String() != "completed" {
			out.State = "submitted"
			out.Usage = Usage{}
		} else {
			// Duration must come from the native completed response, never
			// from the requested video length or a typed SDK default.
			resolved := &schemas.BifrostVideoGenerationResponse{}
			resolved.ExtraFields.RawResponse = json.RawMessage(res.Body)
			out.Usage = extractBilledUsage(resolved, a.Capability, r)
		}
	}
	if r.Operation.IsImage() && r.Async {
		var image schemas.BifrostImageGenerationResponse
		out.Output = nil
		if json.Unmarshal(res.Body, &image) != nil {
			return out, ErrUsageUnknown
		}
		retained, e := b.retainImageResponse(ctx, &image)
		if e != nil {
			return out, e
		}
		out.Output, err = publicOutput(retained, a.PublicModel)
	}
	return out, err
}

// Do not marshal customer responses through a narrower compatibility DTO.
// Replace provider-only model names and never surface supplier error bodies.
func directOutput(raw []byte, model string) (json.RawMessage, error) {
	if !json.Valid(raw) || !gjson.ParseBytes(raw).IsObject() {
		return nil, &UpstreamFailure{}
	}
	for _, prefix := range []string{"", "response.", "message."} {
		// SDK diagnostic envelopes may contain upstream headers or request metadata.
		if gjson.GetBytes(raw, prefix+"extra_fields").Exists() {
			sanitized, err := sjson.DeleteBytes(raw, prefix+"extra_fields")
			if err != nil {
				return nil, ErrInvalidRequest
			}
			raw = sanitized
		}
		value := gjson.GetBytes(raw, prefix+"error")
		kind := gjson.GetBytes(raw, prefix+"type").String()
		if value.Exists() && value.Type != gjson.Null || kind == "error" || kind == "response.failed" || gjson.GetBytes(raw, prefix+"status").String() == "failed" {
			return nil, &UpstreamFailure{}
		}
		for _, field := range []string{"model", "modelVersion"} {
			if gjson.GetBytes(raw, prefix+field).Type == gjson.String {
				mapped, err := sjson.SetBytes(raw, prefix+field, model)
				if err != nil {
					return nil, ErrInvalidRequest
				}
				raw = mapped
			}
		}
	}
	return raw, nil
}

// Keep only the last metering frame, not a second copy of a long answer.
type directMeter struct {
	raw    json.RawMessage
	images map[int]imageSize
}

func (m *directMeter) observe(raw []byte) {
	if len(raw) == 0 || !json.Valid(raw) {
		return
	}
	if res := gjson.GetBytes(raw, "response"); res.IsObject() {
		raw = []byte(res.Raw)
	}
	if len(m.raw) == 0 || gjson.GetBytes(raw, "usage").IsObject() || gjson.GetBytes(raw, "usageMetadata").IsObject() {
		m.raw = bytes.Clone(raw)
	}
}

// Count final images, never progressive previews or a repeated index.
// A trailing usage-only frame augments rather than replaces the result.
func (m *directMeter) observeImage(raw []byte, kind string, profile BillingProfile) {
	if name := gjson.GetBytes(raw, "type"); name.Type == gjson.String {
		kind = name.String()
	}
	if usage := gjson.GetBytes(raw, "usage"); usage.IsObject() {
		m.raw = json.RawMessage(usage.Raw)
	}
	if kind != "image_generation.completed" && kind != "image_edit.completed" {
		return
	}
	fields := gjson.GetManyBytes(raw, "index", "b64_json", "url")
	if (fields[1].Type != gjson.String || strings.TrimSpace(fields[1].String()) == "") && (fields[2].Type != gjson.String || strings.TrimSpace(fields[2].String()) == "") {
		return
	}
	index := len(m.images)
	if fields[0].Type == gjson.Number {
		index = int(fields[0].Int())
	}
	if index < 0 || index >= 10 {
		return
	}
	if m.images == nil {
		m.images = map[int]imageSize{}
	}
	var size imageSize
	if needsImageMetadata(profile) {
		size.w, size.h = imageDimensions(map[string]any{"b64_json": fields[1].String()})
	}
	m.images[index] = size
}

func (m *directMeter) usage(a Attempt, r Request, sdk *schemas.BifrostPassthroughUsage) Usage {
	c := a.Capability
	if len(m.images) > 0 {
		data := make([]any, 0, len(m.images))
		for _, image := range m.images {
			data = append(data, image)
		}
		body := map[string]any{"data": data}
		if len(m.raw) > 0 {
			dec := json.NewDecoder(bytes.NewReader(m.raw))
			dec.UseNumber()
			var usage map[string]any
			if dec.Decode(&usage) == nil {
				body["usage"] = usage
			}
		}
		return measureBilledUsage(nil, c, r, body, countedImageTokens(body))
	}
	if sdk != nil && sdk.LLMUsage != nil && (c.Operation == Chat || c.Operation == Responses || c.Operation == Embedding) {
		chat := withBilledChatReasoning(&schemas.BifrostChatResponse{Usage: sdk.LLMUsage})
		chat.ExtraFields.RawResponse = json.RawMessage(m.raw)
		if c.Operation == Responses {
			// The LLM counters already include native cache reads/writes and reasoning.
			// For native Responses, keep the upstream's finer modality breakdown.
			if gjson.GetBytes(m.raw, "usage.input_tokens").Exists() && r.nativeProtocol == ProtocolOpenAIResponses {
				if u := extractBilledUsage(m.raw, c, r); u.Reliable {
					return u
				}
			}
			c.Operation = Chat
			r.Operation = Chat
		}
		if u := extractBilledUsage(chat, c, r); u.Reliable {
			return u
		}
	}
	if c.Operation == Chat || c.Operation == Embedding {
		var wire struct {
			Usage *chatWireUsage `json:"usage"`
		}
		if json.Unmarshal(m.raw, &wire) == nil && wire.Usage.complete() {
			chat := &schemas.BifrostChatResponse{}
			if json.Unmarshal(m.raw, chat) == nil && chat.Usage != nil {
				chat.ExtraFields.RawResponse = json.RawMessage(m.raw)
				return extractBilledUsage(withBilledChatReasoning(chat), c, r)
			}
		}
	}
	return extractBilledUsage(m.raw, c, r)
}

func (b *Bifrost) directStream(ctx context.Context, ch <-chan *schemas.BifrostStreamChunk, a Attempt, r Request, emit Emit, out Result) (Result, error) {
	var meter directMeter
	var sdk *schemas.BifrostPassthroughUsage
	var pending []byte
	var sawEvent bool
	countImages := a.Capability.countsImages()
	send := func(raw []byte) error {
		var kind string
		var parts [][]byte
		for _, line := range bytes.Split(raw, []byte("\n")) {
			line = bytes.TrimSpace(line)
			switch {
			case bytes.HasPrefix(line, []byte("data:")):
				parts = append(parts, bytes.TrimSpace(line[5:]))
			case bytes.HasPrefix(line, []byte("event:")):
				kind = strings.TrimSpace(string(line[6:]))
			}
		}
		data := bytes.Join(parts, []byte("\n"))
		if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
			return nil
		}
		if !countImages {
			meter.observe(data)
		}
		mapped, err := directOutput(data, r.PublicModel)
		if err != nil {
			return err
		}
		if bytes.ContainsAny(mapped, "\r\n") {
			var compact bytes.Buffer
			if json.Compact(&compact, mapped) != nil {
				return ErrInvalidRequest
			}
			mapped = compact.Bytes()
		}
		if len(r.WebSocketInput) > 0 {
			name := gjson.GetBytes(mapped, "type").String()
			if name == "response.completed" || name == "response.incomplete" {
				out.Output, out.ContentType = bytes.Clone(mapped), "application/json"
			}
		}
		event := Event{Data: mapped, Type: kind}
		if r.nativeProtocol == ProtocolGeminiGenerateContent {
			event.NativeBody = mapped
		}
		if err = emit(ctx, event); err != nil {
			return err
		}
		if countImages {
			meter.observeImage(data, kind, *a.Capability.Billing)
		}
		sawEvent = true
		out.OutputDelivered = out.OutputDelivered || event.HasDeliverableOutput()
		return nil
	}
	for chunk := range ch {
		if chunk == nil {
			continue
		}
		if chunk.BifrostError != nil {
			out.PartialUsage = usageInError(meter.raw, sdk)
			out.Usage = meter.failedUsage(a, r, sdk)
			return NormalizeBifrostFailure(a, r, out, chunk.BifrostError)
		}
		res := chunk.BifrostPassthroughResponse
		if res == nil {
			continue
		}
		if res.PassthroughUsage != nil {
			sdk = res.PassthroughUsage
		}
		if res.StatusCode >= 300 {
			out.PartialUsage = usageInError(res.Body, sdk)
			meter.observe(res.Body)
			out.Usage = meter.failedUsage(a, r, sdk)
			out.ProviderError, out.State = true, "failed"
			return out, &UpstreamFailure{Status: res.StatusCode}
		}
		pending = append(pending, res.Body...)
		if len(pending) > 32<<20 {
			return out, fmt.Errorf("model stream event too large")
		}
		for {
			i, n := bytes.Index(pending, []byte("\n\n")), 2
			if j := bytes.Index(pending, []byte("\r\n\r\n")); j >= 0 && (i < 0 || j < i) {
				i, n = j, 4
			}
			if i < 0 {
				break
			}
			if err := send(pending[:i]); err != nil {
				out.Usage = meter.failedUsage(a, r, sdk)
				out.ProviderError = errors.As(err, new(*UpstreamFailure))
				return out, err
			}
			pending = pending[i+n:]
		}
	}
	if len(pending) > 0 {
		if err := send(pending); err != nil {
			out.Usage = meter.failedUsage(a, r, sdk)
			out.ProviderError = errors.As(err, new(*UpstreamFailure))
			return out, err
		}
	}
	out.Usage = meter.usage(a, r, sdk)
	if ctx.Err() != nil {
		return out, ctx.Err()
	}
	if !sawEvent {
		return out, &UpstreamFailure{}
	}
	out.State = "completed"
	return out, nil
}
