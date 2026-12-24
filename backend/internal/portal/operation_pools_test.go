package portal

import (
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestPostgresOperationsLocalizedGroups(t *testing.T) {
	f, p, a := opsRetail(t)
	group := func(name string) any { return p.ok(t, "group.create", gin.H{"name": name})["group_id"] }
	if v := p.ok(t, "group.create", gin.H{"name": "G", "dry_run": true}); v["group_id"] != nil || v["operation_id"] != nil {
		t.Fatal("preview leaked a tentative id")
	}
	g1, g2 := group("G"), group("g")
	p.call(t, "group.create", gin.H{"name": "G"}, 409)
	p.call(t, "group.rename", gin.H{"group_id": g2, "name": "G", "expected_version": 1}, 409)
	edit := f.issueOps(t, p.space, "group.get", "group.updateNames", "pool.updateDescriptions")
	edit.call(t, "group.rename", gin.H{"group_id": g1, "expected_version": 1, "name": "x"}, 403)
	for _, invalid := range []gin.H{{"de": "no"}, {"zh": " "}, {"en": strings.Repeat("a", 81)}, {}} {
		edit.call(t, "group.updateNames", gin.H{"group_id": g1, "expected_version": 1, "names": invalid}, 400)
	}
	pool := func(name string, group any) any {
		return p.ok(t, "pool.create", gin.H{"group_id": group, "name": name, "forwarding": "direct", "description": "Source"})["pool_id"]
	}
	p1, p2 := pool("Alpha", g1), pool("Beta", g2)
	p.call(t, "pool.get", gin.H{"pool_id": p1, "buyer_id": p.space}, 403)
	a.call(t, "pool.get", gin.H{"pool_id": p1}, 404)
	a.call(t, "group.get", gin.H{"group_id": g1}, 404)
	path := "/v1/operators/" + p.space + "/model-group-content"
	st, body, _ := f.call(t, "POST", path, gin.H{"kind": "group", "id": g1, "values": gin.H{"zh": "人工译文"}, "expected_version": 1, "replace": true}, uuid.NewString())
	mustOK(t, st, body)
	r := edit.previewAndApply(t, "group.updateNames", gin.H{"group_id": g1, "expected_version": 2, "names": gin.H{"zh": "replaced?", "en": "Shared"}})
	if v := edit.ok(t, "group.updateNames", gin.H{"group_id": g1, "expected_version": 3, "names": gin.H{"zh": "ignored"}}); v["status"] != "unchanged" || v["version"] != float64(3) {
		t.Fatal(v)
	}
	if r["skipped_locales"].([]any)[0] != "zh" {
		t.Fatal(r)
	}
	labels := []gin.H{{"group_id": g2, "expected_version": 1, "names": gin.H{"en": "Shared"}}, {"group_id": g1, "expected_version": 2, "names": gin.H{"ms": "ms"}}}
	p.call(t, "group.batchUpdateNames", gin.H{"items": labels}, 409)
	if p.ok(t, "group.get", gin.H{"group_id": g2})["version"] != float64(1) {
		t.Fatal("partially applied")
	}
	labels[1]["expected_version"] = 3
	p.previewAndApply(t, "group.batchUpdateNames", gin.H{"items": labels})
	page := p.ok(t, "group.list", gin.H{"query": "Shared", "locale": "th"})
	if len(page["items"].([]any)) != 2 {
		t.Fatal("translation used as an ID", page)
	}
	if p.ok(t, "group.get", gin.H{"group_id": g1, "locale": "zh"})["display_name"] != "人工译文" {
		t.Fatal("manual name lost")
	}
	p.previewAndApply(t, "group.rename", gin.H{"group_id": g1, "name": "Updated", "expected_version": 4})
	v := p.ok(t, "pool.get", gin.H{"pool_id": p1, "locale": "ja", "buyer_id": a.space})
	if v["display_group_name"] != "Shared" || v["group_name"] != "Updated" || v["group_id"] != g1 || v["version"] != float64(2) || v["display_description"] != "Source" {
		t.Fatalf("bad pool %#v", v)
	}
	edit.call(t, "pool.updateDescriptions", gin.H{"pool_id": p1, "expected_version": 1, "descriptions": gin.H{"zh": "stale"}}, 409)
	edit.previewAndApply(t, "pool.updateDescriptions", gin.H{"pool_id": p1, "expected_version": 2, "descriptions": gin.H{"zh": "保留"}})
	items := []gin.H{{"pool_id": p1, "expected_version": 3, "descriptions": gin.H{"en": "Pool A"}}, {"pool_id": p2, "expected_version": 1, "descriptions": gin.H{"en": "Pool B"}}}
	p.call(t, "pool.batchUpdateDescriptions", gin.H{"items": []gin.H{items[0], items[0]}}, 400)
	p.previewAndApply(t, "pool.batchUpdateDescriptions", gin.H{"items": items})
	out := p.ok(t, "pool.list", gin.H{"query": "Pool A", "locale": "ja", "group_id": g1})
	if opsFind(t, out, "pool_id", p1)["display_description"] != "Pool A" {
		t.Fatal(out)
	}
	for _, change := range []bool{false, true} {
		cp := gin.H{"pool_id": p1, "name": "Temporary", "expected_version": 4}
		if change {
			cp["description"] = "custom"
		}
		copyID := p.previewAndApply(t, "pool.copy", cp)["pool_id"]
		detail := p.ok(t, "pool.get", gin.H{"pool_id": copyID, "locale": "en"})
		if (detail["display_description"] == "Pool A") == change {
			t.Fatal(detail)
		}
		p.previewAndApply(t, "pool.delete", gin.H{"pool_id": copyID, "expected_version": detail["version"]})
	}
	p.previewAndApply(t, "pool.update", gin.H{"pool_id": p1, "expected_version": 4, "group_id": g2, "description": "review me"})
	v = p.ok(t, "pool.get", gin.H{"pool_id": p1})
	if v["group_id"] != g2 || v["forwarding"] != "direct" || len(v["review_locales"].([]any)) != 2 {
		t.Fatal(v)
	}
	patch := gin.H{"pool_id": p1, "expected_version": 5, "names": gin.H{"en": "Fast track"}, "descriptions": gin.H{"en": "must not overwrite", "ms": "Pantas"}}
	edit.call(t, "pool.updateContent", patch, 403)
	a.call(t, "pool.updateContent", patch, 403)
	p.call(t, "pool.updateContent", gin.H{"pool_id": p1, "expected_version": 5}, 400)
	p.call(t, "pool.updateContent", gin.H{"pool_id": p1, "expected_version": 5, "names": gin.H{"en": strings.Repeat("a", 201)}}, 400)
	res := p.previewAndApply(t, "pool.updateContent", patch)
	if res["version"] != float64(6) || res["name_changes"] == nil || res["skipped_locales"].([]any)[0] != "en" {
		t.Fatal(res)
	}
	v = p.ok(t, "pool.get", gin.H{"pool_id": p1, "locale": "zh"})
	if v["display_name"] != "Fast track" || v["display_description"] != "保留" {
		t.Fatal(v)
	}
	v = opsFind(t, p.ok(t, "pool.list", gin.H{"query": "Fast track", "locale": "en"}), "pool_id", p1)
	if v["display_name"] != "Fast track" || v["display_description"] != "Pool A" || v["name"] != "Alpha" {
		t.Fatal(v)
	}
	batch := []gin.H{{"pool_id": p1, "expected_version": 6, "names": gin.H{"ja": "高速"}}, {"pool_id": p2, "expected_version": 1, "names": gin.H{"ms": "Ujian"}}}
	p.call(t, "pool.batchUpdateContent", gin.H{"items": batch}, 409)
	batch[1]["expected_version"] = 2
	p.previewAndApply(t, "pool.batchUpdateContent", gin.H{"items": batch})
	p.previewAndApply(t, "pool.update", gin.H{"pool_id": p1, "expected_version": 7, "name": "New name"})
	v = p.ok(t, "pool.get", gin.H{"pool_id": p1, "locale": "ja"})
	if len(v["review_pool_names"].([]any)) != 2 || v["display_name"] != "高速" {
		t.Fatal(v)
	}
	st, body, _ = f.call(t, "POST", path, gin.H{"kind": "pool_name", "id": p1, "values": gin.H{"ja": "高速"}, "expected_version": 8, "replace": true}, uuid.NewString())
	mustOK(t, st, body)
	if len(body["review_locales"].([]any)) != 1 {
		t.Fatal(body)
	}
}

func TestPostgresOperationsSupplierQuality(t *testing.T) {
	_, p, a := opsRetail(t)
	a.call(t, "report.supplierQuality", gin.H{}, 403)
	p.call(t, "report.supplierQuality", gin.H{"period": "1y"}, 400)
	for _, args := range []gin.H{{}, {"period": "24h"}, {"period": "30d"}} {
		v := p.ok(t, "report.supplierQuality", args)
		if v["rows"] == nil || v["from"] == nil || v["to"] == nil {
			t.Fatal(v)
		}
	}
}
