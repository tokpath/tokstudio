package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPostgresDisconnectBeforeFirstEventSettlesVerifiedPartialOutput(t *testing.T) {
	f := setup(t, "100", nil)
	client, disconnect := context.WithCancel(f.ctx)
	defer disconnect()
	upstreamFailure := errors.New("supplier closed after confirmed usage")
	deliveries := 0
	f.s.Runtime = testRuntimeFunc(func(upstream context.Context, _ modelruntime.Attempt, _ modelruntime.Request, emit modelruntime.Emit) (modelruntime.Result, error) {
		disconnect()
		if upstream.Err() != nil {
			t.Fatal("client disconnect interrupted the admitted request")
		}
		for _, data := range []string{`{"delta":"confirmed partial output"}`, `{"delta":"more output"}`} {
			if err := emit(upstream, modelruntime.Event{Data: json.RawMessage(data)}); err != nil {
				return modelruntime.Result{}, err
			}
		}
		return modelruntime.Result{State: "failed", ErrorCode: "upstream_error", Usage: measured("10", "7")}, upstreamFailure
	})
	out, err := f.s.Execute(client, f.key.Key, "partial-disconnect", request(t, true), func(context.Context, modelruntime.Event) error {
		deliveries++
		return ErrClientDisconnected
	})
	if !errors.Is(err, upstreamFailure) || out.Request.Status != "failed" || out.Request.Reason != "upstream_error" || out.Request.ChargedATG.String() != "0.017" {
		t.Fatalf("verified partial output did not settle: status=%s charge=%s err=%v", out.Request.Status, out.Request.ChargedATG, err)
	}
	if deliveries != 1 || out.Request.DeliveredAt != nil {
		t.Fatalf("closed stream recorded delivery: writes=%d delivered_at=%v", deliveries, out.Request.DeliveredAt)
	}
	_, _ = f.s.Execute(f.ctx, f.key.Key, "partial-disconnect", request(t, true), func(context.Context, modelruntime.Event) error { return nil })
	var attempts int64
	if err := f.db.Model(&AttemptRecord{}).Where("request_id=?", out.Request.ID).Count(&attempts).Error; err != nil || attempts != 1 {
		t.Fatal("partial request regenerated", attempts, err)
	}
}

func externalRuntime(t *testing.T, f fixture) string {
	t.Helper()
	base := strings.TrimRight(os.Getenv("TOKENHUB_MODEL_MOCK_URL"), "/")
	if base == "" {
		t.Skip("separately deployed model mock required")
	}
	if f.s.ResultStore == nil {
		t.Fatal("private S3 required")
	}
	loopbackRuntime(t, f, base)
	return base
}

