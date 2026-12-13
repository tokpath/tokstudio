package usage

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestDirectReleasesImmediatelyAndNeverChargesTheEstimate(t *testing.T) {
	f := setup(t, "100", nil)
	pool, err := f.cat.ModelPool(f.ctx, catalog.DefaultModelPoolID)
	if err != nil {
		t.Fatal(err)
	}
	pool.Forwarding = catalog.ForwardDirect
	if _, err = f.cat.SaveModelPool(f.ctx, f.operator, pool, pool.Version); err != nil {
		t.Fatal(err)
	}
	scenarios := []struct {
		name, state, output, reason string
		charge                      bool
	}{
		{"missing", "completed", `{"choices":[{"message":{"content":"hello world"}}]}`, "estimated_usage", true},
		{"unmeasurable", "completed", `{"vendor_result": "ok"}`, "usage_unavailable", false},
		{"transport", "outcome_unknown", "", "upstream_timeout", false},
	}
	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			f.s.Runtime = testRuntimeFunc(func(_ context.Context, a modelruntime.Attempt, r modelruntime.Request, _ modelruntime.Emit) (modelruntime.Result, error) {
				if !a.Direct {
					t.Fatal("direct forwarding was not selected")
				}
				res := modelruntime.Result{State: tc.state, Output: json.RawMessage(tc.output)}
				if tc.state != "completed" {
					return res, context.DeadlineExceeded
				}
				return res, nil
			})
			out, err := f.s.Execute(f.ctx, f.key.Key, "fallback-"+tc.name, request(t, false), nil)
			if tc.state == "completed" && err != nil {
				t.Fatal(err)
			}
			r := out.Request
			if !terminal(r.Status) || r.Reason != tc.reason || (r.ChargedATG.Sign() > 0) != tc.charge || r.ChargedATG.Cmp(r.EstimateATG) >= 0 {
				t.Fatal(r.Status, r.Reason, r.ChargedATG, r.EstimateATG, err)
			}
			budget, err := f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Now())
			if err != nil || !budget.HeldATG.IsZero() {
				t.Fatal(budget, err)
			}
			grants, err := f.l.CustomerGrants(f.ctx, nil, f.operator, f.customer)
			if err != nil || len(grants) != 1 {
				t.Fatal(err)
			}
			wallet, err := f.l.AccountInTransaction(f.ctx, nil, grants[0].AccountID)
			if err != nil || !wallet.Held.IsZero() {
				t.Fatal(wallet, err)
			}
		})
	}
}
