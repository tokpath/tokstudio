package portal

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
)

func TestPostgresPublishedPoolDescriptionFollowsPlatformEdits(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + f.a.Installation.OperatorID + "/model-pools"
	save := func(body map[string]any) map[string]any {
		t.Helper()
		status, result, _ := f.call(t, "POST", base, body, uuid.NewString())
		mustOK(t, status, result)
		return result
	}
	created := save(map[string]any{"name": "Standard", "description": "适合文本应用。\n支持流式输出。"})
	id := created["id"].(string)
	viewer := *f
	viewer.client = &http.Client{}
	checkStorefront := func(name, description string, published bool) {
		t.Helper()
		code, result, _ := viewer.call(t, "GET", "/v1/public/model-pools", nil, "")
		mustOK(t, code, result)
		for _, raw := range result["items"].([]any) {
			item := raw.(map[string]any)
			if item["id"] == id {
				if !published || item["name"] != name || item["description"] != description {
					t.Fatalf("unexpected storefront pool: %v", item)
				}
				return
			}
		}
		if published {
			t.Fatal("published pool missing from storefront")
		}
	}
	checkStorefront("", "", false)
	code, result, _ := f.call(t, "POST", base+"/"+id+"/listing", map[string]any{"enabled": true, "expected_version": 0}, uuid.NewString())
	mustOK(t, code, result)
	checkStorefront("Standard", "适合文本应用。\n支持流式输出。", true)
	renamed := save(map[string]any{"id": id, "expected_version": created["version"], "name": "Text"})
	checkStorefront("Text", "适合文本应用。\n支持流式输出。", true)
	updated := save(map[string]any{"id": id, "expected_version": renamed["version"], "name": "Text", "description": "面向客服应用"})
	code, _, _ = f.call(t, "POST", base, map[string]any{"id": id, "expected_version": renamed["version"], "name": "Text", "description": "stale"}, uuid.NewString())
	if code != http.StatusConflict {
		t.Fatalf("stale update returned %d", code)
	}
	checkStorefront("Text", "面向客服应用", true)
	save(map[string]any{"id": id, "expected_version": updated["version"], "name": "Text", "description": ""})
	checkStorefront("Text", "", true)
}

func TestPostgresUpgradeModelPoolsPreservesExistingIdentities(t *testing.T) {
	store := dbtest.New(t)
	old := migrationsBefore(t, map[string]string{
		"catalog_v2": "commerce_schema_15", "usage": "0022", "model_pricing": "0008", "portal": "0115",
	})
	if err := db.Apply(store, old); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	seed := func(sql string, args ...any) {
		t.Helper()
		if err := store.Exec(sql, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	seed(`INSERT INTO tokenhub_public_models (id,definition,version) VALUES
		('live','{"enabled":true}',5),('unlisted','{"enabled":false}',3)`)
	seed(`INSERT INTO tokenhub_upstreams (id,public_model_id,provider_id,definition,version)
		VALUES ('route','live','provider','{}',3)`)
	seed(`INSERT INTO tokenhub_model_listings VALUES ('operator','live',true,2)`)
	seed(`INSERT INTO tokenhub_model_authorizations VALUES ('operator','channel','live',true,4)`)
	seed(`INSERT INTO tokenhub_model_price_versions (id,scope_key,public_model_id,layer,effective_at,definition)
		VALUES ('book','retail:operator','live','regular',now(),'{"marker":"old-book"}')`)
	seed(`INSERT INTO usage_keys
		(id,customer_id,brand_id,name,prefix,token_hash,status,model_ids,period,timezone,version,created_at,updated_at)
		VALUES (?,?,?,'old key','test','old-hash','active','["live"]','month','UTC',7,now(),now())`,
		key, uuid.NewString(), uuid.NewString())
	if err := db.Apply(store, AllMigrations()); err != nil {
		t.Fatal(err)
	}
	pool := catalog.DefaultModelPoolID
	checkCount := func(want int, sql string, args ...any) {
		t.Helper()
		var got int
		if err := store.Raw(sql, args...).Scan(&got).Error; err != nil || got != want {
			t.Fatalf("want %d, got %d: %v (%s)", want, got, err, sql)
		}
	}
	checkCount(1, `SELECT count(*) FROM tokenhub_model_pools WHERE id=? AND name='Malaysia专属池' AND description=''`, pool)
	checkCount(2, `SELECT count(*) FROM tokenhub_public_models WHERE pool_id=? AND call_name=id`, pool)
	checkCount(1, `SELECT count(*) FROM tokenhub_public_models WHERE id='unlisted' AND definition->>'enabled'='false' AND version=3`)
	checkCount(1, `SELECT count(*) FROM tokenhub_upstreams WHERE id='route' AND public_model_id='live' AND version=3`)
	checkCount(1, `SELECT count(*) FROM tokenhub_model_price_versions WHERE id='book' AND public_model_id='live' AND definition->>'marker'='old-book'`)
	checkCount(1, `SELECT count(*) FROM usage_keys WHERE id=? AND pool_id=? AND token_hash='old-hash' AND model_ids='["live"]'::jsonb AND version=7`, key, pool)
	checkCount(1, `SELECT count(*) FROM tokenhub_model_pool_listings WHERE operator_id='operator' AND pool_id=? AND enabled`, pool)
	checkCount(1, `SELECT count(*) FROM tokenhub_model_pool_authorizations WHERE seller_id='operator' AND buyer_id='channel' AND pool_id=? AND enabled`, pool)
}
