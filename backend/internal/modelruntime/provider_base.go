package modelruntime

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	bifrost "github.com/maximhq/bifrost/core"
	"github.com/maximhq/bifrost/core/schemas"
)

// UsesNativeBaseURL identifies the protocols whose SDK adapters need the base
// URL to build operation-, model-, and stream-specific request paths.
func UsesNativeBaseURL(provider string) bool {
	return provider == string(schemas.Gemini) || provider == string(schemas.Elevenlabs)
}

var providerVersionPattern = regexp.MustCompile(`^v[0-9]+(?:(?:alpha|beta)[0-9]*)?$`)

// ProviderAPIVersion returns the terminal API version, including preview versions.
func ProviderAPIVersion(basePath string) string {
	version := path.Base(basePath)
	if providerVersionPattern.MatchString(version) {
		return version
	}
	return ""
}

// DefaultProviderBaseURL supplies the origin and API prefix used by the SDK.
func DefaultProviderBaseURL(provider string) string {
	switch provider {
	case "openai":
		return "https://api.openai.com/v1"
	case "anthropic":
		return "https://api.anthropic.com/v1"
	case "gemini":
		return "https://generativelanguage.googleapis.com/v1beta"
	case "openrouter":
		return "https://openrouter.ai/api/v1"
	case "elevenlabs":
		return "https://api.elevenlabs.io/v1"
	default:
		return ""
	}
}

func SameProviderOrigin(base, endpoint string) bool {
	a, e := url.Parse(base)
	b, err := url.Parse(endpoint)
	return e == nil && err == nil && sameProviderOrigin(a, b)
}

func sameProviderOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && (a.Scheme == "https" || a.Scheme == "http") && a.Hostname() != "" &&
		a.User == nil && b.User == nil && strings.EqualFold(a.Hostname(), b.Hostname()) && providerPort(a) == providerPort(b)
}

func providerPort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func (b *Bifrost) checkedEndpoint(ctx context.Context, raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(raw, "#") || (u.Scheme != "https" && u.Scheme != "http") || b.config.EndpointGuard == nil {
		return nil, ErrInvalidRequest
	}
	if err = b.config.EndpointGuard(ctx, raw); err != nil {
		return nil, err
	}
	return u, nil
}

func nativeBaseURL(provider schemas.ModelProvider, u *url.URL) string {
	prefix := strings.TrimRight(u.EscapedPath(), "/")
	switch provider {
	case schemas.Gemini:
		// Gemini expects its version as part of the provider's base URL.
		if ProviderAPIVersion(prefix) == "" {
			prefix += "/v1beta"
		}
	case schemas.Elevenlabs:
		// ElevenLabs includes /v1 in each SDK operation's path.
		prefix = strings.TrimSuffix(prefix, "/v1")
	}
	return u.Scheme + "://" + u.Host + prefix
}

// ElevenLabs prefixes operation paths with /v1 in the SDK. An explicitly
// versioned gateway still needs the operation path under the selected version.
func elevenVersionedSpeechEndpoint(base string, request schemas.BifrostSpeechRequest, stream bool) (string, error) {
	if schemas.IsElevenlabsSoundModel(request.Model) && !stream {
		return base + "/sound-generation", nil
	}
	voice := request.Params.VoiceConfig
	if voice == nil || voice.Voice == nil || *voice.Voice == "" || *voice.Voice == "." || *voice.Voice == ".." {
		return "", ErrInvalidRequest
	}
	endpoint := base + "/text-to-speech/" + url.PathEscape(*voice.Voice)
	if stream {
		return endpoint + "/stream", nil
	}
	if request.Params.WithTimestamps != nil && *request.Params.WithTimestamps {
		return endpoint + "/with-timestamps", nil
	}
	return endpoint, nil
}

const maxIdleProviderBaseClients = 8

type providerBaseRoute struct {
	provider schemas.ModelProvider
	baseURL  string
}

type providerBaseClient struct {
	sdk      *bifrost.Bifrost
	inFlight int
	idleAt   time.Time
}

// SDK clients hold their BaseURL in provider state. Share the dial boundary and
// keep a bounded number of idle clients so route edits can replace an address
// without disrupting accepted requests or retaining old workers indefinitely.
type providerBaseClients struct {
	ctx     context.Context
	proxy   *schemas.ProxyConfig
	mu      sync.Mutex
	clients map[providerBaseRoute]*providerBaseClient
}

func (c *providerBaseClients) acquire(provider schemas.ModelProvider, baseURL string) (*bifrost.Bifrost, func(), error) {
	key := providerBaseRoute{provider, baseURL}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.clients == nil {
		return nil, nil, fmt.Errorf("bifrost unavailable")
	}
	client := c.clients[key]
	if client == nil {
		sdk, err := initSDK(c.ctx, runtimeAccount{providers: map[schemas.ModelProvider]bool{provider: true}, proxy: c.proxy, baseURL: baseURL})
		if err != nil {
			return nil, nil, fmt.Errorf("initialize bifrost for custom provider: %w", err)
		}
		client = &providerBaseClient{sdk: sdk}
		c.clients[key] = client
	}
	client.inFlight++
	return client.sdk, func() { c.release(client) }, nil
}

func (c *providerBaseClients) release(client *providerBaseClient) {
	c.mu.Lock()
	client.inFlight--
	if client.inFlight != 0 {
		c.mu.Unlock()
		return
	}
	client.idleAt = time.Now()
	var oldestKey providerBaseRoute
	var oldest *providerBaseClient
	idleCount := 0
	if len(c.clients) > maxIdleProviderBaseClients {
		for key, candidate := range c.clients {
			if candidate.inFlight == 0 {
				idleCount++
				if oldest == nil || candidate.idleAt.Before(oldest.idleAt) {
					oldestKey, oldest = key, candidate
				}
			}
		}
	}
	if idleCount > maxIdleProviderBaseClients {
		delete(c.clients, oldestKey)
	}
	c.mu.Unlock()
	if idleCount > maxIdleProviderBaseClients {
		oldest.sdk.Shutdown()
	}
}

func (c *providerBaseClients) close() {
	c.mu.Lock()
	clients := c.clients
	c.clients = nil
	c.mu.Unlock()
	for _, client := range clients {
		client.sdk.Shutdown()
	}
}
