package usage

import (
	"context"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

// Measure a single invocation on the monotonic application clock, without
// mixing the API and database wall clocks or measuring settlement overhead.
type attemptClock struct {
	start, first, last time.Time
	elapsed            time.Duration
}

func (c *attemptClock) observe(arrived time.Time) {
	if c.first.IsZero() {
		c.first = arrived
	}
	c.last = arrived
}

type attemptObservation struct {
	modelruntime.Usage
	ElapsedUS     int64 `json:"upstream_elapsed_us,omitempty"`
	FirstOutputUS int64 `json:"first_output_us,omitempty"`
	OutputSpanUS  int64 `json:"output_span_us,omitempty"`
}

func (c attemptClock) observation(u modelruntime.Usage) attemptObservation {
	out := attemptObservation{Usage: u, ElapsedUS: c.elapsed.Microseconds()}
	if !c.start.IsZero() && !c.first.IsZero() {
		out.FirstOutputUS = max(1, c.first.Sub(c.start).Microseconds())
		out.OutputSpanUS = max(0, c.last.Sub(c.first).Microseconds())
	}
	return out
}

type SupplierQualityReport struct {
	From time.Time            `json:"from"`
	To   time.Time            `json:"to"`
	Rows []SupplierQualityRow `json:"rows"`
}

// Each row compares the same supplier connection, route, model, capability and
// streaming mode. Preserve the attempted model names even if a route is edited.
type SupplierQualityRow struct {
	RouteID        string            `json:"route_id"`
	ConnectionID   string            `json:"connection_id"`
	ConnectionName string            `json:"connection_name"`
	UpstreamModel  string            `json:"upstream_model"`
	PoolName       string            `json:"pool_name"`
	PoolNames      map[string]string `gorm:"serializer:json" json:"pool_names,omitempty"`
	ModelName      string            `json:"model_name"`
	Operation      string            `json:"operation"`
	Streaming      bool              `json:"streaming"`

	Attempts       int64 `json:"attempts"`
	Succeeded      int64 `json:"succeeded"`
	Retries        int64 `json:"retries"`
	RetrySucceeded int64 `json:"retry_succeeded"`
	Timeouts       int64 `json:"timeouts"`
	Limited        int64 `json:"limited"`
	AccessErrors   int64 `json:"access_errors"`
	Rejections     int64 `json:"rejections"`
	ServerErrors   int64 `json:"server_errors"`
	LocalErrors    int64 `json:"local_errors"`
	Cancelled      int64 `json:"cancelled"`
	OtherErrors    int64 `json:"other_errors"`

	Estimated       int64    `json:"estimated"`
	Partial         int64    `json:"partial"`
	Unmetered       int64    `json:"unmetered"`
	DurationSamples int64    `json:"duration_samples"`
	DurationP50MS   *float64 `json:"duration_p50_ms" gorm:"column:duration_p50_ms"`
	DurationP95MS   *float64 `json:"duration_p95_ms" gorm:"column:duration_p95_ms"`
	FirstSamples    int64    `json:"first_samples"`
	FirstP50MS      *float64 `json:"first_p50_ms" gorm:"column:first_p50_ms"`
	FirstP95MS      *float64 `json:"first_p95_ms" gorm:"column:first_p95_ms"`
	RateSamples     int64    `json:"rate_samples"`
	EffectiveTPS    *float64 `json:"effective_tps"`
	StreamSamples   int64    `json:"stream_samples"`
	StreamTPS       *float64 `json:"stream_tps"`
}

// SupplierQuality is a platform-only read, authorized by the caller. Bind the
// same half-open time window on both partition keys. No background probes,
// per-chunk writes or extra copies of prompts, answers or secrets.
func (s *Service) SupplierQuality(ctx context.Context, period string) (SupplierQualityReport, error) {
	var report SupplierQualityReport
	var window time.Duration
	switch period {
	case "24h":
		window = 24 * time.Hour
	case "7d":
		window = 7 * 24 * time.Hour
	case "30d":
		window = 30 * 24 * time.Hour
	default:
		return report, catalog.ErrInvalidInput
	}
	// Admission timestamps come from the database. A fast call can otherwise
	// appear to be in the future if the API clock is slightly behind.
	db := s.DB.WithContext(ctx)
	to, err := s.businessTime(db)
	if err != nil {
		return report, err
	}
	report.To = to
	report.From = report.To.Add(-window)
	report.Rows = []SupplierQualityRow{}
	err = db.Raw(supplierQualitySQL, report.From, report.To, report.From, report.To).Scan(&report.Rows).Error
	return report, err
}

// The terminal attempt, not the customer's final request, is the observation.
// A provider rejection and a subsequent successful fallback must both count.
// Submitted jobs and unissued requests have no observable result. If a task
// expired without a definitive result, keep it visible as unknown.
const supplierQualitySQL = `
WITH attempts AS (
 SELECT a.upstream_id route_id,coalesce(nullif(a.definition->>'credential_id',''),a.provider_id) connection_id,
  coalesce(a.definition->>'upstream_model','') upstream_model,
  r.model_id,coalesce(nullif(a.definition->>'public_model',''),nullif(r.model_call_name,''),r.model_id) model_name,
  r.operation,r.streaming,
  a.request_accepted_at,a.request_id,a.started_at,a.id,
  CASE
   WHEN a.state='completed' THEN 'ok'
   WHEN a.provider_status IN (408,504,524) OR a.error_code='upstream_timeout' THEN 'timeout'
   WHEN a.provider_status=429 OR a.error_code='rate_limited' THEN 'limited'
   WHEN a.provider_status IN (401,402,403) OR a.error_code='upstream_authentication_failed' THEN 'access'
   WHEN a.provider_status=499 OR a.error_code='request_cancelled' THEN 'cancelled'
   WHEN a.provider_status BETWEEN 400 AND 499 THEN 'rejection'
   WHEN a.provider_status BETWEEN 500 AND 599 THEN 'server'
   WHEN a.error_code IN ('input_quantity_unavailable','route_contract_violation','unsupported_capability',
                           'invalid_model_request','usage_bound_exceeded','model_execution_failed') THEN 'local'
   ELSE 'other'
  END outcome,
  CASE WHEN a.state='completed' THEN
   CASE WHEN coalesce(a.usage->>'reliable','false')<>'true' THEN 'missing'
        WHEN coalesce(a.usage->'omitted','[]'::jsonb)<>'[]'::jsonb THEN 'partial'
        WHEN a.usage->>'source'='estimated_output' THEN 'estimated' END
  END metering,
  CASE WHEN a.state='completed' THEN coalesce(
    (a.usage->>'upstream_elapsed_us')::float8/1000000,
    CASE WHEN a.completed_at>=a.started_at THEN extract(epoch FROM a.completed_at-a.started_at)::float8 END)
  END seconds,
  CASE WHEN a.state='completed' AND r.streaming THEN (a.usage->>'first_output_us')::float8 END first_us,
  CASE WHEN a.state='completed' AND r.streaming THEN (a.usage->>'output_span_us')::float8 END span_us,
  meter.output
 FROM usage_attempts a JOIN usage_requests r ON r.id=a.request_id AND r.accepted_at=a.request_accepted_at
 -- Read a confirmed counter once for all rate aggregates, keeping a single
 -- attempt even when there are several measurements or no output counter.
 LEFT JOIN LATERAL (
  SELECT part->>'quantity' AS output FROM jsonb_array_elements(a.usage->'measurements') part
  WHERE a.state='completed' AND r.operation IN ('chat','responses','messages')
    AND a.usage->>'source' IN ('normalized_quantities','provider_usage','provider_metadata','verified_output')
    AND part->>'component' IN ('output','output_text_tokens') AND part->>'unit'='token' LIMIT 1
 ) meter ON true
 WHERE a.request_accepted_at>=? AND a.request_accepted_at<? AND r.accepted_at>=? AND r.accepted_at<?
 AND (a.state IN ('completed','failed','outcome_unknown') OR
      (a.state IN ('submitted','dispatching') AND r.status='free' AND r.reason='usage_unverified_before_deadline'))
 -- Keep this projection below the window sort. Inlining it would sort full
 -- attempt definitions and usage JSON instead of the few extracted fields.
 OFFSET 0
), measured AS (
 -- Count only dispatched attempts, so a local refusal before dispatch does
 -- not turn the first supplier actually reached into a fallback sample.
 SELECT *,row_number() OVER (PARTITION BY request_accepted_at,request_id ORDER BY started_at,id)>1 AS retry,
  CASE WHEN metering IS NULL AND output ~ '^[0-9]{1,15}([.]0+){0,1}$' THEN output::float8 END tokens
 FROM attempts
), grouped AS (
 SELECT route_id,connection_id,upstream_model,model_id,model_name,operation,streaming,
  count(*) attempts,count(*) FILTER (WHERE outcome='ok') succeeded,
  count(*) FILTER (WHERE retry) retries,count(*) FILTER (WHERE retry AND outcome='ok') retry_succeeded,
  count(*) FILTER (WHERE outcome='timeout') timeouts,count(*) FILTER (WHERE outcome='limited') limited,
  count(*) FILTER (WHERE outcome='access') access_errors,count(*) FILTER (WHERE outcome='rejection') rejections,
  count(*) FILTER (WHERE outcome='server') server_errors,count(*) FILTER (WHERE outcome='local') local_errors,
  count(*) FILTER (WHERE outcome='cancelled') cancelled,count(*) FILTER (WHERE outcome='other') other_errors,
  count(*) FILTER (WHERE metering='estimated') estimated,count(*) FILTER (WHERE metering='partial') partial,
  count(*) FILTER (WHERE metering='missing') unmetered,
  count(seconds) duration_samples,
  percentile_cont(0.50) within group (order by seconds)*1000 duration_p50_ms,
  percentile_cont(0.95) within group (order by seconds)*1000 duration_p95_ms,
  count(first_us) first_samples,
  percentile_cont(0.50) within group (order by first_us)/1000 first_p50_ms,
  percentile_cont(0.95) within group (order by first_us)/1000 first_p95_ms,
  count(*) FILTER (WHERE tokens>0 AND seconds>0) rate_samples,
  percentile_cont(0.50) within group (order by tokens/nullif(seconds,0)) FILTER (WHERE tokens>0 AND seconds>0) effective_tps,
  count(*) FILTER (WHERE tokens>1 AND span_us>0) stream_samples,
  percentile_cont(0.50) within group (order by (tokens-1)*1000000/nullif(span_us,0)) FILTER (WHERE tokens>1 AND span_us>0) stream_tps
 FROM measured
 GROUP BY route_id,connection_id,upstream_model,model_id,model_name,operation,streaming
)
SELECT g.*,coalesce(c.name,'') connection_name,coalesce(p.name,'') pool_name,p.names AS pool_names
FROM grouped g LEFT JOIN tokenhub_provider_credentials c ON c.id=g.connection_id
 LEFT JOIN tokenhub_public_models m ON m.id=g.model_id LEFT JOIN tokenhub_model_pools p ON p.id=m.pool_id
ORDER BY g.attempts DESC,g.model_name,g.route_id,g.connection_id,g.upstream_model,g.operation,g.streaming`
