package usage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPostgresSupplierConnectionDeletionWaitsForRetainedVideo(t *testing.T) {
	t.Setenv("TOKENHUB_MODEL_MOCK_URL", "https://video.fixture.example")
	f := setup(t, "100", nil, modelruntime.DefaultBilling(modelruntime.Video).Capability(modelruntime.Video, false))
	f.s.ResultStore = imageTestStore{}
	f.cat.SupplierDeletionPendingRequests = f.s.SupplierDeletionPendingRequests
	const credential, task = "credential", "original-task"
	f.s.Runtime = subscriptionTestRuntime(func(ctx context.Context, attempt modelruntime.Attempt, input modelruntime.Request, _ modelruntime.Emit) (modelruntime.Result, error) {
		if _, err := f.cat.ResolveCredential(ctx, attempt.UpstreamID, attempt.CredentialID); err != nil {
			return modelruntime.Result{}, err
		}
		switch input.Operation {
		case modelruntime.Video:
			return modelruntime.Result{State: "submitted", TaskID: task}, nil
		case modelruntime.VideoRetrieve:
			return modelruntime.Result{State: "completed", TaskID: task, Output: []byte(`{"status":"completed"}`),
				Usage: modelruntime.Usage{Source: "provider_usage", Reliable: true,
					Measurements: []modelruntime.Measurement{{Component: "output_video_seconds", Unit: "second", Quantity: "4"}}}}, nil
		case modelruntime.VideoDownload:
			return modelruntime.Result{Binary: []byte("video"), ContentType: "video/mp4"}, nil
		default:
			return modelruntime.Result{}, modelruntime.ErrUnsupported
		}
	})
	started, err := f.s.Execute(f.ctx, f.key.Key, "delete-after-retained-video", videoForFailureTest(t), nil)
	if err != nil || started.Request.Status != "submitted" {
		t.Fatalf("submit video: %s %v", started.Request.Status, err)
	}
	assertBlocked := func() string {
		t.Helper()
		preview, err := f.cat.PreviewSupplierConnectionDeletion(f.ctx, f.operator, credential)
		if err != nil || preview.PendingRequestCount != 1 {
			t.Fatalf("expected one video dependency: %+v %v", preview, err)
		}
		if _, err = f.cat.DeleteSupplierConnection(f.ctx, f.operator, credential, preview.ConfirmationToken); !errors.Is(err, catalog.ErrSupplierConnectionInUse) {
			t.Fatalf("deletion could break a video using the credential: %v", err)
		}
		return preview.ConfirmationToken
	}
	assertBlocked()
	completed, err := f.s.RefreshAsync(f.ctx, started.Request.ID)
	if err != nil || completed.Status != "completed" || completed.ChargedATG.String() != "0.04" {
		t.Fatalf("video did not settle: %s %s %v", completed.Status, completed.ChargedATG, err)
	}
	confirmation := assertBlocked()
	if video, err := f.s.DownloadAsync(f.ctx, f.customer, completed.ID); err != nil || string(video.Binary) != "video" {
		t.Fatalf("retained video could not be downloaded: %v", err)
	}
	f.s.now = func() time.Time { return completed.CompletedAt.Add(f.s.ResultRetention + time.Second) }
	if _, err := f.cat.DeleteSupplierConnection(f.ctx, f.operator, credential, confirmation); err != nil {
		t.Fatal(err)
	}
	stored, err := f.s.GetRequest(f.ctx, f.customer, completed.ID)
	if err != nil || stored.Status != "completed" || stored.ChargedATG.String() != "0.04" {
		t.Fatalf("historical bill changed: %s %s %v", stored.Status, stored.ChargedATG, err)
	}
	var bills int64
	if err = f.db.Table("ledger_journals").Where("operator_id=? AND business_key=?", f.operator, "usage:"+completed.ID).Count(&bills).Error; err != nil || bills != 1 {
		t.Fatalf("settlement journal did not remain unchanged: %d %v", bills, err)
	}
}
