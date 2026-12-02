package usage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPostgresVideoRetrievalAddsMissingSupplierReport(t *testing.T) {
	t.Setenv("TOKENHUB_MODEL_MOCK_URL", "https://video.fixture.example")
	capability := modelruntime.Capability{
		Operation: modelruntime.Video, BillableBounds: map[string]string{"seconds": "4"},
		UsageRules: []modelruntime.UsageRule{{Component: "seconds", Unit: "second", Path: "/provider/seconds"}},
	}
	f := setup(t, "100", nil, capability)
	f.s.ResultStore = imageTestStore{}
	acceptedAt := time.Now().UTC().Truncate(time.Microsecond)
	now := acceptedAt
	f.s.now = func() time.Time { return now }
	var polls int
	f.s.Runtime = subscriptionTestRuntime(func(_ context.Context, a modelruntime.Attempt, r modelruntime.Request, _ modelruntime.Emit) (modelruntime.Result, error) {
		if r.Operation == modelruntime.Video {
			return modelruntime.Result{State: "submitted", TaskID: "original-task", Cost: &modelruntime.CostObservation{ReferenceCost: &modelruntime.Money{Amount: "0.25", Currency: "USD"}}}, nil
		}
		if r.Operation != modelruntime.VideoRetrieve || a.TaskID != "original-task" {
			t.Fatalf("unexpected lifecycle operation %s for %s", r.Operation, a.TaskID)
		}
		polls++
		if polls == 1 {
			return modelruntime.Result{State: "not_dispatched"}, modelruntime.ErrUsageUnknown
		}
		return modelruntime.Result{State: "completed", Output: []byte(`{"id":"original-task"}`), Usage: modelruntime.Usage{
			Source: "provider_usage", Reliable: true, Measurements: []modelruntime.Measurement{{Component: "output_video_seconds", Unit: "second", Quantity: "4"}},
		}, Cost: &modelruntime.CostObservation{ReferenceCost: &modelruntime.Money{Amount: "1", Currency: "USD"}, ReportedCost: &modelruntime.Money{Amount: "0", Currency: "USD"}}}, nil
	})
	input, err := modelruntime.DecodeProtocol("incoming", modelruntime.Video, []byte(`{"model":"public-model","prompt":"a blue dot","seconds":"4","size":"720x1280"}`))
	if err != nil {
		t.Fatal(err)
	}
	started, err := f.s.Execute(f.ctx, f.key.Key, "late-supplier-report", input, nil)
	if err != nil || started.Request.Status != "submitted" {
		t.Fatal(started.Request.Status, err)
	}
	now = now.Add(time.Second)
	if _, err := f.s.RefreshAsync(f.ctx, started.Request.ID); !errors.Is(err, modelruntime.ErrUsageUnknown) {
		t.Fatal(err)
	}
	var before AttemptRecord
	if err := f.db.Where("request_id=?", started.Request.ID).Take(&before).Error; err != nil || before.State != "submitted" || before.ReportedCostAmount != nil {
		t.Fatal("local polling failure changed original evidence", before.State, err)
	}
	now = now.Add(time.Second)
	completed, err := f.s.RefreshAsync(f.ctx, started.Request.ID)
	if err != nil || completed.Status != "completed" || completed.ChargedATG.String() != "0.04" {
		t.Fatal("original video did not settle", completed.Status, completed.ChargedATG, err)
	}
	if _, err = f.s.RefreshAsync(f.ctx, started.Request.ID); err != nil || polls != 2 {
		t.Fatal("recovery polled the completed result again", polls, err)
	}
	var after AttemptRecord
	if err = f.db.Where("request_id=?", started.Request.ID).Take(&after).Error; err != nil ||
		after.ReferenceCostAmount == nil || *after.ReferenceCostAmount != "0.25" || after.ReferenceCostRecordedAt == nil || !after.ReferenceCostRecordedAt.Equal(acceptedAt) ||
		after.ReportedCostAmount == nil || *after.ReportedCostAmount != "0" || after.ReportedCostRecordedAt == nil || !after.ReportedCostRecordedAt.Equal(now) {
		t.Fatal("source amount or observation period lost", after, err)
	}
	prior, err := f.s.FinancialFacts(f.ctx, nil, f.operator, acceptedAt, now)
	if err != nil || len(prior.SupplierCosts) != 1 || prior.SupplierCosts[0].ReferenceCount != 1 || prior.SupplierCosts[0].ReportedCount != 0 {
		t.Fatal("late report counted in the earlier reference period", prior.SupplierCosts, err)
	}
	later, err := f.s.FinancialFacts(f.ctx, nil, f.operator, now, now.Add(time.Second))
	if err != nil || len(later.SupplierCosts) != 1 || later.SupplierCosts[0].ReferenceCount != 0 || later.SupplierCosts[0].ReportedCount != 1 || !later.SupplierCosts[0].ReportedCost.IsZero() {
		t.Fatal("recorded zero not counted in its own report period", later.SupplierCosts, err)
	}
}
