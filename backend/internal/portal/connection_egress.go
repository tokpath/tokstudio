package portal

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/maximhq/bifrost/core/network"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
)

var errSupplierDestination = errors.New("invalid supplier destination")
var errSupplierResponse = errors.New("invalid supplier response")
var errSupplierNetwork = errors.New("supplier transport failed")

func supplierTransportError(err error) error {
	var networkErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &networkErr) && networkErr.Timeout() {
		return context.DeadlineExceeded
	}
	return errSupplierNetwork
}

type supplierHTTP struct {
	client  *http.Client
	baseURL string
	adapter string
	secret  string
}

type supplierHTTPResponse struct {
	status      int
	contentType string
	body        []byte
}

// supplierConnectionClient uses the platform URL policy, pins the dial to the
// public IPs returned by one DNS lookup and never forwards authentication to a
// redirect destination. No environment proxy participates in the request.
func (a *Application) supplierConnectionClient(ctx context.Context, conn catalog.SupplierConnection, secret string) (*supplierHTTP, error) {
	if err := a.guardEndpoint(ctx, conn.BaseURL); err != nil {
		if errors.Is(err, errExternalResolution) {
			if ctx.Err() == context.DeadlineExceeded {
				return nil, context.DeadlineExceeded
			}
			return nil, errSupplierNetwork
		}
		return nil, errSupplierDestination
	}
	base, err := url.Parse(conn.BaseURL)
	if err != nil {
		return nil, errSupplierDestination
	}
	port := base.Port()
	if port == "" {
		port = "443"
		if base.Scheme == "http" {
			port = "80"
		}
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	transport := &http.Transport{
		TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:      true,
		TLSHandshakeTimeout:    5 * time.Second,
		ResponseHeaderTimeout:  25 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		IdleConnTimeout:        5 * time.Second,
		DialContext: func(ctx context.Context, transport, address string) (net.Conn, error) {
			host, requestedPort, err := net.SplitHostPort(address)
			if err != nil || !strings.EqualFold(host, base.Hostname()) || requestedPort != port {
				return nil, errSupplierDestination
			}
			ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
			if err != nil {
				return nil, supplierTransportError(err)
			}
			if len(ips) == 0 {
				return nil, errSupplierDestination
			}
			loopback := a.Config.TestLoopback && (host == "localhost" || host == "127.0.0.1" || host == "::1")
			for _, ip := range ips {
				if (!ip.IsGlobalUnicast() || !network.IsPublicIP(ip) || network.IsMetadataEndpoint(ip)) && !(loopback && ip.IsLoopback()) {
					return nil, errSupplierDestination
				}
			}
			var dialErr error
			for _, ip := range ips {
				connection, err := dialer.DialContext(ctx, transport, net.JoinHostPort(ip.String(), requestedPort))
				if err == nil {
					return connection, nil
				}
				dialErr = supplierTransportError(err)
			}
			return nil, dialErr
		},
	}
	client := &http.Client{Timeout: 35 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	return &supplierHTTP{client: client, baseURL: conn.BaseURL, adapter: conn.Adapter, secret: secret}, nil
}

func (s *supplierHTTP) request(ctx context.Context, method, suffix string, query url.Values, body []byte, contentType string, maxBytes int64) (supplierHTTPResponse, error) {
	endpoint := s.baseURL + suffix
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return supplierHTTPResponse{}, errSupplierDestination
	}
	req.Header.Set("Accept", "application/json, audio/*")
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	switch s.adapter {
	case "anthropic":
		req.Header.Set("x-api-key", s.secret)
		req.Header.Set("anthropic-version", "2023-06-01")
	case "gemini":
		req.Header.Set("x-goog-api-key", s.secret)
	case "elevenlabs":
		req.Header.Set("xi-api-key", s.secret)
	default:
		req.Header.Set("Authorization", "Bearer "+s.secret)
	}
	res, err := s.client.Do(req)
	if err != nil {
		// net/http and upstream errors may contain untrusted names or URLs.
		return supplierHTTPResponse{}, supplierTransportError(err)
	}
	defer res.Body.Close()
	out := supplierHTTPResponse{status: res.StatusCode, contentType: res.Header.Get("Content-Type")}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return out, nil
	}
	out.body, err = io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return out, supplierTransportError(err)
	}
	if int64(len(out.body)) > maxBytes {
		return out, errSupplierResponse
	}
	return out, nil
}

func (s *supplierHTTP) containsSecret(value string) bool {
	return supplierContainsSecret(value, s.secret)
}

func supplierContainsSecret(value, secret string) bool {
	return value == secret || len(secret) >= 8 && strings.Contains(value, secret)
}
