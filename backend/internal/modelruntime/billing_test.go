package modelruntime

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"github.com/maximhq/bifrost/core/schemas"
	"image"
	"image/png"
	"math/big"
	"testing"
)

func picture(t *testing.T, w, h int) string {
	t.Helper()
	var buf bytes.Buffer
	if e := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); e != nil {
		t.Fatal(e)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}
func qmap(u Usage) map[string]*big.Rat {
	out := map[string]*big.Rat{}
	for _, m := range u.Measurements {
		out[m.Component], _ = new(big.Rat).SetString(m.Quantity)
	}
	return out
}
func TestComponentLabelsNameTheCapability(t *testing.T) {
	speech := DefaultBilling(Speech).Components(Speech)
	if len(speech) != 1 || speech[0].Label != "语音生成 · 输入文本" {
		t.Fatal(speech)
	}
	chat := DefaultBilling(Chat).Components(Chat)
	if chat[0].Label != "对话 · 输入（全部按 Token）" || chat[1].Label != "对话 · 缓存读取" || chat[2].Label != "对话 · 输出（全部按 Token）" {
		t.Fatal(chat)
	}
	for _, test := range []struct{ modality, label string }{
		{"text", "输入文本"}, {"image", "输入图片"}, {"audio", "输入音频"}, {"video", "输入视频"},
	} {
		profile := BillingProfile{Input: []BillingItem{{Modality: test.modality, Template: "tokens"}}}
		components := profile.Components(Chat)
		want := BillingComponent{Key: "cache_" + test.modality, Label: "对话 · " + test.label + " · 缓存读取", Unit: "token", Per: "1000000"}
		if len(components) != 2 || components[1] != want {
			t.Errorf("%s cache read: got %+v, want %+v", test.modality, components, want)
		}
	}
	image := BillingProfile{Input: []BillingItem{{Modality: "image", Template: "images"}}, Output: []BillingItem{{Modality: "image", Template: "images", Variants: []BillingVariant{{ID: "hd", Name: "高清", Size: "1024x1024"}}}}}
	if !image.Valid(Image) {
		t.Fatal("image input and sized output")
	}
	labels := image.Components(Image)
	if labels[0].Label != "图片生成 · 输入图片" || labels[1].Label != "图片生成 · 输出图片 · 高清" || labels[2].Key != "output_image_images" || labels[2].Label != "图片生成 · 输出图片" {
		t.Fatal(labels)
	}
	video := BillingProfile{Input: []BillingItem{{Modality: "video", Template: "seconds", Variants: []BillingVariant{{ID: "hd", Name: "高清", Size: "1280x720"}}}}}
	if !video.Valid(Video) {
		t.Fatal("input video resolution rejected")
	}
}
func TestBillingDirectionsRejectOverlappingInputAndOutput(t *testing.T) {
	cases := []struct {
		profile BillingProfile
		valid   bool
	}{
		{BillingProfile{Input: []BillingItem{{Modality: "all", Template: "tokens"}, {Modality: "image", Template: "images"}}}, false},
		{BillingProfile{Input: []BillingItem{{Modality: "image", Template: "images"}, {Modality: "image", Template: "megapixels"}}}, false},
		{BillingProfile{Input: []BillingItem{{Modality: "text", Template: "tokens"}, {Modality: "image", Template: "megapixels"}}, Output: []BillingItem{{Modality: "text", Template: "tokens"}}}, true},
		{BillingProfile{Output: []BillingItem{{Modality: "audio", Template: "images"}}}, false},
	}
	for _, c := range cases {
		if got := c.profile.Valid(Chat); got != c.valid {
			t.Fatalf("%+v valid=%v", c.profile, got)
		}
	}
}

func TestToolHistoryCountsTowardInputTokenEstimate(t *testing.T) {
	for _, test := range []struct {
		operation      Operation
		input          string
		textCharacters int64
	}{
		{Chat, `[{"role":"user","content":"q"},{"role":"assistant","tool_calls":[{"function":{"name":"f","arguments":"{}"}}]},{"role":"tool","content":"result"}]`, 7},
		{Responses, `[{"role":"user","content":"q"},{"type":"function_call","name":"f","arguments":"{}"},{"type":"function_call_output","output":[{"type":"input_text","text":"result"}]}]`, 1},
	} {
		t.Run(string(test.operation), func(t *testing.T) {
			request := Request{Operation: test.operation, Input: json.RawMessage(test.input)}
			capability := DefaultBilling(test.operation).Capability(test.operation, false)
			if got := EstimateUsage(capability, request)["input"]; got != "44.000000000000000000" {
				t.Fatalf("input estimate lost tool history or counted it twice: %s", got)
			}
			if got := sources(request).characters(); got != test.textCharacters {
				t.Fatalf("tool estimation changed the text character measurement: %d", got)
			}
		})
	}
}

