// Package observability records operational metadata only. It never records
// prompts, generated content, cookies, credentials, query strings or bodies.
package observability

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

type Metrics struct {
	Registry            *prometheus.Registry
	requests            *prometheus.CounterVec
	duration            *prometheus.HistogramVec
	jobs                *prometheus.CounterVec
	modelDiagnostics    *prometheus.CounterVec
	verificationMail    *prometheus.CounterVec
	verificationMailAge *prometheus.HistogramVec
}

func New() *Metrics {
	r := prometheus.NewRegistry()
	m := &Metrics{Registry: r, requests: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tokenhub_http_requests_total", Help: "HTTP requests by registered route and outcome."}, []string{"method", "route", "status_class"}), duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "tokenhub_http_request_duration_seconds", Help: "HTTP request duration, including streamed response lifetime.", Buckets: []float64{.01, .05, .1, .5, 1, 5, 15, 60, 300}}, []string{"method", "route"}), jobs: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tokenhub_worker_jobs_total", Help: "Durable worker job attempts by type and outcome."}, []string{"kind", "outcome"})}
	m.verificationMail = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tokenhub_verification_mail_total", Help: "Verification mail worker outcomes. Accepted means accepted by SMTP."}, []string{"outcome"})
	m.verificationMailAge = prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "tokenhub_verification_mail_age_seconds", Help: "Time from queue insertion to the observed verification mail outcome.", Buckets: []float64{1, 5, 15, 30, 60, 120, 240, 300, 600}}, []string{"outcome"})
	m.modelDiagnostics = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "tokenhub_model_diagnostic_issues_total", Help: "Model diagnostic records or payloads that could not be retained by reason."}, []string{"reason"})
	r.MustRegister(m.requests, m.duration, m.jobs, m.modelDiagnostics, m.verificationMail, m.verificationMailAge, collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	return m
}
func (m *Metrics) ModelDiagnostic(reason string) {
	if m != nil {
		m.modelDiagnostics.WithLabelValues(reason).Inc()
	}
}
func (m *Metrics) Handler() gin.HandlerFunc {
	return gin.WrapH(promhttp.HandlerFor(m.Registry, promhttp.HandlerOpts{}))
}
func (m *Metrics) HTTP() gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()
		requestID := c.GetHeader("X-Request-ID")
		if _, e := uuid.Parse(requestID); e != nil {
			requestID = uuid.NewString()
		}
		c.Header("X-Request-ID", requestID)
		c.Set("request_id", requestID)
		ctx := otel.GetTextMapPropagator().Extract(c.Request.Context(), propagation.HeaderCarrier(c.Request.Header))
		route := c.FullPath()
		if route == "" {
			route = "unmatched"
		}
		method := c.Request.Method
		switch method {
		case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		default:
			method = "OTHER"
		}
		probe := route == "/metrics" || route == "/readyz" || route == "/healthz"
		options := []trace.SpanStartOption{trace.WithTimestamp(start), trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(attribute.String("http.request.method", method), attribute.String("http.route", route), attribute.String("request.id", requestID))}
		var span trace.Span
		if !probe {
			ctx, span = otel.Tracer("tokenhub/http").Start(ctx, method+" "+route, options...)
			defer span.End()
		}
		c.Request = c.Request.WithContext(ctx)
		c.Next()
		status := c.Writer.Status()
		if probe && status >= 400 {
			_, span = otel.Tracer("tokenhub/http").Start(ctx, method+" "+route, options...)
			defer span.End()
		}
		if span != nil {
			span.SetAttributes(attribute.Int("http.response.status_code", status))
			if status >= 500 {
				span.SetStatus(codes.Error, "server error")
			}
		}
		if route != "/metrics" {
			m.requests.WithLabelValues(method, route, strconv.Itoa(status/100)+"xx").Inc()
			m.duration.WithLabelValues(method, route).Observe(time.Since(start).Seconds())
		}
	}
}
func (m *Metrics) Job(kind string, failed bool) {
	// Never promote a caller-supplied subject or customer ID into a metric label.
	switch kind {
	case "brand_domain", "catalog_changes", "registration_release", "registration_reward", "incentive_events",
		"incentive_notification", "usage", "image_task", "stock_alert", "restriction_reviews",
		"invoice_review", "retention", "partition_maintenance":
	default:
		kind = "other"
	}
	outcome := "completed"
	if failed {
		outcome = "retry_or_review"
	}
	m.jobs.WithLabelValues(kind, outcome).Inc()
}

func (m *Metrics) VerificationMail(outcome string, age time.Duration) {
	switch outcome {
	case "accepted", "expired_unsent", "superseded", "retry", "exhausted":
		m.verificationMail.WithLabelValues(outcome).Inc()
		m.verificationMailAge.WithLabelValues(outcome).Observe(max(0, age.Seconds()))
	}
}
