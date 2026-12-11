package modelruntime

import (
	"bytes"
	"context"
	"encoding/json"
	"math/big"
	"strconv"
	"unicode/utf8"

	"github.com/maximhq/bifrost/core/schemas"
)

type billingStream struct {
	images           map[int]schemas.ImageData
	audio            []byte
	audioOverflow    bool
	imageCosts       map[int]*CostObservation
	textCharacters   int64
	outputModalities map[string]bool
	chatInputDetails map[string]any
	anthropicCache   anthropicCacheEvidence
	chatWireSeen     bool
	chatWireUsage    *chatWireUsage
}

func completedImageEvent(event *schemas.BifrostImageGenerationStreamResponse) bool {
	return event != nil && (event.Type == schemas.ImageGenerationEventTypeCompleted || event.Type == schemas.ImageEditEventTypeCompleted)
}

func responseStreamCompletion(event *schemas.BifrostResponsesStreamResponse) bool {
	return event != nil && (event.Type == schemas.ResponsesStreamResponseTypeCompleted || event.Type == schemas.ResponsesStreamResponseTypeIncomplete)
}

func responseStreamTokenEvidence(event *schemas.BifrostResponsesStreamResponse) bool {
	if event == nil || event.Response == nil || event.Response.Usage == nil {
		return false
	}
	usage := event.Response.Usage
	// Bifrost serializes any omitted count as zero. A provisional zero output
	// on a nonterminal frame also cannot establish the turn's output usage.
	return (usage.InputTokens > 0 || usage.InputTokensExplicitZero) &&
		(usage.OutputTokens > 0 || usage.OutputTokensExplicitZero && responseStreamCompletion(event))
}

