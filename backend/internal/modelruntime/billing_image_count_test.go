package modelruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func countedImageProfile() BillingProfile {
	return BillingProfile{
		Input:  []BillingItem{{Modality: "text", Template: "tokens"}, {Modality: "image", Template: "images"}},
		Output: []BillingItem{{Modality: "image", Template: "images"}, {Modality: "text", Template: "tokens"}},
	}
}

func checkCountedImages(t *testing.T, got Usage, source string, input, output, text, cache, reply int64) {
	t.Helper()
	expected := map[string]int64{"input_image_images": input, "output_image_images": output, "input_text_tokens": text, "cache_text": cache, "output_text_tokens": reply}
	actual := qmap(got)
	if !got.Reliable || got.Source != source || len(actual) != len(expected) {
		t.Fatalf("unexpected measurement: %+v", got)
	}
	for k, q := range expected {
		if actual[k] == nil || actual[k].Cmp(big.NewRat(q, 1)) != 0 {
			t.Fatalf("want %s=%d, got %v", k, q, actual)
		}
	}
}

func TestCountedImagesWithText(t *testing.T) {
	for _, tc := range []struct {
		name               string
		edit               bool
		counters, source   string
		text, cache, reply int64
	}{
		{"no usage", false, `null`, EstimatedUsage, 0, 0, 0},
		{"only total", true, `{"total_tokens":3034}`, EstimatedUsage, 0, 0, 0},
		{"no aggregate", false, `{"input_tokens":20,"output_tokens":1024}`, EstimatedUsage, 20, 0, 0},
		{"prompt only with cache", false, `{"input_tokens":20,"input_tokens_details":{"cached_tokens":4},"output_tokens":1024,"total_tokens":1044}`, UsageSourceNormalized, 16, 4, 0},
		{"unsplit edit", true, `{"input_tokens":600,"output_tokens":1024,"total_tokens":1624}`, EstimatedUsage, 0, 0, 0},
		{"edit with cache and text output", true, `{"input_tokens":600,"input_tokens_details":{"text_tokens":15,"image_tokens":585,"cached_tokens":10,"cached_tokens_details":{"text_tokens":3,"image_tokens":7}},"output_tokens":1024,"output_tokens_details":{"image_tokens":1020,"text_tokens":4},"total_tokens":1624}`, UsageSourceNormalized, 12, 3, 4},
		{"partial edit breakdown", true, `{"input_tokens_details":{"text_tokens":10},"output_tokens":500}`, EstimatedUsage, 10, 0, 0},
		{"known image remainder", true, `{"input_tokens":600,"input_tokens_details":{"image_tokens":588},"output_tokens":1024,"total_tokens":1624}`, UsageSourceNormalized, 12, 0, 0},
		{"cache detail without cache total", true, `{"input_tokens":20,"input_tokens_details":{"text_tokens":10,"image_tokens":10,"cached_tokens_details":{"text_tokens":3}},"output_tokens":10,"total_tokens":30}`, UsageSourceNormalized, 7, 3, 0},
		{"counter mismatch", true, `{"input_tokens":20,"input_tokens_details":{"text_tokens":50},"output_tokens":10,"output_tokens_details":{"text_tokens":11},"total_tokens":30}`, EstimatedUsage, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			op := Image
			body := `{"model":"public-model","prompt":"a","n":3}`
			var inputs int64
			if tc.edit {
				op = ImageEdit
				inputs = 2
				body = `{"model":"public-model","prompt":"a","n":3,"images":[{"image_url":"https://example.com/in.png"},{"image":"aW1hZ2U="}]}`
			}
			r, err := DecodeProtocol("request", op, []byte(body))
			if err != nil {
				t.Fatal(err)
			}
			c := countedImageProfile().Capability(op, false)
			q := EstimateUsage(c, r)
			for key, want := range map[string]int64{"input_image_images": inputs, "output_image_images": 3, "output_text_tokens": 0} {
				if value, ok := new(big.Rat).SetString(q[key]); !ok || value.Cmp(big.NewRat(want, 1)) != 0 {
					t.Fatalf("reserve %s: %v", key, q)
				}
			}
			raw := json.RawMessage(`{"data":[{"b64_json":"aW1hZ2U="},{"url":"https://example.com/out.png"},{}],"usage":` + tc.counters + `}`)
			checkCountedImages(t, extractBilledUsage(raw, c, r), tc.source, inputs, 2, tc.text, tc.cache, tc.reply)
		})
	}
}

