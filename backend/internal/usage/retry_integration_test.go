package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestExternalFailedAttemptRetriesSameModelAndPreservesAcceptedPlatformPrice(t *testing.T) {
	if os.Getenv("TOKENHUB_MODEL_MOCK_URL") == "" {
		t.Skip("separately deployed model mock required")
	}
	f := setup(t, "100", nil)
	externalRuntime(t, f)
	var row struct{ Definition []byte }
	if e := f.db.Table("tokenhub_upstreams").Select("definition").Where("id='upstream'").Take(&row).Error; e != nil {
		t.Fatal(e)
	}
	var upstream catalog.UpstreamModel
	if e := json.Unmarshal(row.Definition, &upstream); e != nil {
		t.Fatal(e)
	}
	// A definite rejection permits another route. A 503 or disconnected
	// submission may have executed upstream and must remain outcome_unknown.
	upstream.Model = "test-chat-429"
	if e := f.cat.SaveUpstream(f.ctx, f.operator, upstream, 1); e != nil {
		t.Fatal(e)
	}
	upstream.ID, upstream.Model, upstream.Priority = "fallback", "test-chat", 99
	if e := f.cat.SaveUpstream(f.ctx, f.operator, upstream, 0); e != nil {
		t.Fatal(e)
	}
	changed := false
	ex, e := f.s.Execute(f.ctx, f.key.Key, "retry-at-original-price", request(t, true), func(_ context.Context, event modelruntime.Event) error {
		if !changed && len(event.Data) > 0 {
			changed = true
			return nil
		}
		return nil
	})
	if e != nil || !changed || ex.Request.Status != "completed" || ex.Request.ChargedATG.String() != "0.017" {
		t.Fatal("failed route did not recover under the original customer request", ex.Request.Status, ex.Request.ChargedATG, changed, e)
	}
	var attempts []AttemptRecord
	if e = f.db.Where("request_id=?", ex.Request.ID).Order("started_at,id").Find(&attempts).Error; e != nil || len(attempts) != 2 {
		t.Fatal("expected exactly one failed and one successful actual attempt", attempts, e)
	}
	var n int64
	if err := f.db.Table("ledger_holds").Where("purpose <> 'model'").Count(&n).Error; err != nil || n != 0 {
		t.Fatal("retries must not reserve procurement inventory", n, err)
	}
	replay, e := f.s.Execute(f.ctx, f.key.Key, "retry-at-original-price", request(t, true), func(context.Context, modelruntime.Event) error { return nil })
	if (e != nil && !errors.Is(e, ErrResultUnavailable)) || !replay.Replay {
		t.Fatal("replay repeated the generation", replay, e)
	}
	var count int64
	if e = f.db.Model(&AttemptRecord{}).Where("request_id=?", ex.Request.ID).Count(&count).Error; e != nil || count != 2 {
		t.Fatal("replay created another provider attempt", count, e)
	}

	account, e := f.l.AccountInTransaction(f.ctx, nil, f.ordinaryAccount(t).ID)
	if e != nil || account.Balance.String() != "99.983" || !account.Held.IsZero() {
		t.Fatal("internal retry charged twice or retained a hold", account, e)
	}
	if e = f.l.Reconcile(f.ctx, nil, account.ID); e != nil {
		t.Fatal(e)
	}
}

