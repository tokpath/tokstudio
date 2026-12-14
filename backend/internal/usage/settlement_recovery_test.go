package usage

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

var errInterruptedSettlement = errors.New("test settlement interrupted")

// Simulate failure of the final request write without coupling settlement
// to a per-token marketing hook.
func interruptSettlement(t *testing.T, db *gorm.DB) {
	t.Helper()
	var armed atomic.Bool
	armed.Store(true)
	if err := db.Callback().Update().Before("gorm:update").Register("test:interrupt_settlement", func(tx *gorm.DB) {
		if r, ok := tx.Statement.Dest.(*Request); ok && terminal(r.Status) && armed.CompareAndSwap(true, false) {
			tx.AddError(errInterruptedSettlement)
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresStreamSettlementRecoversTimelyUpstreamUsage(t *testing.T) {
	for _, sample := range []struct {
		name, frame string
		disconnect  bool
		late        bool
		wantCharge  bool
	}{
		{name: "delivered output", frame: `{"choices":[{"delta":{"content":"answer"}}]}`, wantCharge: true},
		{name: "delivery failed", frame: `{"choices":[{"delta":{"content":"answer"}}]}`, disconnect: true, wantCharge: true},
		{name: "metadata only", frame: `{"choices":[{"delta":{"role":"assistant"}}]}`, wantCharge: true},
		{name: "late usage", frame: `{"choices":[{"delta":{"content":"answer"}}]}`, late: true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			f := setup(t, "100", nil)
			var clock time.Time
			if err := f.db.Raw("SELECT clock_timestamp()").Row().Scan(&clock); err != nil {
				t.Fatal(err)
			}
			f.s.now = func() time.Time { return clock }
			interruptSettlement(t, f.db)
			tries := 0
			f.s.Runtime = testRuntimeFunc(func(ctx context.Context, _ modelruntime.Attempt, _ modelruntime.Request, emit modelruntime.Emit) (modelruntime.Result, error) {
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
	f.s.Runtime = testRuntimeFunc(func(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error) {
		return modelruntime.Result{State: "failed", ProviderStatus: 429}, &modelruntime.UpstreamFailure{Status: 429}
	})
	out, err := f.s.Execute(f.ctx, f.key.Key, "all-routes-refused", request(t, false), nil)
	var failure *modelruntime.UpstreamFailure
	if !errors.As(err, &failure) || out.Request.Status != "failed" || out.Request.Reason != "rate_limited" {
		t.Fatalf("definite refusal was kept pending: %s %s %v", out.Request.Status, out.Request.Reason, err)
	}
	budget, err := f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Time{})
	if err != nil || !budget.HeldATG.IsZero() || !budget.SpentATG.IsZero() {
		t.Fatalf("rejection retained a budget hold: %+v %v", budget, err)
	}
}

func TestPostgresProviderFailureSettlesOnlyVerifiedUsage(t *testing.T) {
	for _, sample := range []struct {
		name, wantStatus string
		stream, image    bool
		async            bool
		video            bool
		providerError    bool
		metered          modelruntime.Usage
	}{
		{name: "sync chat", wantStatus: "failed", providerError: true},
		{name: "stream after output", wantStatus: "failed", providerError: true, stream: true},
		{name: "sync image", wantStatus: "failed", providerError: true, image: true},
		{name: "async image", wantStatus: "failed", providerError: true, image: true, async: true},
		{name: "video submission", wantStatus: "failed", providerError: true, video: true},
		{name: "metered stream interruption", wantStatus: "failed", providerError: true, stream: true, metered: measured("12", "5")},
		{name: "partially metered interruption", wantStatus: "failed", providerError: true, stream: true, metered: modelruntime.Usage{
			Measurements: []modelruntime.Measurement{{Component: "input", Unit: "token", Quantity: "12"}},
		}},
		{name: "connection loss after output", wantStatus: "failed", stream: true},
	} {
		t.Run(sample.name, func(t *testing.T) {
			var f fixture
			var input modelruntime.Request
			switch {
			case sample.image:
				f = setup(t, "10", nil, modelruntime.DefaultBilling(modelruntime.Image).Capability(modelruntime.Image, false))
				f.s.ResultStore = imageTestStore{}
				input = imageForTest(t, false)
			case sample.video:
				f = setup(t, "10", nil, modelruntime.DefaultBilling(modelruntime.Video).Capability(modelruntime.Video, false))
				input = videoForFailureTest(t)
			default:
				f = setup(t, "10", nil)
				input = request(t, sample.stream)
			}
			calls := 0
			f.s.Runtime = testRuntimeFunc(func(ctx context.Context, _ modelruntime.Attempt, _ modelruntime.Request, emit modelruntime.Emit) (modelruntime.Result, error) {
				calls++
				if sample.stream {
					if err := emit(ctx, modelruntime.Event{Data: json.RawMessage(`{"choices":[{"delta":{"content":"partial answer"}}]}`)}); err != nil {
						t.Fatal(err)
					}
				}
				return modelruntime.Result{State: "outcome_unknown", ProviderError: sample.providerError, ProviderStatus: 502, Usage: sample.metered}, &modelruntime.UpstreamFailure{Status: 502}
			})
			var result Request
			if sample.async {
				accepted, err := f.s.SubmitImage(f.ctx, f.key.Key, "supplier-error", input)
				if err != nil {
					t.Fatal(err)
				}
				// Running the same queued work twice can only claim the original.
				for range 2 {
					if err = f.s.RunImageTask(f.ctx, accepted); err != nil {
						t.Fatal(err)
					}
				}
				result, err = f.s.GetRequest(f.ctx, f.customer, accepted.ID)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				emit := func(context.Context, modelruntime.Event) error { return nil }
				execution, err := f.s.Execute(f.ctx, f.key.Key, "supplier-error", input, emit)
				var upstream *modelruntime.UpstreamFailure
				if !errors.As(err, &upstream) || upstream.Status != 502 {
					t.Fatalf("lost upstream error: %v", err)
				}
				result = execution.Request
				_, _ = f.s.Execute(f.ctx, f.key.Key, "supplier-error", input, emit)
			}
			if result.Status != sample.wantStatus || calls != 1 {
				t.Fatalf("status %q, calls %d", result.Status, calls)
			}
			budget, err := f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Time{})
			if err != nil || !budget.HeldATG.IsZero() {
				t.Fatalf("unexpected remaining reservation: %+v, %v", budget, err)
			}
			var attempt AttemptRecord
			if err = f.db.First(&attempt, "request_id=?", result.ID).Error; err != nil || attempt.CompletedAt == nil {
				t.Fatalf("attempt outcome missing: %v", err)
			}
			if result.Reason == "" {
				t.Fatal("lost upstream error code")
			}
			if !sample.metered.Reliable {
				if result.CompletedAt == nil || !result.CompletedAt.Before(result.UsageDeadline) || !result.ChargedATG.IsZero() {
					t.Fatalf("unmetered provider failure did not close before its deadline: %+v", result)
				}
				late, err := f.s.Settle(f.ctx, nil, result.ID, measured("12", "5"))
				if err != nil || late.Status != "failed" || !late.ChargedATG.IsZero() {
					t.Fatalf("late usage changed a closed request: %+v, %v", late, err)
				}
			} else {
				if budget.SpentATG.String() != "0.017" || result.ChargedATG.String() != "0.017" {
					t.Fatalf("verified partial execution was not charged: %s ATG", result.ChargedATG)
				}
			}
		})
	}
}

func videoForFailureTest(t *testing.T) modelruntime.Request {
	t.Helper()
	input, err := modelruntime.DecodeProtocol("incoming", modelruntime.Video, []byte(`{"model":"public-model","prompt":"a blue dot","seconds":"4","size":"720x1280"}`))
	if err != nil {
		t.Fatal(err)
	}
	return input
}

func TestPostgresVideoLookupFailureKeepsOriginalTaskUntilItFails(t *testing.T) {
	t.Setenv("TOKENHUB_MODEL_MOCK_URL", "https://video-mock.example.test")
	f := setup(t, "10", nil, modelruntime.DefaultBilling(modelruntime.Video).Capability(modelruntime.Video, false))
	const taskID = "original-video-task"
	var submissions, lookups atomic.Int32
	lookupStarted := make(chan struct{}, 2)
	finishLookup := make(chan struct{})
	f.s.Runtime = testRuntimeFunc(func(ctx context.Context, attempt modelruntime.Attempt, input modelruntime.Request, _ modelruntime.Emit) (modelruntime.Result, error) {
		if input.Operation == modelruntime.Video {
			submissions.Add(1)
			return modelruntime.Result{State: "submitted", TaskID: taskID}, nil
		}
		if input.Operation != modelruntime.VideoRetrieve || attempt.TaskID != taskID {
			return modelruntime.Result{}, modelruntime.ErrInvalidRequest
		}
		if lookups.Add(1) == 1 {
			return modelruntime.Result{State: "outcome_unknown", ProviderError: true, ProviderStatus: 503}, &modelruntime.UpstreamFailure{Status: 503}
		}
		lookupStarted <- struct{}{}
		select {
		case <-finishLookup:
		case <-ctx.Done():
			return modelruntime.Result{}, ctx.Err()
		}
		return modelruntime.Result{State: "failed", TaskID: taskID, ProviderError: true, TaskFailed: true}, &modelruntime.UpstreamFailure{}
	})
	started, err := f.s.Execute(f.ctx, f.key.Key, "video-failure", videoForFailureTest(t), nil)
	if err != nil || started.Request.Status != "submitted" {
		t.Fatalf("video was not accepted: %+v, %v", started.Request, err)
	}
	requestID := started.Request.ID
	pending, err := f.s.RefreshAsync(f.ctx, requestID)
	var upstream *modelruntime.UpstreamFailure
	if !errors.As(err, &upstream) || pending.Status != "submitted" {
		t.Fatalf("lookup failure changed task status to %s: %v", pending.Status, err)
	}
	var attempt AttemptRecord
	if err = f.db.First(&attempt, "request_id=?", requestID).Error; err != nil || attempt.State != "submitted" || attempt.TaskID != taskID {
		t.Fatalf("lookup failure changed the original attempt: %+v, %v", attempt, err)
	}
	pendingBudget, err := f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Time{})
	if err != nil || pendingBudget.HeldATG.IsZero() {
		t.Fatalf("active video lost its reservation: %+v, %v", pendingBudget, err)
	}
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	type lookupResult struct {
		request Request
		err     error
	}
	finished := make(chan lookupResult, 2)
	for range 2 {
		go func() {
			request, err := f.s.RefreshAsync(ctx, requestID)
			finished <- lookupResult{request, err}
		}()
	}
	for range 2 {
		select {
		case <-lookupStarted:
		case early := <-finished:
			t.Fatalf("lookup terminated before reading the task: %s, %v", early.request.Status, early.err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	close(finishLookup)
	for range 2 {
		failed := <-finished
		if failed.err != nil || failed.request.Status != "failed" || !failed.request.ChargedATG.IsZero() {
			t.Fatalf("concurrent task failure did not close once: %s, %v", failed.request.Status, failed.err)
		}
	}
	again, err := f.s.RefreshAsync(f.ctx, requestID)
	if err != nil || again.Status != "failed" || !again.ChargedATG.IsZero() || submissions.Load() != 1 || lookups.Load() != 3 {
		t.Fatalf("failed task changed or repeated: %s, %d submissions, %d lookups, %v", again.Status, submissions.Load(), lookups.Load(), err)
	}
	budget, err := f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Time{})
	if err != nil || !budget.HeldATG.IsZero() || !budget.SpentATG.IsZero() {
		t.Fatalf("failed task changed available credits: %+v, %v", budget, err)
	}
}

func TestChargedFailureSurvivesInterruption(t *testing.T) {
	f := setup(t, "100", nil)
	interruptSettlement(t, f.db)
	f.s.Runtime = testRuntimeFunc(func(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error) {
		return modelruntime.Result{State: "failed", ProviderError: true, ProviderStatus: 502, ErrorCode: "upstream_error", Usage: measured("150", "50")}, &modelruntime.UpstreamFailure{Status: 502}
	})
	out, err := f.s.Execute(f.ctx, f.key.Key, "failure-recovery", request(t, false), nil)
	if !errors.Is(err, errInterruptedSettlement) {
		t.Fatal(err)
	}
	for range 2 {
		done, err := f.s.ReconcileSettlement(f.ctx, out.Request.ID)
		if err != nil || done.Status != "failed" || done.Reason != "upstream_error" || done.ChargedATG.String() != "0.2" {
			t.Fatal(done.Status, done.Reason, done.ChargedATG, err)
		}
		budget, err := f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Time{})
		if err != nil || budget.SpentATG.String() != "0.2" || !budget.HeldATG.IsZero() {
			t.Fatal(budget, err)
		}
	}
}
