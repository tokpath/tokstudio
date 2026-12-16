package portal

import (
	"fmt"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
)

func TestPostgresOperationsCatalogQueryBudgetAndPagination(t *testing.T) {
	f, p := setupOperations(t)
	pool := catalog.DefaultModelPoolID
	check := func() {
		v := p.ok(t, "pool.check", gin.H{"pool_id": pool})
		if v["verification"] != "not_probed" {
			t.Fatal("pool check should never probe")
		}
	}
	addQueryModels(t, f, 0, 3)
	small := measureCalls(t, f, "check 3", check)
	addQueryModels(t, f, 3, 122)
	large := measureCalls(t, f, "check 125", check)
	if large > small+2 {
		t.Fatalf("review scales by model: %d to %d", small, large)
	}
	group := p.ok(t, "group.create", gin.H{"name": "Page group"})["group_id"]
	for j := range 25 {
		p.ok(t, "pool.create", gin.H{"group_id": group, "name": fmt.Sprintf("Pool %d", j), "forwarding": "direct"})
	}
	other := f.issueOps(t, p.space, "pool.list", "model.list")
	for _, v := range []struct {
		method, id string
		params     gin.H
		want       int
	}{
		{"pool.list", "pool_id", gin.H{"group_id": group, "limit": 10}, 25},
		{"model.list", "model_id", gin.H{"pool_id": pool, "limit": 45}, 125},
	} {
		seen := map[string]bool{}
		pages := 0
		var at any
		for {
			page := p.ok(t, v.method, v.params)
			if pages == 0 {
				at = page["as_of"]
			} else if page["as_of"] != at {
				t.Fatal("pagination boundary drift")
			}
			pages++
			for _, raw := range page["items"].([]any) {
				id := raw.(map[string]any)[v.id].(string)
				if seen[id] {
					t.Fatal("duplicate", id)
				}
				seen[id] = true
			}
			if page["next_cursor"] == nil || page["next_cursor"] == "" {
				break
			}
			v.params["cursor"] = page["next_cursor"]
			other.call(t, v.method, v.params, 400)
			p.call(t, v.method, gin.H{"cursor": page["next_cursor"], "query": "changed"}, 400)
			if pages >= 4 {
				t.Fatal("pagination did not terminate")
			}
		}
		if pages != 3 || len(seen) != v.want {
			t.Fatal(v.method, pages, len(seen))
		}
	}
}