func TestCombinedInputUsesTextTokensAndActualImageAreaWithoutOverlap(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"model": "public", "messages": []any{map[string]any{"role": "user", "content": []any{map[string]string{"type": "text", "text": "describe"}, map[string]any{"type": "image_url", "image_url": map[string]string{"url": picture(t, 2, 3)}}}}}})
	r, e := DecodeProtocol("req", Chat, raw)
	if e != nil {
		t.Fatal(e)
	}
	profile := BillingProfile{Input: []BillingItem{{Modality: "text", Template: "tokens"}, {Modality: "image", Template: "megapixels"}}, Output: []BillingItem{{Modality: "text", Template: "tokens"}}}
	c := profile.Capability(Chat, false)
	response := &schemas.BifrostChatResponse{Usage: &schemas.BifrostLLMUsage{PromptTokens: 30, CompletionTokens: 5, TotalTokens: 35, PromptTokensDetails: &schemas.ChatPromptTokensDetails{TextTokens: 10, ImageTokens: 20}}}
	got := extractBilledUsage(response, c, r)
	if !got.Reliable {
		t.Fatal(got)
	}
	values := qmap(got)
	if values["input_text_tokens"].Cmp(big.NewRat(10, 1)) != 0 || values["input_image_megapixels"].Cmp(big.NewRat(6, 1000000)) != 0 || values["output_text_tokens"].Cmp(big.NewRat(5, 1)) != 0 {
		t.Fatal(got)
	}
	response.Usage.PromptTokensDetails = nil
	if got = extractBilledUsage(response, c, r); got.Reliable {
		t.Fatal("aggregate input was charged again as text beside image area", got)
	}
	aggregate := DefaultBilling(Chat).Capability(Chat, false)
	if got = extractBilledUsage(response, aggregate, r); !got.Reliable || qmap(got)["input"].Cmp(big.NewRat(30, 1)) != 0 {
		t.Fatal("aggregate pricing must remain available", got)
	}
}
func TestInputImagesCountEverySubmittedImageAndRejectUnknownArea(t *testing.T) {
	r := Request{Operation: Image, Input: json.RawMessage(`{"prompt":"hi"}`), Params: json.RawMessage(`{"input_images":["https://example.test/a.png","https://example.test/a.png"]}`)}
	profile := BillingProfile{Input: []BillingItem{{Modality: "image", Template: "images"}}, Output: []BillingItem{{Modality: "image", Template: "images"}}}
	response := map[string]any{"data": []any{map[string]string{"url": "https://example.test/out.png"}}}
	got := extractBilledUsage(response, profile.Capability(Image, false), r)
	if !got.Reliable || qmap(got)["input_image_images"].Cmp(big.NewRat(2, 1)) != 0 {
		t.Fatal(got)
	}
	profile.Input[0].Template = "megapixels"
	if got = extractBilledUsage(response, profile.Capability(Image, false), r); got.Reliable {
		t.Fatal("unverified input size became chargeable", got)
	}
}

func TestOfficialImageBillingUsesTokenBreakdownFromResponse(t *testing.T) {
	profile := BillingProfile{
		Input:  []BillingItem{{Modality: "text", Template: "tokens"}, {Modality: "image", Template: "tokens"}},
		Output: []BillingItem{{Modality: "all", Template: "tokens"}},
	}
	req := Request{Operation: ImageEdit, Input: json.RawMessage(`{"prompt":"edit this image","images":[{"url":"https://example.test/image.png"}]}`)}
	details := map[string]any{
		"text_tokens": 10, "image_tokens": 20, "cached_tokens": 7,
		"cached_tokens_details": map[string]int{"text_tokens": 2, "image_tokens": 5},
	}
	response := map[string]any{"usage": map[string]any{
		"input_tokens": 30, "output_tokens": 18, "total_tokens": 48, "input_tokens_details": details,
	}}
	usage := extractBilledUsage(response, profile.Capability(ImageEdit, false), req)
	assertCacheUsage(t, usage, map[string]int64{
		"input_text_tokens": 8, "cache_text": 2, "input_image_tokens": 15, "cache_image": 5, "output": 18,
	})
	if usage.InputTokens != "30" {
		t.Fatalf("reported input context was lost: %+v", usage)
	}
	delete(details, "cached_tokens_details")
	if usage := extractBilledUsage(response, profile.Capability(ImageEdit, false), req); usage.Reliable {
		t.Fatalf("unattributed multimodal cache was charged as known usage: %+v", usage)
	}
}

