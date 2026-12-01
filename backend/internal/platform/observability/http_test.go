package observability

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestHTTPTracesBusinessAndFailedProbes(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	original := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder)))
	t.Cleanup(func() { otel.SetTracerProvider(original) })

	router := gin.New()
	router.Use(New().HTTP())
	for _, path := range []string{"/healthz", "/metrics", "/readyz", "/business"} {
		router.GET(path, func(c *gin.Context) {
			if c.Query("error") != "" {
				c.Status(http.StatusServiceUnavailable)
			} else {
				c.Status(http.StatusOK)
			}
		})
	}
	for _, path := range []string{"/healthz", "/metrics", "/readyz", "/business", "/readyz?error=1"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Header().Get("X-Request-ID") == "" {
			t.Fatalf("%s has no request ID", path)
		}
	}
	spans := recorder.Ended()
	if len(spans) != 2 || spans[0].Name() != "GET /business" || spans[1].Name() != "GET /readyz" || spans[1].Status().Code != codes.Error {
		t.Fatalf("unexpected exported spans: %v", spans)
	}
}
