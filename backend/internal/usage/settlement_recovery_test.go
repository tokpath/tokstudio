package usage

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

var errInterruptedSettlement = errors.New("test settlement interrupted")

type interruptedSettlementObserver struct {
	observer
	nextError error
}

func (o *interruptedSettlementObserver) LockBusiness(context.Context, *gorm.DB, string) error {
	err := o.nextError
	o.nextError = nil
	return err
}

func TestPostgresStreamSettlementRecoversOnlyTimelyDeliveredContent(t *testing.T) {
	for _, sample := range []struct {
		name, frame string
		disconnect  bool
		late        bool
		wantCharge  bool
	}{
		{name: "delivered output", frame: `{"choices":[{"delta":{"content":"answer"}}]}`, wantCharge: true},
		{name: "delivery failed", frame: `{"choices":[{"delta":{"content":"answer"}}]}`, disconnect: true},
		{name: "metadata only", frame: `{"choices":[{"delta":{"role":"assistant"}}]}`},
		{name: "late usage", frame: `{"choices":[{"delta":{"content":"answer"}}]}`, late: true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			f := setup(t, "100", nil)
			var clock time.Time
			if err := f.db.Raw("SELECT clock_timestamp()").Row().Scan(&clock); err != nil {
				t.Fatal(err)
			}
			f.s.now = func() time.Time { return clock }
			f.s.GrantObserver = &interruptedSettlementObserver{nextError: errInterruptedSettlement}
			tries := 0
			f.s.Runtime = subscriptionTestRuntime(func(ctx context.Context, _ modelruntime.Attempt, _ modelruntime.Request, emit modelruntime.Emit) (modelruntime.Result, error) {
				tries++
				if e := emit(ctx, modelruntime.Event{Data: json.RawMessage(sample.frame)}); e != nil {
					t.Fatal(e)
				}
				if sample.late {
					clock = clock.Add(f.s.UsageTimeout + time.Second)
				}
				return modelruntime.Result{State: "completed", Usage: measured("12", "5")}, nil
			})
			input := request(t, true)
			out, err := f.s.Execute(f.ctx, f.key.Key, "stream-recovery", input, func(context.Context, modelruntime.Event) error {
				if sample.disconnect {
					return ErrClientDisconnected
				}
				return nil
			})
			if !errors.Is(err, errInterruptedSettlement) {
				t.Fatalf("expected interruption before settlement: %+v %v", out, err)
			}
			var accepted Request
			if e := f.db.First(&accepted, requestByBusinessKey, f.key.Key.ID, SourceAPI, "stream-recovery").Error; e != nil {
				t.Fatal(e)
			}
			if accepted.Status != "executing" || (accepted.SettlementAttemptID != nil) != sample.wantCharge {
				t.Fatalf("wrong saved evidence for %s: status=%s selected=%v", sample.name, accepted.Status, accepted.SettlementAttemptID)
			}
			pending, err := f.s.PendingRequestsPage(f.ctx, "", 10)
			if err != nil || slices.ContainsFunc(pending, func(r Request) bool { return r.ID == accepted.ID }) {
				t.Fatalf("live settlement was discovered before its grace period: %+v %v", pending, err)
			}
			if sample.wantCharge {
				err = f.db.Model(&Request{}).Where("id=? AND accepted_at=?", accepted.ID, accepted.AcceptedAt).
					UpdateColumn("settlement_recover_at", gorm.Expr("statement_timestamp()")).Error
				if err != nil {
					t.Fatal(err)
				}
			}
			pending, err = f.s.PendingRequestsPage(f.ctx, "", 10)
			if err != nil || slices.ContainsFunc(pending, func(r Request) bool { return r.ID == accepted.ID }) != sample.wantCharge {
				t.Fatalf("unexpected pre-deadline discovery: %+v %v", pending, err)
			}
			clock = accepted.UsageDeadline.Add(time.Second)
			done, err := f.s.ResolveTimeout(f.ctx, accepted.ID)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus, wantCharge := "free", "0"
			if sample.wantCharge {
				wantStatus, wantCharge = "completed", "0.017"
			}
			if done.Status != wantStatus || done.ChargedATG.String() != wantCharge {
				t.Fatalf("want %s %s ATG, got %s %s ATG", wantStatus, wantCharge, done.Status, done.ChargedATG)
			}
			again, err := f.s.ReconcileSettlement(f.ctx, accepted.ID)
			if err != nil || tries != 1 || again.ChargedATG.String() != wantCharge {
				t.Fatalf("retry changed original execution or charge: %d, %s, %v", tries, again.ChargedATG, err)
			}
			budget, err := f.s.KeyBudget(f.ctx, nil, f.key.Key, clock)
			if err != nil || !budget.HeldATG.IsZero() || budget.SpentATG.String() != wantCharge {
				t.Fatalf("unexpected key budget after recovery: %+v %v", budget, err)
			}
		})
	}
}

func TestPostgresDefiniteMeteredRejectionReleasesImmediately(t *testing.T) {
	f := setup(t, "100", nil)
	f.s.Runtime = subscriptionTestRuntime(func(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error) {
		return modelruntime.Result{State: "failed", ProviderStatus: 429}, &modelruntime.UpstreamFailure{Status: 429}
	})
	out, err := f.s.Execute(f.ctx, f.key.Key, "all-routes-refused", request(t, false), nil)
	var failure *modelruntime.UpstreamFailure
	if !errors.As(err, &failure) || out.Request.Status != "failed" || out.Request.Reason != "rate_limited" {
		t.Fatalf("definite refusal was kept pending: %s %s %v", out.Request.Status, out.Request.Reason, err)
	}
	budget, err := f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Now())
	if err != nil || !budget.HeldATG.IsZero() || !budget.SpentATG.IsZero() {
		t.Fatalf("rejection retained a budget hold: %+v %v", budget, err)
	}
}
