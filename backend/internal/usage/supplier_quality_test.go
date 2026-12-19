package usage

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestSupplierStreamClockDoesNotChangeMetering(t *testing.T) {
	start := time.Now()
	c := attemptClock{start: start}
	u := measured("10", "8")
	before, _ := json.Marshal(u)
	raw, _ := json.Marshal(c.observation(u))
	if string(before) != string(raw) {
		t.Fatal("unexpected timing on an unmeasured call")
	}
	c.observe(start.Add(17 * time.Millisecond))
	if got := c.observation(u); got.FirstOutputUS != 17000 || got.OutputSpanUS != 0 {
		t.Fatal(got)
	}
	c.observe(start.Add(317 * time.Millisecond))
	c.elapsed = 340 * time.Millisecond
	if got := c.observation(u); got.FirstOutputUS != 17000 || got.OutputSpanUS != 300000 || got.ElapsedUS != 340000 {
		t.Fatal(got)
	}
	raw, _ = json.Marshal(c.observation(u))
	var settled modelruntime.Usage
	if err := json.Unmarshal(raw, &settled); err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(settled)
	if string(after) != string(before) {
		t.Fatal("observation changed billable usage")
	}
}

func TestPostgresSupplierQualityStreamAndReplay(t *testing.T) {
	f := setup(t, "100", nil)
	f.s.Runtime = testRuntimeFunc(func(ctx context.Context, _ modelruntime.Attempt, _ modelruntime.Request, emit modelruntime.Emit) (modelruntime.Result, error) {
		for _, body := range []string{
			`{"choices":[{"delta":{"role":"assistant"}}]}`,
			`{"choices":[{"delta":{"content":"hello"}}]}`,
			`{"usage":{"completion_tokens":7}}`,
		} {
			if err := emit(ctx, modelruntime.Event{Data: json.RawMessage(body)}); err != nil {
				return modelruntime.Result{}, err
			}
		}
		return modelruntime.Result{State: "completed", Usage: measured("10", "7")}, nil
	})
	for i := 0; i < 2; i++ {
		got, err := f.s.Execute(f.ctx, f.key.Key, "quality-once", request(t, true), func(context.Context, modelruntime.Event) error { return nil })
		// This synthetic stream has no stored body. Replay can only read the
		// old result; it cannot create another attempt or charge.
		var want error
		if i == 1 {
			want = ErrResultUnavailable
		}
		if !errors.Is(err, want) || got.Replay != (i == 1) || got.Request.ChargedATG.Cmp(d("0.017")) != 0 {
			t.Fatalf("settlement or replay: %v, %v", got.Request.ChargedATG, err)
		}
	}
	report, err := f.s.SupplierQuality(f.ctx, "24h")
	if err != nil || len(report.Rows) != 1 {
		t.Fatalf("quality: %v %v", report, err)
	}
	row := report.Rows[0]
	if !row.Streaming || row.Attempts != 1 || row.Succeeded != 1 || row.Retries != 0 || row.FirstSamples != 1 || row.FirstP50MS == nil || *row.FirstP50MS <= 0 ||
		row.StreamTPS != nil || row.RateSamples != 1 || row.EffectiveTPS == nil || row.ConnectionName != "integration test key" || row.UpstreamModel != "test-chat" {
		t.Fatalf("role or usage-only frame counted, or missing metrics: %+v", row)
	}
	raw, _ := json.Marshal(report)
	if strings.Contains(string(raw), "integration-test-secret") || strings.Contains(string(raw), "hello") {
		t.Fatal("exposed supplier secret or content")
	}
}

