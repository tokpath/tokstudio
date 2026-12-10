package portal

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
	"github.com/tokpath/tokstudio/backend/internal/platform/objectstore"
	"gorm.io/gorm"
)

func TestPostgresModelDiagnosticCaptureLookupAndExpiry(t *testing.T) {
	ctx := t.Context()
	gdb := dbtest.New(t)
	if err := db.Apply(gdb, AllMigrations()); err != nil {
		t.Fatal(err)
	}
	blobs := &invoiceWorkspaceBlobs{data: map[string][]byte{}}
	now := time.Now().UTC()
	record := modelDiagnostic{ID: uuid.NewString(), HTTPRequestID: uuid.NewString(), Method: "POST",
		Route: "/v1/chat/completions", Phase: "received", CreatedAt: now}
	body := []byte(`{"messages":[{"role":"user","content":"fixture"}],"tools":[],"required":[]}`)
	if err := writeModelDiagnostic(ctx, gdb, blobs, record, body); err != nil {
		t.Fatal(err)
	}
	key := diagnosticObjectKey(record.ID)
	if objectstore.DurableKey(key) || !bytes.HasPrefix(blobs.data[key], []byte{0x1f, 0x8b}) {
		t.Fatal("expected temporary gzip object")
	}
	record.Status, record.Phase, record.UsageRequestID = 409, "not_dispatched", uuid.NewString()
	if err := writeModelDiagnostic(ctx, gdb, blobs, record, nil); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, ref := range []string{record.ID, record.HTTPRequestID, record.UsageRequestID} {
		out.Reset()
		if err := ReadModelDiagnostic(ctx, gdb, blobs, ref, &out); err != nil {
			t.Fatal(err)
		}
		var view struct {
			Payload json.RawMessage
			Status  int
		}
		if err := json.Unmarshal(out.Bytes(), &view); err != nil || view.Status != 409 || !bytes.Equal(view.Payload, body) {
			t.Fatalf("unexpected diagnostic view: %s", out.Bytes())
		}
	}
	if err := gdb.Exec("UPDATE portal_model_request_diagnostics SET created_at=? WHERE id=?", now.Add(-modelDiagnosticRetention-time.Minute), record.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := ReadModelDiagnostic(ctx, gdb, blobs, record.ID, &out); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("expired payload still readable: %v", err)
	}
	n, err := purgeModelDiagnostics(ctx, gdb, blobs, now, 10)
	if err != nil || n != 1 || len(blobs.data) != 0 {
		t.Fatalf("purge: %d, %v, objects %d", n, err, len(blobs.data))
	}
}
