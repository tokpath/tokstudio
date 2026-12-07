package modelruntime

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/maximhq/bifrost/core/schemas"
)

func TestGeminiVideoAuthNormalizesDefaultPort(t *testing.T) {
	const key = "synthetic-key"
	for _, tc := range []struct {
		name, origin, target string
		want                 string
	}{
		{"explicit HTTPS origin", "https://gateway.example.test:443/v1beta", "https://gateway.example.test/files/video", key},
		{"explicit HTTPS target", "https://gateway.example.test/v1beta", "https://GATEWAY.example.test:443/files/video", key},
		{"explicit HTTP origin", "http://gateway.example.test:80/v1beta", "http://gateway.example.test/files/video", key},
		{"same alternate port", "https://gateway.example.test:8443/v1beta", "https://gateway.example.test:8443/files/video", key},
		{"different effective port", "https://gateway.example.test/v1beta", "https://gateway.example.test:8443/files/video", ""},
		{"different protocol", "https://gateway.example.test/v1beta", "http://gateway.example.test:443/files/video", ""},
		{"different hostname", "https://gateway.example.test/v1beta", "https://asset.example.test:443/files/video", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			origin, err := url.Parse(tc.origin)
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequest(http.MethodGet, tc.target, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("x-goog-api-key", "inherited-key")
			setGeminiVideoAuth(req, origin, key)
			if got := req.Header.Get("x-goog-api-key"); got != tc.want {
				t.Fatalf("unexpected authentication header %q", got)
			}
		})
	}
}

func TestGeminiVideoAssetOnlyAuthenticatesConfiguredOrigin(t *testing.T) {
	const secret = "synthetic-gemini-video-key"
	var mediaCalls, originCalls atomic.Int32
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mediaCalls.Add(1)
		if r.Header.Get("X-Goog-Api-Key") != "" {
			t.Error("different media origin received the supplier key")
		}
		fmt.Fprint(w, "synthetic clip")
	}))
	t.Cleanup(media.Close)
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		originCalls.Add(1)
		if r.Header.Get("X-Goog-Api-Key") != secret {
			t.Error("configured supplier origin did not receive its key")
		}
		http.Redirect(w, r, media.URL+"/signed-asset", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(origin.Close)
	b := &Bifrost{config: BifrostConfig{AllowTestLoopback: true, ResourceGuard: func(_ context.Context, address string) error {
		if !strings.HasPrefix(address, origin.URL+"/") && !strings.HasPrefix(address, media.URL+"/") {
			return ErrInvalidRequest
		}
		return nil
	}}}
	raw := origin.URL + "/file"
	video := &schemas.BifrostVideoGenerationResponse{ID: "synthetic-operation", Status: schemas.VideoStatusCompleted,
		Videos: []schemas.VideoOutput{{Type: schemas.VideoOutputTypeURL, URL: &raw}}}
	result, err := b.downloadGeminiVideo(t.Context(), origin.URL+"/v1beta", secret, video)
	if err != nil || string(result.Content) != "synthetic clip" || originCalls.Load() != 1 || mediaCalls.Load() != 1 {
		t.Fatal("download through a signed redirect did not complete", err)
	}
	raw = media.URL + "/signed-asset?key=" + secret
	if _, err := b.downloadGeminiVideo(t.Context(), origin.URL+"/v1beta", secret, video); !errors.Is(err, ErrUsageUnknown) || mediaCalls.Load() != 1 {
		t.Fatal("query exposed the supplier key to the media origin", err)
	}
}