func (s *billingStream) measure(ctx context.Context, b *Bifrost, chunk *schemas.BifrostStreamChunk, c Capability, r Request) Usage {
	responses := chunk.BifrostResponsesStreamResponse
	tokenEvidence := len(r.WebSocketInput) == 0 || responseStreamTokenEvidence(responses)
	if c.Billing == nil {
		if !tokenEvidence {
			return Usage{Source: "unknown"}
		}
		return extractUsage(chunk, c)
	}
	if r.Operation == Chat || r.Operation == Responses {
		encoded, _ := json.Marshal(chunk)
		var body map[string]any
		decoder := json.NewDecoder(bytes.NewReader(encoded))
		decoder.UseNumber()
		if decoder.Decode(&body) != nil || body == nil {
			return Usage{Source: "unknown"}
		}
		if r.Operation == Chat {
			choices, _ := body["choices"].([]any)
			for _, raw := range choices {
				choice, _ := raw.(map[string]any)
				delta, _ := choice["delta"].(map[string]any)
				text, _ := delta["content"].(string)
				s.textCharacters += int64(utf8.RuneCountInString(text))
			}
		}
		if r.Operation == Responses && body["type"] == "response.output_text.delta" {
			text, _ := body["delta"].(string)
			s.textCharacters += int64(utf8.RuneCountInString(text))
		}
		if s.outputModalities == nil {
			s.outputModalities = map[string]bool{}
		}
		for _, kind := range outputKinds(body) {
			s.outputModalities[kind] = true
		}
		if choices, ok := body["choices"].([]any); ok {
			for _, raw := range choices {
				choice, _ := raw.(map[string]any)
				delta, _ := choice["delta"].(map[string]any)
				if delta["audio"] != nil {
					s.outputModalities["audio"] = true
				}
			}
		}
		kinds := []any{}
		for _, kind := range []string{"text", "image", "audio", "video"} {
			if s.outputModalities[kind] {
				kinds = append(kinds, kind)
			}
		}
		body["_meter_output_kinds"] = kinds
		if c.Billing.Has("output", "text", "characters") && s.textCharacters == 0 {
			return Usage{Source: "unknown"}
		}
		var tokens tokenFacts
		var nativeDetails map[string]any
		if c.Billing.hasCacheWrite() {
			if r.Operation == Responses {
				tokenEvidence = responseStreamTokenEvidence(responses)
			}
			chat := chunk.BifrostChatResponse
			nativeDetails = nativeTokenDetails(body, chat != nil && chat.ExtraFields.RawResponseFormat == schemas.RawResponseFormatOpenAIChatCompletionChunk, &s.anthropicCache)
			if r.Operation == Chat {
				if nativeDetails != nil {
					s.chatInputDetails = nativeDetails
				}
				nativeDetails = s.chatInputDetails
			}
		}
		if tokenEvidence {
			tokens = readTokenFacts(chunk, c, body, nativeDetails, s.anthropicCache)
		}
		body["_measured_output_characters"] = json.Number(strconv.FormatInt(s.textCharacters, 10))
		return measureBilledUsage(chunk, c, r, body, tokens)
	}
	if image := chunk.BifrostImageGenerationStreamResponse; image != nil {
		if !completedImageEvent(image) {
			return Usage{Source: "unknown"}
		}
		if s.images == nil {
			s.images = map[int]schemas.ImageData{}
		}
		s.images[image.Index] = schemas.ImageData{B64JSON: image.B64JSON, URL: image.URL}
		if c.Billing.Has("output", "image", "tokens") {
			return extractBilledUsage(chunk, c, r)
		}
		images := make([]schemas.ImageData, 0, len(s.images))
		for _, image := range s.images {
			images = append(images, image)
		}
		response := &schemas.BifrostImageGenerationResponse{Data: images, Usage: image.Usage}
		return extractBilledUsage(b.measurableResponse(ctx, response, c), c, r)
	}
	if speech := chunk.BifrostSpeechStreamResponse; speech != nil {
		if !s.audioOverflow && len(s.audio)+len(speech.Audio) <= 32<<20 {
			s.audio = append(s.audio, speech.Audio...)
		} else {
			s.audio = nil
			s.audioOverflow = true
		}
		if speech.Type != schemas.SpeechStreamResponseTypeDone {
			return Usage{Source: "unknown"}
		}
		return extractBilledUsage(&schemas.BifrostSpeechResponse{Audio: s.audio, Usage: speech.Usage}, c, r)
	}
	return extractBilledUsage(chunk, c, r)
}

// Completed image events are indexed, rather than cumulative usage snapshots.
// Replayed events replace the same index and never add a second charge.
func (s *billingStream) cost(ctx context.Context, meter CostMeter, a Attempt, chunk *schemas.BifrostStreamChunk) *CostObservation {
	observation := meter.Observe(ctx, a, chunk)
	image := chunk.BifrostImageGenerationStreamResponse
	if !completedImageEvent(image) {
		return observation
	}
	if s.imageCosts == nil {
		s.imageCosts = map[int]*CostObservation{}
	}
	s.imageCosts[image.Index] = observation
	total := &CostObservation{Source: "unavailable"}
	sum := func(field func(*CostObservation) *Money) *Money {
		value := new(big.Rat)
		currency := ""
		for _, item := range s.imageCosts {
			if item == nil || field(item) == nil {
				return nil
			}
			money := field(item)
			if money.Currency == "" || currency != "" && money.Currency != currency {
				return nil
			}
			currency = money.Currency
			n, ok := new(big.Rat).SetString(money.Amount)
			if !ok || n.Sign() < 0 {
				return nil
			}
			value.Add(value, n)
		}
		return &Money{Currency: currency, Amount: value.FloatString(24)}
	}
	total.ReferenceCost = sum(func(v *CostObservation) *Money { return v.ReferenceCost })
	total.ReportedCost = sum(func(v *CostObservation) *Money { return v.ReportedCost })
	if observation != nil {
		total.Version = observation.Version
		if total.ReferenceCost != nil || total.ReportedCost != nil {
			total.Source = observation.Source
		}
	}
	return total
}