func loopbackRuntime(t *testing.T, f fixture, base string) {
	t.Helper()
	origin, err := url.Parse(base)
	if err != nil || origin.Hostname() != "127.0.0.1" {
		t.Fatal("explicit test loopback required")
	}
	runtime, err := modelruntime.NewBifrost(f.ctx, modelruntime.BifrostConfig{Providers: []string{"openai"}, AllowTestLoopback: true, Credentials: f.cat, EndpointGuard: func(_ context.Context, target string) error {
		u, err := url.Parse(target)
		if err != nil || u.Host != origin.Host {
			return modelruntime.ErrInvalidRequest
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(runtime.Close)
	f.s.Runtime = runtime
}

func TestExternalStreamingBillsReliableDisconnectedUsageAndNeverRegenerates(t *testing.T) {
	if os.Getenv("TOKENHUB_MODEL_MOCK_URL") == "" {
		t.Skip("separately deployed model mock required")
	}
	for _, tc := range []struct {
		name, model               string
		disconnectClient, charged bool
	}{
		{"success", "test-chat", false, true},
		{"client_disconnect_before_metering", "test-chat", true, true},
		{"provider_disconnect_after_output", "test-chat-stream-drop", false, false},
		{"provider_omits_usage", "test-chat-usage-missing", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t, "100", nil)
			externalRuntime(t, f)
			var row struct{ Definition []byte }
			if err := f.db.Table("tokenhub_upstreams").Select("definition").Where("id='upstream'").Take(&row).Error; err != nil {
				t.Fatal(err)
			}
			var upstream catalog.UpstreamModel
			if err := json.Unmarshal(row.Definition, &upstream); err != nil {
				t.Fatal(err)
			}
			upstream.Model = tc.model
			if err := f.cat.SaveUpstream(f.ctx, f.operator, upstream, 1); err != nil {
				t.Fatal(err)
			}
			// A healthy second candidate makes accidental regeneration observable.
			upstream.ID, upstream.Model, upstream.Priority = "fallback", "test-chat", 99
			if err := f.cat.SaveUpstream(f.ctx, f.operator, upstream, 0); err != nil {
				t.Fatal(err)
			}
			output := 0
			client, disconnect := context.WithCancel(f.ctx)
			defer disconnect()
			result, err := f.s.Execute(client, f.key.Key, "stream", request(t, true), func(_ context.Context, event modelruntime.Event) error {
				if len(event.Data) > 0 {
					output++
					if tc.disconnectClient {
						if event.Usage != nil {
							t.Fatal("fixture supplied usage before the disconnect")
						}
						disconnect()
						return ErrClientDisconnected
					}
				}
				return nil
			})
			if output == 0 {
				t.Fatal("no real upstream output reached the customer", err)
			}
			if tc.disconnectClient && (err != nil || output != 1) {
				t.Fatal("client disconnect interrupted upstream execution or continued delivery", output, err)
			}
			if tc.charged {
				if result.Request.Status != "completed" || result.Request.ChargedATG.String() != "0.017" {
					t.Fatal("reliable stream not settled", result.Request, err)
				}
			} else {
				wantStatus, wantCharge, reason := "failed", "0", "upstream_error"
				if tc.model == "test-chat-usage-missing" {
					// Successful output with 2 input + 6 output estimated tokens.
					wantStatus, wantCharge, reason = "completed", "0.008", "estimated_usage"
				}
				if result.Request.Status != wantStatus || result.Request.ChargedATG.String() != wantCharge || result.Request.Reason != reason {
					t.Fatal("wrong terminal stream outcome", result.Request.Status, result.Request.ChargedATG, result.Request.Reason, err)
				}
				budget, err := f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Time{})
				if err != nil || !budget.HeldATG.IsZero() || budget.SpentATG.String() != wantCharge {
					t.Fatal(budget, err)
				}
				late, err := f.s.Settle(f.ctx, nil, result.Request.ID, measured("10", "7"))
				if err != nil || late.ChargedATG.String() != wantCharge || late.Status != wantStatus {
					t.Fatal("late usage changed customer charge", late, err)
				}
			}
			_, _ = f.s.Execute(f.ctx, f.key.Key, "stream", request(t, true), func(context.Context, modelruntime.Event) error { return nil })
			var attempts int64
			if err := f.db.Model(&AttemptRecord{}).Where("request_id=?", result.Request.ID).Count(&attempts).Error; err != nil || attempts != 1 {
				t.Fatal("stream regenerated", attempts, err)
			}
			if err = f.l.Reconcile(f.ctx, nil, f.ordinaryAccount(t).ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestExternalAsyncVideoUsesOriginalTaskAndBillsOnceAcrossPollingAndDownloads(t *testing.T) {
	if os.Getenv("TOKENHUB_MODEL_MOCK_URL") == "" {
		t.Skip("separately deployed model mock required")
	}
	capability := modelruntime.Capability{Operation: modelruntime.Video, UsageRules: []modelruntime.UsageRule{{Component: "seconds", Unit: "second", Path: "/provider/seconds"}}, BillableBounds: map[string]string{"seconds": "4"}}
	f := setup(t, "100", nil, capability)
	externalRuntime(t, f)
	input, err := modelruntime.DecodeProtocol("incoming", modelruntime.Video, []byte(`{"model":"public-model","prompt":"a blue dot","seconds":"4","size":"720x1280"}`))
	if err != nil {
		t.Fatal(err)
	}
	started, err := f.s.Execute(f.ctx, f.key.Key, "video-original", input, nil)
	if err != nil || started.Request.Status != "submitted" || !started.Request.ChargedATG.IsZero() {
		t.Fatal("submission billed before actual usage", started.Request.Status, err)
	}
	_, err = f.s.Execute(f.ctx, f.key.Key, "video-original", input, nil)
	if !errors.Is(err, ErrInProgress) {
		t.Fatal("duplicate submission should follow original", err)
	}
	completed := started.Request
	deadline := time.Now().Add(35 * time.Second)
	for time.Now().Before(deadline) {
		completed, err = f.s.RefreshAsync(f.ctx, started.Request.ID)
		if err != nil {
			t.Fatal("original task lookup failed", err)
		}
		if completed.Status == "completed" {
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if completed.Status != "completed" || completed.ChargedATG.String() != "0.04" {
		t.Fatal("actual duration not settled", completed.Status, completed.ChargedATG.String())
	}
	for i := 0; i < 2; i++ {
		again, err := f.s.RefreshAsync(f.ctx, started.Request.ID)
		if err != nil || again.ChargedATG.String() != "0.04" {
			t.Fatal("polling changed charge", err)
		}
		video, err := f.s.DownloadAsync(f.ctx, f.customer, started.Request.ID)
		if err != nil || len(video.Binary) == 0 {
			t.Fatal("original video download failed", err)
		}
	}
	if _, err = f.s.DownloadAsync(f.ctx, uuid.NewString(), started.Request.ID); err == nil {
		t.Fatal("other customer downloaded task")
	}
	var attempts, postings int64
	if err = f.db.Model(&AttemptRecord{}).Where("request_id=?", started.Request.ID).Count(&attempts).Error; err != nil || attempts != 1 {
		t.Fatal("task resubmitted", attempts, err)
	}
	if err = f.db.Table("ledger_journals").Where("operator_id=? AND business_key=?", f.operator, "usage:"+started.Request.ID).Count(&postings).Error; err != nil || postings != 1 {
		t.Fatal("task double billed", postings, err)
	}
	f.s.now = func() time.Time { return time.Now().Add(25 * time.Hour) }
	if _, err = f.s.DownloadAsync(f.ctx, f.customer, started.Request.ID); err == nil {
		t.Fatal("provider retention bypassed local retention")
	}
}

// Exercise both SDK paths through an actual task URL. An accepted duration
// and a lookup error are not billable findings. Only terminal usage is.
func TestVideoTerminalUsageThroughBifrost(t *testing.T) {
	for _, mode := range []string{catalog.ForwardStandard, catalog.ForwardDirect} {
		t.Run(mode, func(t *testing.T) {
			var created, polled atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "POST /v1/videos":
					created.Add(1)
					fmt.Fprint(w, `{"id":"original-task","model":"test-video","status":"queued","seconds":"8"}`)
				case "GET /v1/videos/original-task":
					if polled.Add(1) == 1 {
						w.WriteHeader(503)
						fmt.Fprint(w, `{"error":{"code":"temporary","message":"retry lookup"}}`)
						return
					}
					fmt.Fprint(w, `{"id":"original-task","model":"test-video","status":"failed","seconds":"8","usage":{"video_seconds":2},"error":{"code":"generation_failed","message":"interrupted"}}`)
				default:
					t.Error("unexpected task request", r.Method, r.URL.Path)
					w.WriteHeader(400)
				}
			}))
			defer server.Close()
			t.Setenv("TOKENHUB_MODEL_MOCK_URL", server.URL)
			f := setup(t, "20", nil, modelruntime.DefaultBilling(modelruntime.Video).Capability(modelruntime.Video, false))
			loopbackRuntime(t, f, server.URL)
			p, e := f.cat.ModelPool(f.ctx, catalog.DefaultModelPoolID)
			if e != nil {
				t.Fatal(e)
			}
			p.Forwarding = mode
			if _, e = f.cat.SaveModelPool(f.ctx, f.operator, p, p.Version); e != nil {
				t.Fatal(e)
			}
			r, e := modelruntime.DecodeProtocol("incoming", modelruntime.Video, []byte(`{"model":"public-model","prompt":"blue","seconds":"8","size":"720x1280"}`))
			if e != nil {
				t.Fatal(e)
			}
			first, e := f.s.Execute(f.ctx, f.key.Key, "metered-video", r, nil)
			if e != nil || first.Request.Status != "submitted" || first.Request.EstimateATG.String() != "0.08" {
				t.Fatal(e, first.Request.Status, first.Request.EstimateATG)
			}
			id := first.Request.ID
			if pending, e := f.s.RefreshAsync(f.ctx, id); e == nil || pending.Status != "submitted" || f.ordinaryAccount(t).Held.String() != "0.08" {
				t.Fatal("query error was treated as terminal", pending.Status, e)
			}
			for range 2 {
				done, e := f.s.RefreshAsync(f.ctx, id)
				if e != nil || done.Status != "failed" || done.ChargedATG.String() != "0.02" {
					t.Fatal("failed task lost verified usage", done.Status, done.Reason, done.ChargedATG, e)
				}
			}
			budget, e := f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Time{})
			balance := f.ordinaryAccount(t)
			if e != nil || budget.SpentATG.String() != "0.02" || !budget.HeldATG.IsZero() || balance.Balance.String() != "19.98" || !balance.Held.IsZero() || created.Load() != 1 || polled.Load() != 2 {
				t.Fatal("unexpected lifecycle", budget, balance.Balance, balance.Held, e, created.Load(), polled.Load())
			}
			t.Log("8s requested, first lookup 503, task failed after 2s, charged=0.02 once, held=0, one submission, two lookups")
		})
	}
}
