package usage

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
	"gorm.io/gorm"
)

func TestPostgresPlaygroundRequestSourceMigration(t *testing.T) {
	const sourceMigration = "0015_request_source.sql"
	gdb := dbtest.New(t)
	ledgerModule, ledgerFiles := ledger.Migrations()
	usageModule, usageFiles := Migrations()
	legacyFiles := fstest.MapFS{}
	entries, err := fs.ReadDir(usageFiles, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() >= sourceMigration {
			break
		}
		data, err := fs.ReadFile(usageFiles, entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		legacyFiles[entry.Name()] = &fstest.MapFile{Data: data}
	}
	modules := []db.ModuleMigrations{{Module: ledgerModule, FS: ledgerFiles}, {Module: usageModule, FS: legacyFiles}}
	if err := db.Apply(gdb, modules); err != nil {
		t.Fatal(err)
	}

	customer, brand, operator, clientKey := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	apiKey, webKey, apiRequest, webRequest := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, sample := range []struct{ key, kind, request string }{{apiKey, "api", apiRequest}, {webKey, "playground", webRequest}} {
		if err := gdb.Exec(`INSERT INTO usage_keys(id,customer_id,brand_id,name,kind,prefix,token_hash,status,period,timezone,version,created_at,updated_at)
			VALUES (?,?,?,'Legacy key',?,?,?,'disabled','lifetime','UTC',1,now(),now())`, sample.key, customer, brand, sample.kind, sample.kind, sample.key).Error; err != nil {
			t.Fatal(err)
		}
		if err := gdb.Exec(`INSERT INTO usage_requests(id,customer_id,operator_id,brand_id,ownership_version,key_id,business_key,fingerprint,model_id,operation,streaming,status,accepted_at,usage_deadline,window_start,estimate_atg,actual_atg,charged_atg,supply_holds,price_snapshot,candidates,completed_at)
			VALUES (?,?,?,?,1,?,?,'legacy fingerprint','model','chat',false,'completed',now(),now(),now(),1,1,1,'[]','{}','[]',now())`, sample.request, customer, operator, brand, sample.key, clientKey).Error; err != nil {
			t.Fatal(err)
		}
	}
	modules[1].FS = usageFiles
	module, org := organization.Migrations()
	modules = append(modules, db.ModuleMigrations{Module: module, FS: org})
	if err := gdb.Exec(catalog.CommerceSchema()).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Apply(gdb, modules); err != nil {
		t.Fatal(err)
	}
	service := New(gdb, Dependencies{})
	for id, source := range map[string]RequestSource{apiRequest: SourceAPI, webRequest: SourcePlayground} {
		row, err := service.GetRequest(t.Context(), customer, id)
		if err != nil || row.Source != source || row.BusinessKey != clientKey || row.Status != "completed" || row.ChargedATG.String() != "1" {
			t.Fatalf("historical request changed: %+v, %v", row, err)
		}
	}
	row, err := service.GetPlaygroundRequest(t.Context(), customer, brand, webKey, clientKey)
	if err != nil || row.ID != webRequest {
		t.Fatalf("could not recover historical playground request: %s, %v", row.ID, err)
	}
	if _, err = service.GetPlaygroundRequest(t.Context(), customer, brand, apiKey, clientKey); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("playground read crossed into API requests: %v", err)
	}
	if _, err = service.GetPlaygroundRequest(t.Context(), customer, uuid.NewString(), webKey, clientKey); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("playground read crossed into another brand: %v", err)
	}
}
