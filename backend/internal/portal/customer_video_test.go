package portal

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

func TestPostgresPlaygroundVideoResultReturnsOriginalBinary(t *testing.T) {
	f := setupPortal(t)
	customer, secret := f.modelTaskClient(t, "video-playground@example.test")
	ctx := t.Context()
	brand, operator := f.a.Installation.BrandID, f.a.Installation.OperatorID
	key, err := f.a.Usage.AuthenticateKey(ctx, brand, secret)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	id, upstream, attemptID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	candidates, err := json.Marshal([]catalog.UpstreamModel{{ID: upstream}})
	if err != nil {
		t.Fatal(err)
	}
	request := usage.Request{ID: id, ModelID: "fixture-video", Operation: modelruntime.Video, Status: "completed", Source: usage.SourcePlayground,
		CustomerID: customer, BrandID: brand, OperatorID: operator, OwnershipVersion: 1, KeyID: key.ID, BusinessKey: uuid.NewString(),
		AcceptedAt: now, CompletedAt: &now, UsageDeadline: now.Add(time.Minute), WindowStart: now,
		Fingerprint: "synthetic-video", PriceSnapshot: json.RawMessage(`{}`), SupplyHolds: json.RawMessage(`[]`), Candidates: candidates}
	if err = f.a.DB.Create(&request).Error; err != nil {
		t.Fatal(err)
	}
	definition, err := json.Marshal(modelruntime.Attempt{ID: attemptID, RequestID: id, UpstreamID: upstream})
	if err != nil {
		t.Fatal(err)
	}
	attempt := usage.AttemptRecord{ID: attemptID, RequestID: id, UpstreamID: upstream, State: "completed", CostStatus: "pending", TaskID: "original-video", Definition: definition, RequestAcceptedAt: &now, StartedAt: now}
	if err = f.a.DB.Create(&attempt).Error; err != nil {
		t.Fatal(err)
	}
	if err = f.a.Usage.StoreResult(ctx, request, modelruntime.Result{Output: json.RawMessage(`{"status":"completed"}`), TaskID: attempt.TaskID}); err != nil {
		t.Fatal(err)
	}
	var downloads atomic.Int64
	f.a.Usage.Runtime = playgroundRuntimeFunc(func(_ context.Context, a modelruntime.Attempt, r modelruntime.Request, _ modelruntime.Emit) (modelruntime.Result, error) {
		downloads.Add(1)
		if a.TaskID != "original-video" || r.Operation != modelruntime.VideoDownload {
			t.Errorf("unexpected original task lifecycle operation: %s %s", a.TaskID, r.Operation)
		}
		return modelruntime.Result{Binary: []byte("synthetic video bytes"), ContentType: "video/mp4"}, nil
	})
	path := "/v1/me/requests/" + id + "/result"
	status, preview, _ := f.call(t, "GET", path+"?view=preview", nil, "")
	mustOK(t, status, preview)
	if preview["media_kind"] != "video" || preview["request_id"] != id || preview["result_url"] != "/api"+path || downloads.Load() != 0 {
		t.Fatalf("video preview did not return the original result link without downloading: %v", preview)
	}
	response, err := f.client.Get(f.server.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	output, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || response.Header.Get("Content-Type") != "video/mp4" || string(output) != "synthetic video bytes" || downloads.Load() != 1 {
		t.Fatalf("workspace returned no playable data: status=%d type=%s error=%v", response.StatusCode, response.Header.Get("Content-Type"), err)
	}
}
