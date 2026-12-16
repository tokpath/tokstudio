package portal

import (
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresOperationsRestrictedActionsAndTakeover(t *testing.T) {
	f, p := setupOperations(t)
	ids := riskOperators(t, f)
	a, c := f.issueOps(t, ids[organization.OEM]), f.issueOps(t, ids[organization.Channel])
	ctx := t.Context()
	p.ok(t, "supply.register", opsFunds(a.space, "1000", "top"))
	a.ok(t, "supply.register", opsFunds(c.space, "100", "second"))
	f.opsSQL(t, "UPDATE organization_operator_statuses SET registration=true,activity=true WHERE operator_id=?", c.space)
	code := c.ok(t, "customer.invitation", nil)["invite_code"].(string)
	customer := c.register(t, "transition@example.test", code)
	cust := gin.H{"customer_id": customer.Customer.ID}
	c.ok(t, "customer.get", cust)
	params := gin.H{"scope_kind": "customer", "scope_id": customer.Customer.ID, "action": "model_usage", "explanation": "test", "evidence": "checked", "review_due_at": time.Now().Add(2 * time.Hour).UTC()}
	a.call(t, "restriction.create", params, 403)
	row := c.previewAndApply(t, "restriction.create", params)
	scope := gin.H{"scope_id": customer.Customer.ID}
	if len(a.ok(t, "restriction.list", scope)["items"].([]any)) != 0 {
		t.Fatal("restrictions visible beyond ownership")
	}
	opsFind(t, c.ok(t, "restriction.list", scope), "restriction_id", row["restriction_id"])
	if e := f.a.Organization.RequireUnfrozen(ctx, nil, customer.Customer.BrandID, c.space, customer.Customer.ID, "model_usage"); e == nil {
		t.Fatal("unrestricted model use")
	}
	opsCheck(t, f.a.Organization.RequireUnfrozen(ctx, nil, customer.Customer.BrandID, c.space, customer.Customer.ID, "new_purchase"))
	update := gin.H{"restriction_id": row["restriction_id"], "expected_version": 1, "enabled": false, "explanation": "approved", "evidence": "review"}
	c.previewAndApply(t, "restriction.update", update)
	c.call(t, "restriction.update", update, 409)
	opsCheck(t, f.a.Organization.RequireUnfrozen(ctx, nil, customer.Customer.BrandID, c.space, customer.Customer.ID, "model_usage"))
	note := c.previewAndApply(t, "exit.notify", gin.H{"note": "transfer"})
	opsFind(t, a.ok(t, "takeover.list", nil), "id", note["notice_id"])
	start := gin.H{"channel_id": c.space, "terms_summary": "scope", "evidence": "test"}
	p.call(t, "takeover.begin", start, 403)
	start["dry_run"] = true
	if v := a.ok(t, "takeover.begin", start); v["customer_count"] != float64(1) || v["takeover_id"] != nil {
		t.Fatal("incorrect preview", v)
	}
	delete(start, "dry_run")
	id := a.ok(t, "takeover.begin", start)["takeover_id"]
	c.call(t, "business.set", gin.H{"feature": "registration", "expected_version": 2, "enabled": true}, 403)
	c.ok(t, "customer.get", cust)
	a.ok(t, "takeover.refresh", gin.H{"takeover_id": id})
	a.previewAndApply(t, "takeover.cancel", gin.H{"takeover_id": id, "evidence": "cancel requested"})
	state := c.ok(t, "business.get", nil)
	if state["business"].(map[string]any)["registration"] == true {
		t.Fatal("reopened on cancel")
	}
	c.ok(t, "business.set", gin.H{"feature": "activity", "enabled": true, "expected_version": state["version"]})
	id = a.ok(t, "takeover.begin", start)["takeover_id"]
	refreshed := a.ok(t, "takeover.refresh", gin.H{"takeover_id": id})
	if refreshed["snapshot"] != nil || refreshed["customer_count"] != float64(1) {
		t.Fatal("snapshot scope")
	}
	execute := gin.H{"takeover_id": id, "expected_snapshot": "invalid"}
	a.call(t, "takeover.execute", execute, 409)
	execute["expected_snapshot"] = refreshed["snapshot_fingerprint"]
	a.previewAndApply(t, "takeover.execute", execute)
	c.call(t, "customer.get", cust, 403)
	a.ok(t, "customer.get", cust)
	a.stock(t, "1000", "0")
	c.ok(t, "ledger.accounts", nil)
	opsFind(t, c.ok(t, "takeover.list", nil), "state", "completed")
}