func TestPostgresSupplierQualityWindowsAndAttribution(t *testing.T) {
	f := setup(t, "100", nil)
	now := time.Now().UTC().Truncate(time.Microsecond)
	f.s.now = func() time.Time { return now }
	exec := func(sql string, args ...any) {
		t.Helper()
		if e := f.db.Exec(sql, args...).Error; e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO usage_requests
 (id,customer_id,operator_id,brand_id,ownership_version,key_id,source,business_key,fingerprint,model_id,operation,streaming,status,
 accepted_at,usage_deadline,window_start,estimate_atg,price_snapshot,candidates)
 SELECT gen_random_uuid(),?,?,?,1,?,'api','quality-'||n,'fixture','public-model','chat',true,'completed',
 ?::timestamptz-n*interval '1 day',?::timestamptz+interval '1 minute',?,0,'{}','[]'
 FROM unnest(ARRAY[0,1,7,30,31]) n`, f.customer, f.operator, f.brand, f.key.Key.ID, now, now, now)
	exec(`INSERT INTO usage_attempts(id,request_id,upstream_id,provider_id,definition,state,provider_status,usage,started_at,completed_at,request_accepted_at)
 SELECT gen_random_uuid(),id,route,'provider',jsonb_build_object('credential_id',conn,'public_model','snapshot','upstream_model','vendor/model'),s,http,u::jsonb,accepted_at,accepted_at+duration*interval '1 second',accepted_at
 FROM usage_requests CROSS JOIN (VALUES
 ('fast','credential','completed',0,'{"reliable":true,"source":"normalized_quantities","upstream_elapsed_us":2000000,"first_output_us":200000,"output_span_us":1000000,"measurements":[{"component":"output","unit":"token","quantity":"21.000"}]}',102),
 ('fast','credential','completed',0,'{"reliable":true,"source":"estimated_output","measurements":[{"component":"output","unit":"token","quantity":"4000"}]}',4),
 ('fast','credential','completed',0,'{"reliable":true,"source":"provider_usage","omitted":["input"]}',6),
 ('fast','credential','completed',0,NULL,8),
 ('bad','retired','failed',524,NULL,60),
 ('bad','retired','failed',429,NULL,0),
 ('bad','retired','failed',400,NULL,0),
 ('bad','retired','outcome_unknown',502,NULL,0),
 ('bad','retired','failed',403,NULL,0),
 ('bad','retired','not_dispatched',0,NULL,0),
 ('bad','retired','submitted',0,NULL,0),
 ('bad','retired','dispatching',0,NULL,0)
 ) a(route,conn,s,http,u,duration) WHERE business_key LIKE 'quality-%'`)
	if _, err := f.s.SupplierQuality(f.ctx, "365d"); err == nil {
		t.Fatal("unbounded query")
	}
	for period, mul := range map[string]int64{"24h": 1, "7d": 2, "30d": 3} {
		report, err := f.s.SupplierQuality(f.ctx, period)
		if err != nil || len(report.Rows) != 2 {
			t.Fatalf("%s: %+v %v", period, report, err)
		}
		bad, fast := report.Rows[0], report.Rows[1]
		if bad.Retries+fast.Retries != 8*mul {
			t.Fatal("each request must have exactly one initial supplier attempt")
		}
		if bad.Attempts != 5*mul || bad.Succeeded != 0 || bad.ServerErrors != mul || bad.Timeouts != mul ||
			bad.AccessErrors != mul || bad.Rejections != mul || bad.Limited != mul ||
			bad.ConnectionName != "" || bad.DurationP50MS != nil || bad.Unmetered != 0 {
			t.Fatalf("failure attribution: %+v", bad)
		}
		if fast.ModelName != "snapshot" || fast.Attempts != 4*mul || fast.Succeeded != 4*mul ||
			fast.Estimated != mul || fast.Partial != mul || fast.Unmetered != mul ||
			fast.FirstSamples != mul || fast.RateSamples != mul || fast.StreamSamples != mul || fast.DurationSamples != 4*mul {
			t.Fatalf("quality sample: %+v", fast)
		}
		eq := func(got *float64, want float64) {
			t.Helper()
			if got == nil || math.Abs(*got-want) > 1e-6 {
				t.Fatalf("want %v, got %v", want, got)
			}
		}
		eq(fast.FirstP50MS, 200)
		eq(fast.FirstP95MS, 200)
		eq(fast.DurationP50MS, 5000)
		if mul == 1 {
			eq(fast.DurationP95MS, 7700)
		}
		eq(fast.EffectiveTPS, 10.5)
		eq(fast.StreamTPS, 20)
	}
}