func TestTranscriptionBillsProcessedInputSecondsAndOutputCharacters(t *testing.T) {
	r := Request{Operation: Transcription, Input: json.RawMessage(`{"file":"not-used-for-provider-reported-duration"}`)}
	p := BillingProfile{Input: []BillingItem{{Modality: "audio", Template: "seconds"}}, Output: []BillingItem{{Modality: "text", Template: "characters"}}}
	seconds := 1.25
	response := &schemas.BifrostTranscriptionResponse{Text: "你好!", Usage: &schemas.TranscriptionUsage{Type: "duration", Seconds: &seconds}}
	got := extractBilledUsage(response, p.Capability(Transcription, false), r)
	if !got.Reliable || qmap(got)["input_audio_seconds"].Cmp(big.NewRat(5, 4)) != 0 || qmap(got)["output_text_characters"].Cmp(big.NewRat(3, 1)) != 0 {
		t.Fatal(got)
	}
}

func TestStreamCharactersAreConfirmedWithoutInventingTokenUsage(t *testing.T) {
	p := BillingProfile{Output: []BillingItem{{Modality: "text", Template: "characters"}}}
	c := p.Capability(Chat, true)
	var chat schemas.BifrostChatResponse
	if e := json.Unmarshal([]byte(`{"choices":[{"index":0,"delta":{"content":"你好!"}}]}`), &chat); e != nil {
		t.Fatal(e)
	}
	chunk := schemas.BifrostStreamChunk{BifrostChatResponse: &chat}
	s := billingStream{}
	got := s.measure(context.Background(), nil, &chunk, c, Request{Operation: Chat})
	if !got.Reliable || qmap(got)["output_text_characters"].Cmp(big.NewRat(3, 1)) != 0 {
		t.Fatal(got)
	}
	// An SDK zero usage envelope must not turn this partial stream into a token bill.
	tokenProfile := DefaultBilling(Chat).Capability(Chat, true)
	if got = s.measure(context.Background(), nil, &chunk, tokenProfile, Request{Operation: Chat}); got.Reliable {
		t.Fatal("invented token evidence", got)
	}
}
func TestNoOutputImageIsZeroOnlyInCompleteEnvelope(t *testing.T) {
	p := BillingProfile{Output: []BillingItem{{Modality: "image", Template: "images"}}}
	c := p.Capability(Chat, false)
	complete := map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": "hello"}}}}
	if got := extractBilledUsage(complete, c, Request{Operation: Chat}); !got.Reliable || qmap(got)["output_image_images"].Sign() != 0 {
		t.Fatal(got)
	}
	if got := extractBilledUsage(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"content": "hello"}}}}, c, Request{Operation: Chat}); got.Reliable {
		t.Fatal("partial output was treated as complete", got)
	}
}
func TestMP4DurationFollowsAtomBoundaries(t *testing.T) {
	box := func(kind string, body []byte) []byte {
		out := make([]byte, 8+len(body))
		binary.BigEndian.PutUint32(out, uint32(len(out)))
		copy(out[4:], kind)
		copy(out[8:], body)
		return out
	}
	mvhd := make([]byte, 20)
	binary.BigEndian.PutUint32(mvhd[12:16], 1000)
	binary.BigEndian.PutUint32(mvhd[16:20], 1250)
	moov := box("moov", box("mvhd", mvhd))
	if got := mp4Seconds(append(box("ftyp", nil), moov...)); got == nil || got.Cmp(big.NewRat(5, 4)) != 0 {
		t.Fatal(got)
	}
	if got := mp4Seconds(box("mdat", moov)); got != nil {
		t.Fatal("trusted payload as metadata", got)
	}
	if got := mp4Seconds(moov[:len(moov)-1]); got != nil {
		t.Fatal("trusted truncated metadata", got)
	}
	tkhd := make([]byte, 84)
	binary.BigEndian.PutUint32(tkhd[76:80], 1280<<16)
	binary.BigEndian.PutUint32(tkhd[80:84], 720<<16)
	sized := box("moov", box("trak", box("tkhd", tkhd)))
	if got := mp4DisplaySize(sized); got != "1280x720" {
		t.Fatal(got)
	}
}

