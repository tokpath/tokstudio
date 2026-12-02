package portal

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/platform/db"
)

func TestPostgresReadinessStampRejectsLedgerChangeAndOlderApplication(t *testing.T) {
	f := setupPortal(t)
	ctx := t.Context()
	now := time.Now().UnixNano()
	f.a.workerHeartbeat.Store(now)
	f.a.workerRenewalHeartbeat.Store(now)
	api, worker := f.a.Router(), f.a.InternalRouter()
	checkProbes := func(wantReady bool) {
		t.Helper()
		for _, route := range []struct {
			name    string
			handler http.Handler
		}{{"api", api}, {"worker", worker}} {
			response := httptest.NewRecorder()
			route.handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
			schemaUnavailable := strings.Contains(response.Body.String(), "schema_not_ready")
			if !wantReady && (response.Code != http.StatusServiceUnavailable || !schemaUnavailable) ||
				wantReady && (schemaUnavailable || f.a.ObjectStore != nil && response.Code != http.StatusOK) {
				t.Fatalf("%s readiness wanted schema ready=%t, got %d %s", route.name, wantReady, response.Code, response.Body)
			}
		}
	}
	checkProbes(true)
	const version = "0103_schema_readiness_stamp"
	var checksum string
	if err := f.a.DB.Raw(`SELECT checksum FROM schema_migrations WHERE module='portal' AND version=?`, version).Row().Scan(&checksum); err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Exec(`UPDATE schema_migrations SET checksum=repeat('0',64) WHERE module='portal' AND version=?`, version).Error; err != nil {
		t.Fatal(err)
	}
	checkProbes(false)
	if err := f.a.ReleaseCheck(ctx); !errors.Is(err, db.ErrMigrationChanged) {
		t.Fatalf("release check did not verify the applied checksum: %v", err)
	}
	if err := f.a.DB.Exec(`UPDATE schema_migrations SET checksum=? WHERE module='portal' AND version=?`, checksum, version).Error; err != nil {
		t.Fatal(err)
	}
	checkProbes(false)
	if err := db.Apply(f.a.DB, AllMigrations()); err != nil {
		t.Fatal(err)
	}
	checkProbes(true)

	upgrade := append(AllMigrations(), db.ModuleMigrations{Module: "fixture_upgrade", FS: fstest.MapFS{
		"0001.sql": &fstest.MapFile{Data: []byte("SELECT 1")},
	}})
	if err := db.Apply(f.a.DB, upgrade); err != nil {
		t.Fatal(err)
	}
	checkProbes(false)
	if err := db.Readiness(ctx, f.a.DB, AllMigrations()); !errors.Is(err, db.ErrMigrationChanged) {
		t.Fatalf("older app startup accepted the upgraded ledger: %v", err)
	}
	fingerprint, err := db.MigrationFingerprint(upgrade)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ReadinessStamp(ctx, f.a.DB, fingerprint); err != nil {
		t.Fatalf("the upgraded application fingerprint never became ready: %v", err)
	}
}
