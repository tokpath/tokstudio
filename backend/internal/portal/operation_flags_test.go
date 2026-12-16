package portal

import (
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func opsPool(t *testing.T, p opsClient, name string) string {
	t.Helper()
	return p.previewAndApply(t, "pool.create", gin.H{"name": name, "forwarding": "direct"})["pool_id"].(string)
}

func TestPostgresOperationsPairsAndListing(t *testing.T) {
	f, p, a := opsRetail(t)
	m := createPartnerChannel(t, f)
	z := f.issueOps(t, m)
	first, second, third, other := opsPool(t, p, "One"), opsPool(t, p, "Two"), opsPool(t, p, "Three"), opsPool(t, p, "Four")
	pair := func(pool, buyer string) gin.H {
		return gin.H{"pool_id": pool, "buyer_id": buyer, "expected_version": 0}
	}
	batch := gin.H{"enabled": true, "targets": []gin.H{pair(first, a.space), pair(second, a.space), pair(other, m)}, "dry_run": true}
	p.ok(t, "pool.batchSetAuthorization", batch)
	a.call(t, "pool.get", gin.H{"pool_id": first}, 404)
	delete(batch, "dry_run")
	p.ok(t, "pool.batchSetAuthorization", batch)
	z.call(t, "pool.get", gin.H{"pool_id": first}, 404)
	a.call(t, "pool.get", gin.H{"pool_id": other}, 404)
	single := gin.H{"pool_id": first, "expected_version": 0, "enabled": true}
	p.call(t, "pool.setListing", single, 403)
	if x := a.previewAndApply(t, "pool.setListing", single); x["listing_version"] != float64(1) || x["listing_enabled"] != true {
		t.Fatal(x)
	}
	list := func(pool string, n int) gin.H { return gin.H{"pool_id": pool, "expected_version": n} }
	targets := []gin.H{list(first, 1), list(second, 0), list(third, 0)}
	a.call(t, "pool.batchSetListing", gin.H{"enabled": true, "targets": []gin.H{targets[0], targets[0]}}, 400)
	a.call(t, "pool.batchSetListing", gin.H{"enabled": true, "targets": []gin.H{pair(first, a.space)}}, 400)
	failure := a.call(t, "pool.batchSetListing", gin.H{"enabled": true, "targets": targets}, 409)
	if failure["details"] == nil || a.ok(t, "pool.get", gin.H{"pool_id": second})["listing_enabled"] != false {
		t.Fatal(failure)
	}
	path := "/v1/operators/" + a.space + "/model-pools/" + second + "/listing"
	st, body, _ := f.call(t, "POST", path, gin.H{"enabled": true, "expected_version": 0}, uuid.NewString())
	mustOK(t, st, body)
	grant := pair(third, a.space)
	grant["enabled"] = true
	p.previewAndApply(t, "pool.setAuthorization", grant)
	targets[1] = list(second, 1)
	r := a.previewAndApply(t, "pool.batchSetListing", gin.H{"enabled": true, "targets": targets})
	if r["items"].([]any)[0].(map[string]any)["status"] != "unchanged" {
		t.Fatal(r)
	}
	now := time.Now().UTC()
	f.a.CatalogChanges.Now = func() time.Time { return now }
	set := func(enable bool, version int) {
		r := a.ok(t, "pool.setListing", gin.H{"pool_id": first, "expected_version": version, "enabled": enable, "effective_at": now.Add(10 * time.Minute)})
		if r["plan_id"] == nil || r["status"] != "scheduled" {
			t.Fatal("missing plan", r)
		}
		view := a.ok(t, "pool.get", gin.H{"pool_id": first})
		if view["listing"].(map[string]any)["pending"] == nil || view["listing_enabled"] == enable {
			t.Fatal(view)
		}
		now = now.Add(11 * time.Minute)
		for i := 0; i < 4; i++ {
			if _, e := f.a.CatalogChanges.Run(t.Context(), 20); e != nil {
				t.Fatal(e)
			}
		}
		if v := a.ok(t, "pool.get", gin.H{"pool_id": first}); v["listing_enabled"] != enable {
			t.Fatal(v)
		}
	}
	set(false, 1)
	set(true, 2)
}
