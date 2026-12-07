package modelpricing

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestReferenceSyncSchedulesUseIndependentIntervalsAndFailureBackoff(t *testing.T) {
	now := time.Unix(100000, 0)
	reference := Settings{LastSuccessAt: &now, LastAttemptAt: &now, SyncIntervalHours: 3}
	directory := DirectorySettings{LastSuccessAt: &now, LastAttemptAt: &now, SyncIntervalHours: 6}
	if !reference.nextSyncAt().Equal(now.Add(3*time.Hour)) || !directory.nextSyncAt().Equal(now.Add(6*time.Hour)) {
		t.Fatal("feed schedules do not use their own intervals")
	}
	reference.LastError, directory.LastError = "failed", "failed"
	if !reference.nextSyncAt().Equal(now.Add(5*time.Minute)) || !directory.nextSyncAt().Equal(now.Add(5*time.Minute)) {
		t.Fatal("a failed feed did not schedule a retry independently of the regular interval")
	}
	reference.SyncRequested, directory.SyncRequested = true, true
	if !reference.nextSyncAt().IsZero() || !directory.nextSyncAt().IsZero() {
		t.Fatal("manual sync did not override the retry wait")
	}
}

func TestPostgresUnchangedDirectorySchedulesDurablePriceProjection(t *testing.T) {
	db := openReferenceTestDB(t)
	ctx := t.Context()
	var reads atomic.Int64
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reads.Add(1)
		fmt.Fprint(w, directoryFixture)
	}))
	t.Cleanup(feed.Close)
	service := Service{DB: db, AllowTestLoopback: true, TestDirectorySourceURL: feed.URL}
	if err := service.SetDirectorySyncInterval(ctx, 8, 1); err != nil {
		t.Fatal(err)
	}
	settings, err := service.Settings(ctx)
	if err != nil || settings.SyncIntervalHours != 1 || settings.SyncSettingsVersion != 1 {
		t.Fatal("directory frequency changed Bifrost settings", settings, err)
	}
	if err := service.SetDirectorySyncInterval(ctx, 5, 1); !errors.Is(err, ErrVersion) {
		t.Fatal("stale directory frequency update was accepted", err)
	}
	projectionErr := errors.New("recoverable projection failure")
	if err := service.RunDirectoryWork(ctx, func(context.Context) error { return projectionErr }); !errors.Is(err, projectionErr) {
		t.Fatal("projection error was not reported", err)
	}
	before, err := service.DirectorySettings(ctx)
	if err != nil || before.LastSuccessAt == nil || before.PriceProjectionRequestedVersion != 1 ||
		before.PriceProjectionCompletedVersion != 0 || before.PriceProjectionAttemptedAt == nil || before.SyncIntervalHours != 8 {
		t.Fatal("failed projection was not retained", before, err)
	}
	if next, err := service.NextDirectoryWorkAt(ctx); err != nil || !next.Equal(before.PriceProjectionAttemptedAt.Add(5*time.Minute)) {
		t.Fatal("projection retry did not override the next feed read", next, err)
	}
	if err := db.Exec("UPDATE model_directory_settings SET price_projection_attempted_at=now()-interval '6 minutes'").Error; err != nil {
		t.Fatal(err)
	}
	runs := 0
	restarted := Service{DB: db, AllowTestLoopback: true, TestDirectorySourceURL: feed.URL}
	refresh := func(context.Context) error { runs++; return nil }
	if err := restarted.RunDirectoryWork(ctx, refresh); err != nil || runs != 1 || reads.Load() != 1 {
		t.Fatal("restart did not retry the accepted directory independently of the feed", runs, reads.Load(), err)
	}
	if err := restarted.RequestDirectorySync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := restarted.RunDirectoryWork(ctx, refresh); err != nil || runs != 2 || reads.Load() != 2 {
		t.Fatal("successful unchanged directory did not project again", runs, reads.Load(), err)
	}
	after, err := restarted.DirectorySettings(ctx)
	if err != nil || after.Version != before.Version || !after.SnapshotAt.Equal(*before.SnapshotAt) ||
		after.PriceProjectionCompletedVersion != after.PriceProjectionRequestedVersion || after.PriceProjectionAttemptedAt != nil {
		t.Fatal("completed projection changed the snapshot or stayed queued", after, err)
	}
}
