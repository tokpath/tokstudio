package modelpricing

import (
	"context"
	"fmt"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"
)

func openReferenceTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := dbtest.New(t)
	_, files := Migrations()
	entries, err := fs.ReadDir(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		raw, err := fs.ReadFile(files, entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(string(raw)).Error; err != nil {
			t.Fatal(entry.Name(), err)
		}
	}
	return db
}

func TestPostgresSheetSyncPinsAcceptedPricesAndRetainsGoodSheet(t *testing.T) {
	db := openReferenceTestDB(t)
	var e error
	var requests atomic.Int64
	var fail atomic.Bool
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if fail.Load() {
			w.WriteHeader(503)
			return
		}
		fmt.Fprint(w, `{"gpt-test":{"provider":"openai","mode":"chat","input_cost_per_token":0.001,"output_cost_per_token":0.002},"metadata":{"provider":"openai","mode":"chat"}}`)
	}))
	defer feed.Close()
	s := Service{DB: db, AllowTestLoopback: true, TestSourceURL: feed.URL}
	ctx := context.Background()
	if e = s.RunSync(ctx); e != nil {
		t.Fatal(e)
	}
	cfg, e := s.Settings(ctx)
	if e != nil || cfg.LastSuccessAt == nil || cfg.LastError != "" || cfg.SheetVersion == "" {
		t.Fatal(cfg, e)
	}
	assertProjectionRequestedOnce := func() {
		t.Helper()
		directory, err := s.DirectorySettings(ctx)
		if err != nil || directory.PriceProjectionRequestedVersion != 1 || directory.PriceProjectionCompletedVersion != 0 {
			t.Fatal("expected the updated sheet to queue one durable official price projection", directory, err)
		}
	}
	assertProjectionRequestedOnce()
	rows, e := s.Rows(ctx, "")
	if e != nil || len(rows) != 1 {
		t.Fatal(rows, e)
	}
	var originalVersion string
	if e = db.Raw("SELECT xmin::text FROM model_pricing_rows").Row().Scan(&originalVersion); e != nil {
		t.Fatal(e)
	}
	pinned, e := s.Snapshot(ctx, "openai", "gpt-test", time.Now())
	if e != nil {
		t.Fatal(e)
	}
	if e = s.RunSync(ctx); e != nil || requests.Load() != 1 {
		t.Fatal("scheduler refetched immediately", requests.Load(), e)
	}
	fail.Store(true)
	_ = s.RequestSync(ctx)
	if e = s.RunSync(ctx); e != nil {
		t.Fatal(e)
	}
	broken, _ := s.Settings(ctx)
	if broken.LastError == "" || broken.SheetVersion != cfg.SheetVersion || broken.LastSuccessAt == nil {
		t.Fatal("failed feed erased last good sheet", broken)
	}
	assertProjectionRequestedOnce()
	rows, _ = s.Rows(ctx, "")
	if len(rows) != 1 {
		t.Fatal("failed sync erased cache")
	}
	if len(pinned) == 0 {
		t.Fatal("accepted quote did not pin cost basis")
	}

	if e = s.RunSync(ctx); e != nil || requests.Load() != 2 {
		t.Fatal("failed sync retried without backoff", requests.Load(), e)
	}
	if e = db.Model(&Settings{}).Where("id='platform'").Update("last_attempt_at", time.Now().Add(-6*time.Minute)).Error; e != nil {
		t.Fatal(e)
	}
	fail.Store(false)
	if e = s.RunSync(ctx); e != nil || requests.Load() != 3 {
		t.Fatal("automatic retry did not run after backoff", requests.Load(), e)
	}
	var currentVersion string
	if e = db.Raw("SELECT xmin::text FROM model_pricing_rows").Row().Scan(&currentVersion); e != nil || originalVersion != currentVersion {
		t.Fatal("identical sheet rewrote its price rows", originalVersion, currentVersion, e)
	}
	assertProjectionRequestedOnce()
}
func TestPostgresActualCostRegistrationStaysSimpleAndScoped(t *testing.T) {
	db := dbtest.New(t)
	_, ledgerFiles := ledger.Migrations()
	entries, _ := fs.ReadDir(ledgerFiles, ".")
	for _, entry := range entries {
		raw, _ := fs.ReadFile(ledgerFiles, entry.Name())
		if err := db.Exec(string(raw)).Error; err != nil {
			t.Fatal(err)
		}
	}
	files, _ := fs.ReadDir(migrations, "migrate")
	for _, file := range files {
		raw, _ := migrations.ReadFile("migrate/" + file.Name())
		if e := db.Exec(string(raw)).Error; e != nil {
			t.Fatal(e)
		}
	}
	if e := db.Exec(catalog.CommerceSchema()).Error; e != nil {
		t.Fatal(e)
	}
	cat := catalog.CommerceCatalog{DB: db, PlatformOperatorID: "platform", EncryptionKey: "test-encryption-key"}
	if _, e := cat.SaveCredential(context.Background(), "platform", "key", "provider", "Test supplier", "secret", true, 0); e != nil {
		t.Fatal(e)
	}
	if e := db.Exec(`INSERT INTO tokenhub_supplier_models(id,provider_id,definition,version)
		VALUES('model','provider','{"credential_id":"key","provider":"openai"}',1)`).Error; e != nil {
		t.Fatal(e)
	}
	s := Service{DB: db}
	ctx := context.Background()
	beforeRegistration := time.Now().Add(-time.Second)
	row := ActualCost{ID: "record", ProviderID: "provider", SupplierModelID: "model", StartsAt: time.Now().Add(-time.Hour), EndsAt: time.Now(), Currency: "CNY", Amount: ledger.MustDecimal("92"), Note: "monthly bill", CreatedAt: time.Now().Add(-30 * 24 * time.Hour)}
	if e := s.SaveActual(ctx, row, 0); e != nil {
		t.Fatal(e)
	}
	records, e := s.Actuals(ctx, "")
	if e != nil || len(records) != 1 || records[0].Amount.String() != "92" || records[0].Currency != "CNY" || records[0].CreatedAt.Before(beforeRegistration) {
		t.Fatal(records, e)
	}
	row.Amount = ledger.MustDecimal("91.5")
	if e = s.SaveActual(ctx, row, 1); e != nil {
		t.Fatal(e)
	}
	if e = s.SaveActual(ctx, row, 1); e != ErrVersion {
		t.Fatal("stale edit accepted", e)
	}
	row.ProviderID = "other"
	if e = s.SaveActual(ctx, row, 2); e != ErrInput {
		t.Fatal("cross-supplier model accepted", e)
	}
	preview, e := cat.PreviewSupplierConnectionDeletion(ctx, "platform", "key")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = cat.DeleteSupplierConnection(ctx, "platform", "key", preview.ConfirmationToken); e != nil {
		t.Fatal(e)
	}
	row.ProviderID, row.Amount = "provider", ledger.MustDecimal("93")
	if e = s.SaveActual(ctx, row, 2); e != nil {
		t.Fatal("could not correct the original supplier bill", e)
	}
	updated, e := s.Actuals(ctx, row.ID)
	if e != nil || len(updated) != 1 || updated[0].ProviderID != row.ProviderID || updated[0].SupplierModelID != row.SupplierModelID ||
		updated[0].Version != 3 || updated[0].Amount.String() != "93" || !updated[0].CreatedAt.Equal(records[0].CreatedAt) {
		t.Fatal("supplier bill correction changed the original attribution or registration time", updated, e)
	}
	row.SupplierModelID = ""
	if e = s.SaveActual(ctx, row, 3); e != ErrInput {
		t.Fatal("reassignment to the deleted supplier was accepted", e)
	}
	row.ID, row.SupplierModelID = "new-record", "model"
	if e = s.SaveActual(ctx, row, 0); e != ErrInput {
		t.Fatal("new registration for the deleted supplier was accepted", e)
	}
}