func TestCountedImageDoesNotRequireAnInputPictureRate(t *testing.T) {
	r := Request{Operation: Image, Input: json.RawMessage(`{"prompt":"image"}`)}
	for _, in := range []BillingItem{{Modality: "text", Template: "tokens", CacheWrite: []string{"all"}}, {Modality: "all", Template: "tokens"}} {
		p := DefaultBilling(Image)
		p.Input = []BillingItem{in}
		u := extractBilledUsage(json.RawMessage(`{"data":[{"url":"https://example.com/image.png"}]}`), p.Capability(Image, false), r)
		if !u.Reliable || u.Source != EstimatedUsage || qmap(u)["output_image_images"].Cmp(big.NewRat(1, 1)) != 0 || qmap(u)[in.Key("input")].Sign() != 0 {
			t.Fatal(u)
		}
	}
}

func TestImageAggregateAloneIsNotTwoZeroCounters(t *testing.T) {
	p := BillingProfile{Input: []BillingItem{{Modality: "text", Template: "tokens"}}, Output: []BillingItem{{Modality: "image", Template: "tokens"}}}
	r := Request{Operation: Image, Input: json.RawMessage(`{"prompt":"image"}`)}
	if usage := extractBilledUsage(json.RawMessage(`{"data":[{"b64_json":"YWJj"}],"usage":{"total_tokens":50}}`), p.Capability(Image, false), r); usage.Reliable {
		t.Fatal("invented a zero usage split", usage)
	}
}

func TestImageEditRejectsCompetingSources(t *testing.T) {
	for _, item := range []string{`{"image_url":"https://example.com/a","url":"https://example.com/b"}`, `{"image_url":"https://example.com/a","image":"YWJj"}`} {
		if _, err := DecodeProtocol("request", ImageEdit, []byte(`{"model":"public-model","prompt":"edit","images":[`+item+`]}`)); err == nil {
			t.Fatal("accepted ambiguous image", item)
		}
	}
}

func TestCountedImageDirectResult(t *testing.T) {
	const usage = `{"input_tokens":8,"output_tokens":82,"total_tokens":90,"output_tokens_details":{"image_tokens":80,"text_tokens":2}}`
	for _, mode := range []string{"stream", "failed", "empty", "missing"} {
		t.Run(mode, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
				if q.URL.Path == "/out.png" {
					if q.Header.Get("Authorization") != "" {
						t.Error("media request carried API credential")
					}
					_ = png.Encode(w, image.NewRGBA(image.Rect(0, 0, 2, 2)))
					return
				}
				if mode == "stream" {
					w.Header().Set("Content-Type", "text/event-stream")
					for _, frame := range []string{
						`{"type":"image_generation.partial_image","b64_json":"YWJj"}`,
						`{"type":"image_generation.completed","index":0,"b64_json":"aW1hZ2U="}`,
						`{"type":"image_generation.completed","index":0,"b64_json":"aW1hZ2U="}`,
						`{"type":"image_generation.completed","index":1,"url":"http://` + q.Host + `/out.png"}`,
						`{"usage":` + usage + `}`,
						`[DONE]`,
					} {
						fmt.Fprint(w, "data: "+frame+"\n\n")
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				switch mode {
				case "failed":
					w.WriteHeader(http.StatusInternalServerError)
					fmt.Fprint(w, `{"error":{"message":"failed"},"data":[{"b64_json":"YWJj"}]}`)
				case "empty":
					fmt.Fprint(w, `{"data":[]}`)
				case "missing":
					fmt.Fprint(w, `{"data":[{"b64_json":"YWJj"}]}`)
				}
			}))
			defer srv.Close()
			stream := mode == "stream"
			r, err := DecodeProtocol("request", Image, []byte(fmt.Sprintf(`{"model":"public-model","prompt":"a","n":3,"stream":%t}`, stream)))
			if err != nil {
				t.Fatal(err)
			}
			a := testAttempt(srv.URL, countedImageProfile().Capability(Image, stream))
			a.Direct = true
			runtime := newTestRuntime(t)
			runtime.config.ResourceGuard = func(_ context.Context, target string) error {
				if target != srv.URL+"/out.png" {
					return ErrInvalidRequest
				}
				return nil
			}
			out, err := runtime.Execute(t.Context(), a, r, func(_ context.Context, e Event) error {
				if strings.Contains(string(e.Data), "out.png") {
					t.Error("leaked media link")
				}
				return nil
			})
			if (err != nil) != (mode == "failed") {
				t.Fatal(mode, err)
			}
			switch mode {
			case "stream":
				checkCountedImages(t, out.Usage, UsageSourceNormalized, 0, 2, 8, 0, 2)
			case "missing":
				checkCountedImages(t, out.Usage, EstimatedUsage, 0, 1, 0, 0, 0)
			default:
				if out.Usage.Reliable {
					t.Fatal("billed a failed or empty response", out.Usage)
				}
			}
		})
	}
}
