package portal

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func createFlagTestPool(t *testing.T, f *testApp, name string) string {
	t.Helper()
	pool, err := f.a.Catalog.SaveModelPool(t.Context(), f.a.Installation.OperatorID, catalog.ModelPool{Name: name}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return pool.ID
}

func TestPostgresBulkPoolAuthorizationKeepsEffectiveStateUntilNotified(t *testing.T) {
	f := setupPortal(t)
	ctx, operator, owner := t.Context(), f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	pool := createFlagTestPool(t, f, "Shared authorization pool")
	for _, name := range []string{"shared-chat-a", "shared-chat-b"} {
		model := catalog.PublicModel{ID: name, PoolID: pool, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
		if err := f.a.Catalog.SavePublicModel(ctx, operator, model, 0); err != nil {
			t.Fatal(err)
		}
	}
	createBuyer := func(parent, name string) string {
		t.Helper()
		buyer, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: owner,
			ParentOperatorID: parent, Kind: organization.Channel, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return buyer.Operator.ID
	}
	a, b := createBuyer(operator, "Selected buyer A"), createBuyer(operator, "Selected buyer B")
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	endpoint := "/v1/operators/" + operator + "/pricing"
	target := func(buyer string, version int) map[string]any {
		return map[string]any{"pool_id": pool, "buyer_id": buyer, "expected_version": version}
	}
	post := func(enabled bool, effective time.Time, key string, targets ...map[string]any) (int, map[string]any) {
		t.Helper()
		config := map[string]any{"action": "pool_authorization_batch", "enabled": enabled, "targets": targets}
		if !effective.IsZero() {
			config["effective_at"] = effective
		}
		status, result, _ := f.call(t, http.MethodPost, endpoint, map[string]any{"configuration": config}, key)
		return status, result
	}
	assertFlag := func(buyer string, enabled bool, version uint64) {
		t.Helper()
		states, err := (modelFlagScope{operator: operator, buyers: []string{buyer}, pools: true}).states(f.a.DB.WithContext(ctx), []string{pool})
		flag := states[modelFlagKey{ModelID: pool, BuyerID: buyer}]
		if err != nil || flag.Enabled != enabled || flag.Version != version {
			t.Fatalf("unexpected pool authorization for %s: %+v %v", buyer, flag, err)
		}
	}
	status, out := post(true, time.Time{}, "", target(a, 0), target(uuid.NewString(), 0))
	if status != http.StatusForbidden || out["error"].(map[string]any)["pool_id"] != pool {
		t.Fatalf("the command accepted a buyer outside the seller's scope: %d %v", status, out)
	}
	assertFlag(a, false, 0)
	status, out = post(true, time.Time{}, "", target(a, 0), target(b, 1))
	if status != http.StatusConflict || out["error"].(map[string]any)["buyer_id"] != b {
		t.Fatalf("the command accepted a stale version: %d %v", status, out)
	}
	assertFlag(a, false, 0)
	key := uuid.NewString()
	for range 2 {
		status, out = post(true, time.Time{}, key, target(a, 0), target(b, 0))
		mustOK(t, status, out)
		if out["id"] != pool || out["status"] != "configured" {
			t.Fatal("first authorizations were not activated once", out)
		}
	}
	assertFlag(a, true, 1)
	assertFlag(b, true, 1)
	status, out = post(false, time.Time{}, "", target(a, 1), target(b, 1))
	if status != http.StatusBadRequest || out["error"].(map[string]any)["code"] != "effective_time_required" {
		t.Fatalf("the command revoked access without advance notice: %d %v", status, out)
	}
	effective := time.Now().UTC().Truncate(time.Second).Add(3 * time.Minute)
	status, out = post(false, effective, "", target(a, 1), target(b, 1))
	mustOK(t, status, out)
	if out["status"] != "announced" {
		t.Fatal("scheduled authorizations were not confirmed as pending", out)
	}
	assertFlag(a, true, 1)
	assertFlag(b, true, 1)
	status, summary, _ := f.call(t, http.MethodGet, endpoint+"?summary_only=true&pool_id="+pool, nil, "")
	mustOK(t, status, summary)
	for _, raw := range summary["pricing_pools"].([]any)[0].(map[string]any)["targets"].([]any) {
		scope := raw.(map[string]any)
		if scope["buyer_id"] != nil && (scope["authorization_enabled"] != true || scope["authorization_version"] != float64(1) ||
			scope["authorization_pending_enabled"] != false || scope["authorization_effective_at"] == nil) {
			t.Fatal("buyer status does not distinguish current authorization from revocation plan", scope)
		}
	}
	controller := *f.a.CatalogChanges
	if _, err := controller.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	controller.Now = func() time.Time { return effective.Add(time.Second) }
	if _, err := controller.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	assertFlag(a, false, 2)
	assertFlag(b, false, 2)
}

func TestPostgresBulkModelListing(t *testing.T) {
	f := setupPortal(t)
	ctx, operator := t.Context(), f.a.Installation.OperatorID
	firstPool, secondPool, listedPool := createFlagTestPool(t, f, "First"), createFlagTestPool(t, f, "Second"), createFlagTestPool(t, f, "Listed")
	first := f.configureExternalCatalogInPool(t, firstPool, f.server.URL)
	second := f.configureExternalCatalogInPool(t, secondPool, f.server.URL)
	alreadyListed := f.configureExternalCatalogInPool(t, listedPool, f.server.URL)
	if err := f.a.DB.Exec("DELETE FROM tokenhub_model_pool_listings WHERE operator_id=? AND pool_id IN ?", operator, []string{firstPool, secondPool}).Error; err != nil {
		t.Fatal(err)
	}
	closed := catalog.PublicModel{ID: "closed-for-bulk", Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
	if err := f.a.Catalog.SavePublicModel(ctx, operator, closed, 0); err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	path := "/v1/operators/" + operator + "/pricing"
	post := func(enabled bool, effective time.Time, key string, targets ...map[string]any) (int, map[string]any) {
		t.Helper()
		configuration := map[string]any{"action": "listing_batch", "enabled": enabled, "targets": targets}
		if !effective.IsZero() {
			configuration["effective_at"] = effective
		}
		status, out, _ := f.call(t, "POST", path, map[string]any{"configuration": configuration}, key)
		return status, out
	}
	target := func(model string, version int) map[string]any {
		return map[string]any{"model_id": model, "expected_version": version}
	}
	assertListings := func(enabled bool, expected int64) {
		t.Helper()
		var count int64
		if err := f.a.DB.Table("tokenhub_model_pool_listings").Where("operator_id=? AND pool_id IN ? AND enabled=?", operator, []string{firstPool, secondPool, listedPool}, enabled).Count(&count).Error; err != nil || count != expected {
			t.Fatalf("listings in state %v = %d, want %d (%v)", enabled, count, expected, err)
		}
	}
	status, out := post(true, time.Time{}, "", target(first, 0), target(closed.ID, 0))
	problem := out["error"].(map[string]any)
	if status != http.StatusConflict || problem["code"] != "public_model_disabled" || problem["model_id"] != closed.ID {
		t.Fatalf("disabled listing target: %d %v", status, out)
	}
	assertListings(true, 1)
	key := uuid.NewString()
	status, out = post(true, time.Time{}, key, target(first, 0), target(alreadyListed, 1), target(second, 0))
	mustOK(t, status, out)
	if out["status"] != "configured" {
		t.Fatal("first listings were not immediately applied", out)
	}
	status, replay := post(true, time.Time{}, key, target(first, 0), target(alreadyListed, 1), target(second, 0))
	mustOK(t, status, replay)
	if replay["id"] != out["id"] {
		t.Fatal("listing batch replay changed its receipt", replay)
	}
	assertListings(true, 3)
	var checks int64
	if err := f.a.DB.Table("portal_price_checks").Where("operator_id=? AND price_id LIKE 'listing_batch:%'", operator).Count(&checks).Error; err != nil || checks != 1 {
		t.Fatal("bulk first listing coverage should be recalculated once", checks, err)
	}
	effective := time.Now().UTC().Truncate(time.Second).Add(2 * time.Minute)
	status, out = post(false, effective, "", target(first, 1), target(second, 1), target(closed.ID, 0))
	mustOK(t, status, out)
	if out["status"] != "announced" {
		t.Fatal("listing changes should be scheduled", out)
	}
	assertListings(true, 3)
	var changes []catalog.CatalogChange
	if err := f.a.DB.Where("kind='listing' AND operator_id=?", operator).Find(&changes).Error; err != nil || len(changes) != 2 {
		t.Fatal("bulk listing should save just the two needed changes", changes, err)
	}
	for _, change := range changes {
		if !change.EffectiveAt.Equal(effective) || change.ExpectedVersion != 1 {
			t.Fatal("wrong listing version or effective time", change)
		}
	}
	controller := *f.a.CatalogChanges
	controller.Now = func() time.Time { return effective.Add(time.Second) }
	if _, err := controller.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	assertListings(true, 1)
	assertListings(false, 2)
	if err := f.a.Catalog.SavePublicModel(ctx, operator, catalog.PublicModel{ID: "second-member", PoolID: firstPool}, 0); err != nil {
		t.Fatal(err)
	}
	status, out = post(true, effective.Add(time.Minute), "", target(first, 2))
	if status != http.StatusBadRequest {
		t.Fatal("legacy per-model operation altered a multi-member pool", status, out)
	}
	assertListings(false, 2)
	future := effective.Add(5 * time.Minute)
	status, out = post(false, future, "", target(alreadyListed, 1))
	mustOK(t, status, out)
	if err := f.a.Catalog.SavePublicModel(ctx, operator, catalog.PublicModel{ID: "joined-after-scheduling", PoolID: listedPool}, 0); err != nil {
		t.Fatal(err)
	}
	controller.Now = func() time.Time { return future.Add(time.Second) }
	if _, err := controller.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	assertListings(true, 1)
	var blocked catalog.CatalogChange
	if err := f.a.DB.Take(&blocked, "id=?", out["id"]).Error; err != nil || blocked.ErrorCode != "application_requires_review" {
		t.Fatal("a scheduled legacy command was not stopped after the pool grew", blocked, err)
	}
}

func TestPostgresBulkAuthorizationUsesEachBuyerVersion(t *testing.T) {
	f := setupPortal(t)
	ctx, platform, owner := t.Context(), f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	create := func(parent string, kind organization.OperatorKind, name string) string {
		t.Helper()
		operator, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{
			ActorStaffID: owner, ParentOperatorID: parent, Kind: kind, Name: name, LegalName: name, BrandName: name,
		})
		if err != nil {
			t.Fatal(err)
		}
		return operator.Operator.ID
	}
	oem := create(platform, organization.OEM, "Bulk OEM")
	invitation, err := f.a.Organization.InviteFirstOwner(ctx, nil, owner, oem, "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.a.Organization.AcceptAuthenticatedStaffInvitation(ctx, nil, invitation.Token, owner, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	buyerA := create(oem, organization.Channel, "Direct buyer A")
	buyerB := create(oem, organization.Channel, "Direct buyer B")
	outsider := create(platform, organization.Channel, "Other buyer")
	poolA, poolB := createFlagTestPool(t, f, "A"), createFlagTestPool(t, f, "B")
	modelA := f.configureExternalCatalogInPool(t, poolA, f.server.URL)
	modelB := f.configureExternalCatalogInPool(t, poolB, f.server.URL)
	for _, model := range []string{modelA, modelB} {
		if err = f.a.Catalog.SetAuthorization(ctx, platform, oem, model, true, 0); err != nil {
			t.Fatal(err)
		}
	}
	if err = f.a.Catalog.SetAuthorization(ctx, oem, buyerA, modelA, true, 0); err != nil {
		t.Fatal(err)
	}
	if err = f.a.Catalog.SetAuthorization(ctx, oem, buyerB, modelB, false, 0); err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Exec("UPDATE tokenhub_model_pool_authorizations SET version=2 WHERE seller_id=? AND buyer_id=? AND pool_id=?", oem, buyerB, poolB).Error; err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + oem
	target := func(model, buyer string, version int) map[string]any {
		return map[string]any{"model_id": model, "buyer_id": buyer, "expected_version": version}
	}
	targets := []map[string]any{target(modelA, buyerA, 1), target(modelA, buyerB, 0), target(modelB, buyerA, 0), target(modelB, buyerB, 2)}
	post := func(effective time.Time, key string, targets []map[string]any) (int, map[string]any) {
		t.Helper()
		configuration := map[string]any{"action": "authorization_batch", "enabled": true, "targets": targets}
		if !effective.IsZero() {
			configuration["effective_at"] = effective
		}
		status, out, _ := f.call(t, "POST", base+"/pricing", map[string]any{"configuration": configuration}, key)
		return status, out
	}
	assertError := func(status int, out map[string]any, wantStatus int, code, model, buyer string) {
		t.Helper()
		problem, _ := out["error"].(map[string]any)
		if status != wantStatus || problem["code"] != code || problem["model_id"] != model || problem["buyer_id"] != buyer {
			t.Fatalf("wrong scope-specific error %d: %v", status, out)
		}
	}
	effective := time.Now().UTC().Truncate(time.Second).Add(2*time.Minute + 123456789*time.Nanosecond)
	status, out := post(effective, "", []map[string]any{targets[1], target(modelB, outsider, 0)})
	assertError(status, out, http.StatusForbidden, "forbidden", modelB, outsider)
	status, out = post(effective, "", []map[string]any{targets[1], target(modelB, buyerB, 1)})
	assertError(status, out, http.StatusConflict, "version_conflict", modelB, buyerB)
	status, out = post(time.Time{}, "", targets)
	assertError(status, out, http.StatusBadRequest, "effective_time_required", modelB, buyerB)
	var count int64
	if err = f.a.DB.Table("tokenhub_model_pool_authorizations").Where("seller_id=?", oem).Count(&count).Error; err != nil || count != 2 {
		t.Fatal("a partial authorization was created", count, err)
	}
	query := url.Values{"purpose": {"listing"}, "buyer_id": {buyerA, buyerB}, "model_id": {modelA, modelB}}
	key := uuid.NewString()
	status, out = post(effective, key, targets)
	mustOK(t, status, out)
	if out["status"] != "announced" {
		t.Fatal("expected a shared authorization schedule", out)
	}
	status, replay := post(effective, key, targets)
	mustOK(t, status, replay)
	if replay["id"] != out["id"] {
		t.Fatal("idempotent authorization changed the receipt", replay)
	}
	status, out = post(effective, "", targets)
	mustOK(t, status, out)
	if out["status"] != "unchanged" {
		t.Fatal("identical active plans should be skipped even with a new command key", out)
	}
	if err = f.a.DB.Table("tokenhub_catalog_changes").Where("operator_id=? AND kind='authorization'", oem).Count(&count).Error; err != nil || count != 3 {
		t.Fatal("bulk authorization should save three distinct pending changes", count, err)
	}
	status, out, _ = f.call(t, "GET", base+"/references/models?"+query.Encode(), nil, "")
	mustOK(t, status, out)
	versions := map[string]map[string]float64{modelA: {buyerA: 1, buyerB: 0}, modelB: {buyerA: 0, buyerB: 2}}
	if len(out["items"].([]any)) != len(versions) {
		t.Fatal("exact scoped model lookups did not return both models", out)
	}
	for _, item := range out["items"].([]any) {
		row := item.(map[string]any)
		model := row["value"].(string)
		grants := row["defaults"].(map[string]any)["authorizations"].(map[string]any)
		for buyer, version := range versions[model] {
			state := grants[buyer].(map[string]any)
			if state["version"] != version {
				t.Fatal("wrong version for model and buyer", model, buyer, state)
			}
			if model == modelA && buyer == buyerA {
				if state["enabled"] != true || state["pending_enabled"] != nil {
					t.Fatal("already authorized buyer gained a pending change", state)
				}
			} else if state["enabled"] != false || state["pending_enabled"] != true {
				t.Fatal("scheduled authorization should not be live yet", state)
			}
		}
	}
	query["buyer_id"] = []string{buyerA, outsider}
	status, _, _ = f.call(t, "GET", base+"/references/models?"+query.Encode(), nil, "")
	if status != http.StatusForbidden {
		t.Fatal("multi-buyer lookup exposed a non-direct buyer", status)
	}
	if err = f.a.DB.Exec("UPDATE tokenhub_model_pool_authorizations SET enabled=false,version=2 WHERE seller_id=? AND buyer_id=? AND pool_id=?", platform, oem, poolB).Error; err != nil {
		t.Fatal(err)
	}
	controller := *f.a.CatalogChanges
	controller.Now = func() time.Time { return effective.Add(time.Second) }
	if _, err = controller.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Table("tokenhub_model_pool_authorizations").Where("seller_id=? AND pool_id=? AND enabled", oem, poolA).Count(&count).Error; err != nil || count != 2 {
		t.Fatal("still-eligible authorization should apply independently", count, err)
	}
	if err = f.a.DB.Table("tokenhub_catalog_changes").Where("operator_id=? AND resource_id=? AND state='announced' AND error_code='application_requires_review'", oem, poolB).Count(&count).Error; err != nil || count != 2 {
		t.Fatal("ineligible authorizations should remain individually reviewable", count, err)
	}
}