func TestAggregateAudioDurationCannotBeChargedAsOutput(t *testing.T) {
	profile := BillingProfile{Output: []BillingItem{{Modality: "audio", Template: "seconds"}}}
	body := map[string]any{"choices": []any{map[string]any{"message": map[string]any{"audio": map[string]any{"data": "unmeasurable"}}}}, "extra_fields": map[string]any{"raw_response": map[string]any{"usage": map[string]any{"audio_seconds": 10}}}}
	if got := extractBilledUsage(body, profile.Capability(Chat, false), Request{Operation: Chat}); got.Reliable {
		t.Fatal("possibly input-inclusive duration charged as output", got)
	}
	images := BillingProfile{Output: []BillingItem{{Modality: "image", Template: "images"}}}
	bad := map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": []any{map[string]any{"type": "image_url", "image_url": map[string]any{}}}}}}}
	if got := extractBilledUsage(bad, images.Capability(Chat, false), Request{Operation: Chat}); got.Reliable {
		t.Fatal("malformed declared output treated as no image", got)
	}
}

func TestResolutionMeterUsesTheListedSizeOrTheBasePrice(t *testing.T) {
	item := BillingItem{Modality: "image", Template: "images", Variants: []BillingVariant{{ID: "1024x1024", Name: "1024x1024", Size: "1024x1024"}}}
	selected, e := item.SelectVariant([]byte(`{"size":"1024x1024"}`))
	if e != nil || selected != "1024x1024" {
		t.Fatal(selected, e)
	}
	selected, e = item.SelectVariant([]byte(`{"size":"512x512"}`))
	if e != nil || selected != "" {
		t.Fatal(selected, e)
	}
	ambiguous := BillingItem{Variants: []BillingVariant{{ID: "a", Name: "A", Size: "1024x1024"}, {ID: "b", Name: "B", Size: "1024x1024"}}}
	if _, e = ambiguous.SelectVariant([]byte(`{"size":"1024x1024"}`)); e == nil {
		t.Fatal("two prices for one size")
	}
	profile := BillingProfile{Output: []BillingItem{item}}
	capability := profile.Capability(Image, false)
	listed := extractBilledUsage(map[string]any{"data": []any{map[string]any{"url": "https://cdn.example/listed.png", "width": 1024, "height": 1024}}}, capability, Request{Operation: Image, Params: []byte(`{"size":"1024x1024"}`)})
	if !listed.Reliable || qmap(listed)["output_image_images:1024x1024"].Cmp(big.NewRat(1, 1)) != 0 || qmap(listed)["output_image_images"].Sign() != 0 {
		t.Fatal(listed)
	}
	other := extractBilledUsage(map[string]any{"data": []any{map[string]any{"url": "https://cdn.example/other.png", "width": 512, "height": 512}}}, capability, Request{Operation: Image, Params: []byte(`{"size":"512x512"}`)})
	if !other.Reliable || qmap(other)["output_image_images"].Cmp(big.NewRat(1, 1)) != 0 || qmap(other)["output_image_images:1024x1024"].Sign() != 0 {
		t.Fatal(other)
	}
	matched := EstimateUsage(capability, Request{Operation: Image, Params: []byte(`{"size":"1024x1024","n":2}`)})
	if matched["output_image_images:1024x1024"] != "2.000000000000000000" || matched["output_image_images"] != "0" {
		t.Fatal(matched)
	}
	fallback := EstimateUsage(capability, Request{Operation: Image, Params: []byte(`{"size":"512x512","n":2}`)})
	if fallback["output_image_images"] != "2.000000000000000000" || fallback["output_image_images:1024x1024"] != "0" {
		t.Fatal(fallback)
	}
}

func TestEmptyImageEntriesCannotBecomeChargeableImages(t *testing.T) {
	c := DefaultBilling(Image).Capability(Image, false)
	for _, item := range []map[string]any{{}, {"url": "", "b64_json": ""}, {"width": 1024, "height": 1024}} {
		got := extractBilledUsage(map[string]any{"data": []any{item}}, c, Request{Operation: Image})
		if got.Reliable {
			t.Fatal("empty output was billed as an image", got)
		}
	}
}
