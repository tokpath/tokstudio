package modelruntime

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/schemas"
)

const maxGeminiVideoDownloadBytes = 32 << 20

// Gemini's operation result can supply an arbitrary asset URL. Send the key
// only to the configured origin and independently validate every redirect.
func (b *Bifrost) downloadGeminiVideo(ctx context.Context, base, secret string, video *schemas.BifrostVideoGenerationResponse) (*schemas.BifrostVideoDownloadResponse, error) {
	if video == nil || video.Status != schemas.VideoStatusCompleted || len(video.Videos) == 0 {
		return nil, ErrUsageUnknown
	}
	asset := video.Videos[0]
	result := &schemas.BifrostVideoDownloadResponse{VideoID: video.ID, ContentType: "video/mp4", ExtraFields: video.ExtraFields}
	if strings.HasPrefix(asset.ContentType, "video/") {
		result.ContentType = asset.ContentType
	}
	switch {
	case asset.Type == schemas.VideoOutputTypeBase64 && asset.Base64Data != nil:
		if base64.StdEncoding.DecodedLen(len(*asset.Base64Data)) > maxGeminiVideoDownloadBytes+2 {
			return nil, ErrUsageUnknown
		}
		content, err := base64.StdEncoding.DecodeString(*asset.Base64Data)
		if err != nil || len(content) == 0 || len(content) > maxGeminiVideoDownloadBytes {
			return nil, ErrUsageUnknown
		}
		result.Content = content
	case asset.Type == schemas.VideoOutputTypeURL && asset.URL != nil:
		if base == "" {
			base = "https://generativelanguage.googleapis.com"
		}
		origin, err := url.Parse(base)
		if err != nil {
			return nil, ErrUsageUnknown
		}
		result.Content, err = b.fetchGeminiVideoURL(ctx, origin, *asset.URL, secret)
		if err != nil {
			return nil, err
		}
	default:
		return nil, ErrUsageUnknown
	}
	return result, nil
}

func (b *Bifrost) fetchGeminiVideoURL(ctx context.Context, origin *url.URL, raw, secret string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	client := b.mediaClient()
	defer client.CloseIdleConnections()
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || b.checkGeminiVideoURL(req.Context(), req.URL, secret) != nil {
			return http.ErrUseLastResponse
		}
		setGeminiVideoAuth(req, origin, secret)
		return nil
	}
	target, err := url.Parse(raw)
	if err != nil || b.checkGeminiVideoURL(ctx, target, secret) != nil {
		return nil, ErrUsageUnknown
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, ErrUsageUnknown
	}
	setGeminiVideoAuth(req, origin, secret)
	res, err := client.Do(req)
	if err != nil {
		return nil, errMediaTemporarilyUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, &UpstreamFailure{Status: res.StatusCode}
	}
	return readMediaBody(res.Body, maxGeminiVideoDownloadBytes)
}

func (b *Bifrost) checkGeminiVideoURL(ctx context.Context, u *url.URL, secret string) error {
	if u == nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		u.Scheme != "https" && !(b.config.AllowTestLoopback && u.Scheme == "http") ||
		len(secret) >= 8 && (strings.Contains(u.String(), secret) || strings.Contains(u.Path, secret)) ||
		b.config.ResourceGuard == nil {
		return ErrUsageUnknown
	}
	if len(secret) >= 8 {
		for _, values := range u.Query() {
			for _, value := range values {
				if strings.Contains(value, secret) {
					return ErrUsageUnknown
				}
			}
		}
	}
	if err := b.config.ResourceGuard(ctx, u.String()); err != nil {
		return ErrUsageUnknown
	}
	return nil
}

func setGeminiVideoAuth(req *http.Request, origin *url.URL, secret string) {
	req.Header.Del("x-goog-api-key")
	if secret != "" && req.URL.Scheme == origin.Scheme && strings.EqualFold(req.URL.Hostname(), origin.Hostname()) &&
		geminiVideoPort(req.URL) == geminiVideoPort(origin) {
		req.Header.Set("x-goog-api-key", secret)
	}
}

func geminiVideoPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	switch u.Scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	default:
		return ""
	}
}
