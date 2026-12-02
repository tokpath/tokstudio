package usage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/platform/objectstore"
	"github.com/tokpath/tokstudio/backend/internal/subscriptionauth"
)

type imageTestStore map[string][]byte

func (s imageTestStore) Put(_ context.Context, key string, data []byte, _ string, _ time.Time) error {
	s[key] = append([]byte(nil), data...)
	return nil
}

type retryImageStore struct {
	imageTestStore
	failures int
	writes   int
}

func (s *retryImageStore) Put(ctx context.Context, key string, data []byte, contentType string, expiresAt time.Time) error {
	s.writes++
	if s.writes <= s.failures {
		return objectstore.ErrUnavailable
	}
	return s.imageTestStore.Put(ctx, key, data, contentType, expiresAt)
}

type pausedImageStore struct {
	imageTestStore
	started chan struct{}
	proceed chan struct{}
}

func (s *pausedImageStore) Put(ctx context.Context, key string, data []byte, contentType string, expiresAt time.Time) error {
	close(s.started)
	select {
	case <-s.proceed:
		return s.imageTestStore.Put(ctx, key, data, contentType, expiresAt)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s imageTestStore) Get(_ context.Context, key string) ([]byte, error) {
	if body, ok := s[key]; ok {
		return append([]byte(nil), body...), nil
	}
	return nil, objectstore.ErrUnavailable
}

func (s imageTestStore) Delete(_ context.Context, key string) error {
	delete(s, key)
	return nil
}

func imageForTest(t *testing.T, stream bool) modelruntime.Request {
	t.Helper()
	data := `{"model":"public-model","prompt":"test image prompt","n":2}`
	if stream {
		data = `{"model":"public-model","prompt":"test image prompt","n":2,"stream":true}`
	}
	r, err := modelruntime.DecodeProtocol("incoming", modelruntime.Image, []byte(data))
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func imageResultForTest() modelruntime.Result {
	return modelruntime.Result{
		State: "completed", Output: json.RawMessage(`{"data":[{"b64_json":"aW1hZ2U="},{"b64_json":"c2Vjb25k"}]}`),
		Usage: modelruntime.Usage{Source: "normalized_quantities", Reliable: true, Measurements: []modelruntime.Measurement{
			{Component: "output_image_images", Unit: "image", Quantity: "2"},
		}},
	}
}

func TestAsyncImageWorkerSettlesWithoutCustomerPolling(t *testing.T) {
	f := setup(t, "10", nil, modelruntime.DefaultBilling(modelruntime.Image).Capability(modelruntime.Image, false))
	store := imageTestStore{}
	f.s.ResultStore = store
	calls := 0
	f.s.Runtime = subscriptionTestRuntime(func(_ context.Context, attempt modelruntime.Attempt, input modelruntime.Request, _ modelruntime.Emit) (modelruntime.Result, error) {
		calls++
		if !input.Async || input.ID != attempt.RequestID || !strings.Contains(string(input.Input), "test image prompt") {
			t.Fatal("worker did not use the persisted request")
		}
		return imageResultForTest(), nil
	})
	input := imageForTest(t, false)
	accepted, err := f.s.SubmitImage(f.ctx, f.key.Key, "stable-image-key", input)
	if err != nil || accepted.Status != "accepted" || accepted.DeliveredAt == nil || accepted.AsyncInput == "" ||
		strings.Contains(accepted.AsyncInput, "test image prompt") || calls != 0 || !accepted.ChargedATG.IsZero() {
		t.Fatalf("image was not durably accepted before dispatch: %s %v", accepted.Status, err)
	}
	again, err := f.s.SubmitImage(f.ctx, f.key.Key, "stable-image-key", input)
	if err != nil || again.ID != accepted.ID {
		t.Fatal("idempotent submission changed the task", err)
	}
	if _, err := f.s.Execute(f.ctx, f.key.Key, "stable-image-key", input, nil); !errors.Is(err, ErrConflict) {
		t.Fatal("sync call reused an async task", err)
	}
	pending, err := f.s.PendingRequestsPage(f.ctx, "", 100)
	if err != nil || len(pending) != 1 || pending[0].ID != accepted.ID {
		t.Fatal("worker could not discover the accepted task", err)
	}
	work, err := f.s.GetRequest(f.ctx, pending[0].CustomerID, pending[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.RunImageTask(f.ctx, work); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RunImageTask(f.ctx, work); err != nil {
		t.Fatal(err)
	}
	completed, err := f.s.GetRequest(f.ctx, f.customer, accepted.ID)
	if err != nil || completed.Status != "completed" || completed.ChargedATG.String() != "0.5" ||
		completed.DeliveredAt == nil || !completed.DeliveredAt.Equal(*accepted.DeliveredAt) || calls != 1 {
		t.Fatalf("worker failed to settle the delivered task exactly once: %s %s %v", completed.Status, completed.ChargedATG, err)
	}
	var retainedInput string
	if err := f.db.Model(&Request{}).Select("async_input").Where("id=?", accepted.ID).Row().Scan(&retainedInput); err != nil || retainedInput != "" {
		t.Fatal("worker left the encrypted request input after dispatch", err)
	}
	other := f.key.Key
	other.ID = "different-key"
	if _, err = f.s.RequestForKey(f.ctx, other, accepted.ID); !errors.Is(err, ErrKey) {
		t.Fatal("another key could read a private task", err)
	}
	result, err := f.s.ReadResult(f.ctx, f.customer, accepted.ID)
	if err != nil || string(result.Output) != string(imageResultForTest().Output) {
		t.Fatal("original task did not retain its result", err)
	}
	for _, ciphertext := range store {
		if strings.Contains(string(ciphertext), "aW1hZ2U=") {
			t.Fatal("private object stored plaintext media")
		}
	}
	f.s.now = func() time.Time { return time.Now().Add(f.s.ResultRetention + time.Hour) }
	if _, err = f.s.ReadResult(f.ctx, f.customer, accepted.ID); !errors.Is(err, ErrResultUnavailable) {
		t.Fatal("expired image was still retrievable", err)
	}
}

func TestPostgresAsyncImageChargesOnlyRecoverableOriginalResult(t *testing.T) {
	for _, sample := range []struct {
		name           string
		invalidResult  bool
		storageFailure int
		wantStatus     string
		wantCharge     string
	}{
		{"temporary storage failure", false, 1, "completed", "0.5"},
		{"unusable upstream result", true, 0, "free", "0"},
		{"storage down through deadline", false, 100, "free", "0"},
	} {
		t.Run(sample.name, func(t *testing.T) {
			f := setup(t, "10", nil, modelruntime.DefaultBilling(modelruntime.Image).Capability(modelruntime.Image, false))
			store := &retryImageStore{imageTestStore: imageTestStore{}, failures: sample.storageFailure}
			f.s.ResultStore = store
			if sample.storageFailure > 1 {
				f.s.UsageTimeout = time.Second
			}
			calls := 0
			f.s.Runtime = subscriptionTestRuntime(func(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error) {
				calls++
				result := imageResultForTest()
				result.Cost = &modelruntime.CostObservation{ReportedCost: &modelruntime.Money{Currency: "USD", Amount: "0.15"}}
				if sample.invalidResult {
					result.Output = nil
					return result, modelruntime.ErrUsageUnknown
				}
				return result, nil
			})
			r, err := f.s.SubmitImage(f.ctx, f.key.Key, "verify-deliverable", imageForTest(t, false))
			if err != nil {
				t.Fatal(err)
			}
			if err = f.s.RunImageTask(f.ctx, r); err != nil {
				t.Fatal(err)
			}
			done, err := f.s.GetRequest(f.ctx, f.customer, r.ID)
			if err != nil || calls != 1 || done.Status != sample.wantStatus || done.ChargedATG.String() != sample.wantCharge {
				t.Fatalf("unexpected terminal image request: calls=%d status=%s charge=%s err=%v", calls, done.Status, done.ChargedATG, err)
			}
			result, readErr := f.s.ReadResult(f.ctx, f.customer, r.ID)
			if sample.wantStatus == "completed" {
				if readErr != nil || len(result.Output) == 0 || store.writes != 2 {
					t.Fatalf("original image did not recover after storage retry: writes=%d err=%v", store.writes, readErr)
				}
			} else if !errors.Is(readErr, ErrResultUnavailable) || done.Reason != resultUnavailableReason {
				t.Fatalf("missing image was not closed as unavailable: %s %v", done.Reason, readErr)
			}
			var attempt AttemptRecord
			if err = f.db.Take(&attempt, "request_id=? AND request_accepted_at=?", r.ID, r.AcceptedAt).Error; err != nil || attempt.ReportedCostAmount == nil || *attempt.ReportedCostAmount != "0.15" {
				t.Fatalf("supplier cost was not retained: %+v %v", attempt.ReportedCostAmount, err)
			}
			if err = f.s.RunImageTask(f.ctx, r); err != nil || calls != 1 {
				t.Fatalf("original image was generated again: %d %v", calls, err)
			}
		})
	}
}

func TestPostgresAsyncImageRecoveryDoesNotReleaseActiveStorage(t *testing.T) {
	f := setup(t, "10", nil, modelruntime.DefaultBilling(modelruntime.Image).Capability(modelruntime.Image, false))
	store := &pausedImageStore{imageTestStore: imageTestStore{}, started: make(chan struct{}), proceed: make(chan struct{})}
	f.s.ResultStore = store
	f.s.Runtime = subscriptionTestRuntime(func(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error) {
		return imageResultForTest(), nil
	})
	r, err := f.s.SubmitImage(f.ctx, f.key.Key, "store-in-flight", imageForTest(t, false))
	if err != nil {
		t.Fatal(err)
	}
	worker := make(chan error, 1)
	go func() { worker <- f.s.RunImageTask(f.ctx, r) }()
	defer func() {
		if store.proceed != nil {
			close(store.proceed)
			<-worker
		}
	}()
	select {
	case <-store.started:
	case <-time.After(5 * time.Second):
		t.Fatal("image storage did not start")
	}
	if _, err = f.s.ReconcileSettlement(f.ctx, r.ID); !errors.Is(err, ErrInProgress) {
		t.Fatalf("competing recovery did not wait for the active original upload: %v", err)
	}
	fresh, err := f.s.GetRequest(f.ctx, f.customer, r.ID)
	if err != nil || fresh.Status != "executing" || fresh.SettlementAttemptID == nil {
		t.Fatalf("active recovery changed the pending request: %+v %v", fresh, err)
	}
	close(store.proceed)
	if err = <-worker; err != nil {
		store.proceed = nil
		t.Fatal(err)
	}
	store.proceed = nil
	fresh, err = f.s.GetRequest(f.ctx, f.customer, r.ID)
	if err != nil || fresh.Status != "completed" || fresh.ChargedATG.String() != "0.5" {
		t.Fatalf("original request missed settlement after upload: %+v %v", fresh, err)
	}
}

func TestPostgresAsyncImageRecoversOriginalObjectAfterMissingStorageAck(t *testing.T) {
	f := setup(t, "10", nil, modelruntime.DefaultBilling(modelruntime.Image).Capability(modelruntime.Image, false))
	f.s.ResultStore = imageTestStore{}
	f.s.GrantObserver = &interruptedSettlementObserver{nextError: errInterruptedSettlement}
	var generations int
	f.s.Runtime = subscriptionTestRuntime(func(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error) {
		generations++
		return imageResultForTest(), nil
	})
	r, err := f.s.SubmitImage(f.ctx, f.key.Key, "original-object-recovery", imageForTest(t, false))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.s.RunImageTask(f.ctx, r); !errors.Is(err, errInterruptedSettlement) {
		t.Fatalf("expected an interrupted settlement: %v", err)
	}
	// Leave the original encrypted bytes in the private store, as if its
	// successful write never received a durable ready acknowledgement.
	if err = f.db.Model(&resultRow{}).Where("request_id=?", r.ID).Update("state", "pending").Error; err != nil {
		t.Fatal(err)
	}
	r, err = f.s.GetRequest(f.ctx, f.customer, r.ID)
	if err != nil || r.Status != "executing" || r.SettlementAttemptID == nil {
		t.Fatalf("lost verified evidence during interruption: %+v %v", r, err)
	}
	if err = f.s.RunImageTask(f.ctx, r); err != nil {
		t.Fatal(err)
	}
	r, err = f.s.GetRequest(f.ctx, f.customer, r.ID)
	if err != nil || r.Status != "completed" || r.ChargedATG.String() != "0.5" || generations != 1 {
		t.Fatalf("unexpected recovery: %s %s ATG, %d generations, error %v", r.Status, r.ChargedATG, generations, err)
	}
	read, err := f.s.ReadResult(f.ctx, f.customer, r.ID)
	if err != nil || string(read.Output) != string(imageResultForTest().Output) {
		t.Fatalf("could not retrieve the original image: %v", err)
	}
}

func TestRetiredSubscriptionImageTasksReleaseOrUseExistingMeteredRoute(t *testing.T) {
	f := setup(t, "10", nil, modelruntime.DefaultBilling(modelruntime.Image).Capability(modelruntime.Image, false))
	f.s.ResultStore = imageTestStore{}
	calls := 0
	f.s.Runtime = subscriptionTestRuntime(func(_ context.Context, a modelruntime.Attempt, _ modelruntime.Request, _ modelruntime.Emit) (modelruntime.Result, error) {
		if a.SubscriptionKind != "" {
			t.Fatal("worker dispatched to a retired subscription route")
		}
		calls++
		return imageResultForTest(), nil
	})
	input := imageForTest(t, false)
	sole, err := f.s.SubmitImage(f.ctx, f.key.Key, "old-subscription-image", input)
	if err != nil {
		t.Fatal(err)
	}
	mixed, err := f.s.SubmitImage(f.ctx, f.key.Key, "existing-metered-fallback", input)
	if err != nil {
		t.Fatal(err)
	}
	var candidates []catalog.UpstreamModel
	if err = json.Unmarshal(mixed.Candidates, &candidates); err != nil || len(candidates) != 1 {
		t.Fatal("expected one metered fixture route", err)
	}
	retired := candidates[0]
	retired.ID, retired.SubscriptionKind = "retired-subscription-route", subscriptionauth.Grok
	for _, sample := range []struct {
		id     string
		routes []catalog.UpstreamModel
	}{{sole.ID, []catalog.UpstreamModel{retired}}, {mixed.ID, []catalog.UpstreamModel{retired, candidates[0]}}} {
		definition, err := json.Marshal(sample.routes)
		if err != nil {
			t.Fatal(err)
		}
		if err = f.db.Model(&Request{}).Where("id=?", sample.id).Update("candidates", string(definition)).Error; err != nil {
			t.Fatal(err)
		}
	}
	migration, err := migrations.ReadFile("migrate/0014_retire_subscription_media_tasks.sql")
	if err != nil {
		t.Fatal(err)
	}
	if err = f.db.Exec(string(migration)).Error; err != nil {
		t.Fatal(err)
	}
	for _, sample := range []struct {
		id, status, charge string
	}{{sole.ID, "free", "0"}, {mixed.ID, "completed", "0.5"}} {
		request, err := f.s.GetRequest(f.ctx, f.customer, sample.id)
		if err != nil {
			t.Fatal(err)
		}
		if err = f.s.RunImageTask(f.ctx, request); err != nil {
			t.Fatal(err)
		}
		request, err = f.s.GetRequest(f.ctx, f.customer, request.ID)
		if err != nil || request.Status != sample.status || request.ChargedATG.String() != sample.charge || request.AsyncInput != "" {
			t.Fatalf("unexpected migrated task %s: %s, %s, %v", sample.id, request.Status, request.ChargedATG, err)
		}
	}
	if calls != 1 {
		t.Fatalf("metered fallback dispatched %d times", calls)
	}
}

func TestImagePreviewDisconnectKeepsReceiptAndVerifiedSettlement(t *testing.T) {
	f := setup(t, "10", nil, modelruntime.DefaultBilling(modelruntime.Image).Capability(modelruntime.Image, false))
	f.s.ResultStore = imageTestStore{}
	client, disconnect := context.WithCancel(f.ctx)
	defer disconnect()
	var firstDelivery time.Time
	f.s.Runtime = subscriptionTestRuntime(func(upstream context.Context, attempt modelruntime.Attempt, _ modelruntime.Request, emit modelruntime.Emit) (modelruntime.Result, error) {
		for i := 0; i < 3; i++ {
			if err := emit(upstream, modelruntime.Event{Data: json.RawMessage(`{"type":"image_generation.partial_image"}`)}); err != nil {
				return modelruntime.Result{}, err
			}
			if i == 0 {
				row, err := f.s.GetRequest(f.ctx, f.customer, attempt.RequestID)
				if err != nil || row.DeliveredAt == nil || row.Status != "executing" || !row.ChargedATG.IsZero() {
					t.Fatal("first preview did not mark delivery during generation", err)
				}
				firstDelivery = *row.DeliveredAt
			}
		}
		if upstream.Err() != nil {
			t.Fatal("client disconnect canceled the custodian of the result")
		}
		return imageResultForTest(), nil
	})
	out, err := f.s.Execute(client, f.key.Key, "preview-disconnect", imageForTest(t, true), func(_ context.Context, _ modelruntime.Event) error {
		if client.Err() != nil {
			return ErrClientDisconnected
		}
		disconnect()
		return nil
	})
	if err != nil || out.Request.Status != "completed" || out.Request.ChargedATG.String() != "0.5" ||
		out.Request.DeliveredAt == nil || !out.Request.DeliveredAt.Equal(firstDelivery) {
		t.Fatalf("stream lost its original delivery or settlement: %s %v", out.Request.Status, err)
	}
	if _, err = f.s.ReadResult(f.ctx, f.customer, out.Request.ID); err != nil {
		t.Fatal("missing final result after disconnect", err)
	}
}
