package portal

import (
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPostgresCopyModelPoolRollsBackAndReplaysTheSameResult(t *testing.T) {
	f := setupPortal(t)
	ctx, operator := t.Context(), f.a.Installation.OperatorID
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	pool := createFlagTestPool(t, f, "Source pool")
	models, err := f.a.Catalog.CreatePublicModelDrafts(ctx, operator, pool, []string{"seed-model"})
	if err != nil {
		t.Fatal(err)
	}
	// Make the final copy step fail after the new pool and model rows are written.
	const invalidPrice = "invalid-official-price-for-copy"
	if err := f.a.DB.Exec(`INSERT INTO tokenhub_official_model_prices (id,public_model_id,effective_at,definition)
		VALUES (?,?,?,?::jsonb)`, invalidPrice, models[0].ID, time.Now().Add(-time.Hour), `{"rule":"invalid"}`).Error; err != nil {
		t.Fatal(err)
	}
	base := "/v1/operators/" + operator + "/model-pools/"
	path := base + pool + "/copy"
	input := map[string]any{"name": "New pool", "description": "Copy of the catalog"}
	revision := func() uint64 {
		t.Helper()
		version, err := f.a.Catalog.Revision(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return version
	}
	poolCount := func(want int64) {
		t.Helper()
		var count int64
		if err := f.a.DB.Table("tokenhub_model_pools").Where("name = ?", input["name"]).Count(&count).Error; err != nil || count != want {
			t.Fatalf("found %d copies, want %d: %v", count, want, err)
		}
	}

	before := revision()
	code, result, _ := f.call(t, http.MethodPost, base+uuid.NewString()+"/copy", input, uuid.NewString())
	if code != http.StatusNotFound {
		t.Fatalf("missing source returned %d: %v", code, result)
	}
	key := uuid.NewString()
	code, result, _ = f.call(t, http.MethodPost, path, input, key)
	if code != http.StatusInternalServerError || revision() != before {
		t.Fatalf("failed copy did not roll back: %d %v", code, result)
	}
	poolCount(0)
	if err := f.a.DB.Exec("DELETE FROM tokenhub_official_model_prices WHERE id = ?", invalidPrice).Error; err != nil {
		t.Fatal(err)
	}
	code, result, _ = f.call(t, http.MethodPost, path, input, key)
	mustOK(t, code, result)
	if result["id"] == pool || result["id"] == "" || result["name"] != input["name"] ||
		result["description"] != input["description"] || result["model_count"] != float64(1) ||
		result["version"] != float64(1) || result["listing_enabled"] != false || result["authorization_enabled"] != false {
		t.Fatalf("unexpected response: %v", result)
	}
	code, replay, _ := f.call(t, http.MethodPost, path, input, key)
	mustOK(t, code, replay)
	if !reflect.DeepEqual(replay, result) || revision() != before+1 {
		t.Fatalf("retry changed the result or the catalog revision: %v", replay)
	}
	code, result, _ = f.call(t, http.MethodPost, path, map[string]any{"name": "Another pool"}, key)
	if code != http.StatusConflict {
		t.Fatalf("reused command key with different input returned %d: %v", code, result)
	}
	if err := f.a.DB.Exec("UPDATE organization_staff_memberships SET role='operations' WHERE operator_id=? AND staff_id=?",
		operator, f.a.Installation.OwnerStaffID).Error; err != nil {
		t.Fatal(err)
	}
	code, result, _ = f.call(t, http.MethodPost, path, input, uuid.NewString())
	if code != http.StatusForbidden {
		t.Fatalf("sales staff were allowed to copy a pool: %d %v", code, result)
	}
	poolCount(1)
}
