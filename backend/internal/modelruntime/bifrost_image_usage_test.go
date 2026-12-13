package modelruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBifrostImageEditPreservesNativeCacheMeasurements(t *testing.T) {
	for _, tc := range []struct {
		name      string
		stream    bool
		cacheJSON string
		want      map[string]int64
	}{
		{"plain", false, "", map[string]int64{"input_text_tokens": 10, "cache_text": 0, "input_image_tokens": 20, "cache_image": 0, "output_image_tokens": 18}},
		{"cache", false, `,"cached_tokens":7,"cached_tokens_details":{"text_tokens":2,"image_tokens":5}`,
			map[string]int64{"input_text_tokens": 8, "cache_text": 2, "input_image_tokens": 15, "cache_image": 5, "output_image_tokens": 18}},
		{"stream cache", true, `,"cached_tokens":7,"cached_tokens_details":{"text_tokens":2,"image_tokens":5}`,
			map[string]int64{"input_text_tokens": 8, "cache_text": 2, "input_image_tokens": 15, "cache_image": 5, "output_image_tokens": 18}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				usage := `{"input_tokens":30,"output_tokens":18,"total_tokens":48,"input_tokens_details":{"text_tokens":10,"image_tokens":20` + tc.cacheJSON + `}}`
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "data: {\"type\":\"image_edit.completed\",\"b64_json\":\"iVBORw0KGgo=\",\"usage\":%s}\n\n", usage)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"data":[{"b64_json":"iVBORw0KGgo="}],"usage":%s}`, usage)
			}))
			defer server.Close()
			profile := BillingProfile{
				Input:  []BillingItem{{Modality: "text", Template: "tokens"}, {Modality: "image", Template: "tokens"}},
				Output: []BillingItem{{Modality: "image", Template: "tokens"}},
			}
			a := testAttempt(server.URL, profile.Capability(ImageEdit, tc.stream))
			r := Request{
				ID: a.RequestID, PublicModel: a.PublicModel, Operation: ImageEdit, Stream: tc.stream,
				Input: json.RawMessage(`{"prompt":"edit","images":[{"image":"iVBORw0KGgo="}]}`), InputTypes: []string{"text", "image"},
			}
			checkOutput := func(raw json.RawMessage) {
				t.Helper()
				for _, private := range []string{"extra_fields", "raw_response", "cached_tokens_details"} {
					if strings.Contains(string(raw), private) {
						t.Fatalf("private provider usage leaked through public output: %s", raw)
					}
				}
			}
			out, err := newTestRuntime(t).Execute(t.Context(), a, r, func(_ context.Context, event Event) error {
				checkOutput(event.Data)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			assertCacheUsage(t, out.Usage, tc.want)
			checkOutput(out.Output)

			if tc.stream {
				// The adapter must also retain that cache split when only
				// text uses tokens and the two pictures are billed by count.
				a.Capability = countedImageProfile().Capability(ImageEdit, true)
				result, err := newTestRuntime(t).Execute(t.Context(), a, r, func(context.Context, Event) error { return nil })
				if err != nil {
					t.Fatal(err)
				}
				checkCountedImages(t, result.Usage, UsageSourceNormalized, 1, 1, 8, 2, 0)
			}
		})
	}
}