// Use the real Bifrost HTTP client and two healthy routes. The final count is
// taken at the supplier boundary, independent of the number of attempt rows.
func TestPostgresRetryBoundaryCountsSupplierRequests(t *testing.T) {
	for _, sc := range []struct {
		name       string
		status     int
		meter      string
		direct     bool
		wantCalls  int32
		wantCharge string
	}{
		{"rejected", 429, "", true, 2, "0.017"},
		{"timeout", 524, "", true, 1, "0"},
		{"aggregate", 429, `,"usage":{"total_tokens":29}`, true, 1, "0"},
		{"partial", 429, `,"usage":{"prompt_tokens":29}`, true, 1, "0.029"},
		{"zero", 429, `,"usage":{"total_tokens":0}`, true, 2, "0.017"},
		{"adapter-partial", 429, `,"usage":{"prompt_tokens":29}`, false, 1, "0.029"},
	} {
		t.Run(sc.name, func(t *testing.T) {
			var hits atomic.Int32
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload struct{ Model string }
				err := json.NewDecoder(r.Body).Decode(&payload)
				n := hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if n == 1 {
					if err != nil || payload.Model != "test-chat" {
						t.Error("wrong first call", err, payload.Model)
					}
					w.WriteHeader(sc.status)
					fmt.Fprintf(w, `{"error":{"message":"rejected"}%s}`, sc.meter)
					return
				}
				if err != nil || payload.Model != "alternate" {
					t.Error("wrong second call", err, payload.Model)
				}
				fmt.Fprint(w, `{"id":"answer","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17}}`)
			}))
			defer origin.Close()
			t.Setenv("TOKENHUB_MODEL_MOCK_URL", origin.URL)
			f := setup(t, "100", nil, modelruntime.DefaultBilling(modelruntime.Chat).Capability(modelruntime.Chat, false))
			externalRuntime(t, f)
			pool, err := f.cat.ModelPool(f.ctx, catalog.DefaultModelPoolID)
			if err != nil {
				t.Fatal(err)
			}
			if sc.direct {
				pool.Forwarding = catalog.ForwardDirect
				if _, err = f.cat.SaveModelPool(f.ctx, f.operator, pool, pool.Version); err != nil {
					t.Fatal(err)
				}
			}
			var row struct{ Definition []byte }
			if err = f.db.Table("tokenhub_upstreams").Select("definition").Where("id='upstream'").Take(&row).Error; err != nil {
				t.Fatal(err)
			}
			var second catalog.UpstreamModel
			if err = json.Unmarshal(row.Definition, &second); err != nil {
				t.Fatal(err)
			}
			second.ID, second.Model, second.Priority = "fallback", "alternate", 99
			if err = f.cat.SaveUpstream(f.ctx, f.operator, second, 0); err != nil {
				t.Fatal(err)
			}
			key := "no-paid-retry-" + sc.name
			out, callErr := f.s.Execute(f.ctx, f.key.Key, key, request(t, false), nil)
			again, _ := f.s.Execute(f.ctx, f.key.Key, key, request(t, false), nil)
			if !again.Replay || !terminal(out.Request.Status) || (callErr == nil) != (sc.wantCalls == 2) || hits.Load() != sc.wantCalls || out.Request.ChargedATG.String() != sc.wantCharge {
				t.Fatal(again.Replay, out.Request.Status, out.Request.Reason, callErr, hits.Load(), out.Request.ChargedATG, out.Result.ProviderStatus, out.Result.PartialUsage)
			}
			budget, err := f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Time{})
			if err != nil || !budget.HeldATG.IsZero() || budget.SpentATG.String() != sc.wantCharge {
				t.Fatal(budget, err)
			}
			wallet, err := f.l.AccountInTransaction(f.ctx, nil, f.ordinaryAccount(t).ID)
			if err != nil || !wallet.Held.IsZero() || wallet.Balance.Add(budget.SpentATG).String() != "100" {
				t.Fatal(wallet, err)
			}
			t.Logf("%d HTTP calls including replay, %s ATG, both holds 0", hits.Load(), budget.SpentATG)
			report, err := f.s.SupplierQuality(f.ctx, "24h")
			if err != nil || len(report.Rows) != int(sc.wantCalls) {
				t.Fatalf("actual supplier calls: %+v %v", report, err)
			}
			for _, row := range report.Rows {
				switch row.UpstreamModel {
				case "test-chat":
					if row.Attempts != 1 || row.Succeeded != 0 || row.Retries != 0 || row.Limited+row.Timeouts != 1 ||
						(row.Timeouts == 1) != (sc.status == 524) {
						t.Fatalf("first upstream outcome lost after retry or billing: %+v", row)
					}
				case "alternate":
					if row.Attempts != 1 || row.Succeeded != 1 || row.Retries != 1 || row.RetrySucceeded != 1 ||
						row.RateSamples != 1 || row.FirstSamples != 0 {
						t.Fatalf("fallback or idempotent replay counted incorrectly: %+v", row)
					}
				default:
					t.Fatalf("unexpected upstream: %+v", row)
				}
			}
		})
	}
}
