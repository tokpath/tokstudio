package portal

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func opsSupplierRow(model string) gin.H {
	return gin.H{"model": model, "adapter": "openai", "operations": []string{"chat", "responses"}, "streaming_operations": []string{"chat"}}
}

func TestPostgresOperationsSupplierProbeAndSecrets(t *testing.T) {
	f, p := setupOperations(t)
	const secret = "mock-test-key-123456789"
	var seen, probe atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			t.Error("secret unavailable")
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			switch seen.Add(1) {
			case 1:
				w.WriteHeader(403)
			case 2:
				fmt.Fprint(w, `{"data":[]}`)
			default:
				fmt.Fprint(w, `{"data":[{"id":"test-chat","supported_operations":["chat"]}]}`)
			}
		case "/v1/chat/completions":
			probe.Add(1)
			var pending bool
			if e := f.a.DB.Raw("SELECT EXISTS(SELECT 1 FROM portal_operator_activity WHERE method='supplier.verify' AND result='unconfirmed' AND receipt IS NULL)").Scan(&pending).Error; e != nil || !pending {
				t.Error("missing durable claim")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer upstream.Close()
	in := gin.H{"name": "Upstream", "adapter": "openai", "base_url": upstream.URL, "api_key": secret}
	created := p.previewAndApply(t, "supplier.create", in)
	if created["base_url"] != upstream.URL+"/v1" || bytes.Contains(opJSON(created), []byte(secret)) {
		t.Fatal("base URL")
	}
	id := created["connection_id"].(string)
	rows := p.ok(t, "supplier.list", nil)
	if bytes.Contains(opJSON(rows), []byte(secret)) || opsFind(t, rows, "id", id)["key_preview"] != "mock••••6789" {
		t.Fatal("unsafe key")
	}
	ref := gin.H{"connection_id": id}
	conn := p.ok(t, "supplier.get", ref)["connection"].(map[string]any)
	discover := gin.H{"connection_id": id, "expected_version": conn["version"], "expected_credential_version": conn["credential_version"]}
	denied := p.ok(t, "supplier.discover", discover)
	if denied["discovery_status"] != "unauthorized" {
		t.Fatal("unsupported discovery", denied)
	}
	manual := opsSupplierRow("manual")
	manual["view"] = "candidates"
	manual["connection_id"] = id
	manual["expected_version"] = denied["revision"]
	candidate := p.previewAndApply(t, "supplierModel.save", manual)
	verify := gin.H{"candidate_id": candidate["candidate_id"], "operation": "chat", "connection_id": id, "expected_version": 1, "expected_credential_version": 1, "expected_revision": candidate["revision"]}
	key := uuid.NewString()
	result := p.call(t, "supplier.verify", verify, 200, key)
	p.call(t, "supplier.verify", verify, 200, key)
	if result["verification"].(map[string]any)["status"] != "verified" || probe.Load() != 1 {
		t.Fatal("probe", result)
	}
	verify["expected_revision"] = p.ok(t, "supplier.get", ref)["connection"].(map[string]any)["revision"]
	verify["operation"] = "image_generation"
	if err := p.call(t, "supplier.verify", verify, 400); err["code"] != "supplier_media_confirmation_required" {
		t.Fatal("media missing guard", err)
	}
	if p.ok(t, "supplier.discover", discover)["discovery_status"] != "empty" || p.ok(t, "supplier.discover", discover)["discovery_status"] != "discovered" {
		t.Fatal("discovery states")
	}
	opsFind(t, p.ok(t, "supplierModel.list", gin.H{"connection_id": id, "view": "candidates"}), "model", "test-chat")
	batch := gin.H{"connection_id": id, "models": []gin.H{opsSupplierRow("manual"), opsSupplierRow("test-chat")}, "expected_version": 1}
	out := p.ok(t, "supplierModel.batchSave", batch)
	sid := opsFind(t, out, "model", "test-chat")["id"]
	get := gin.H{"supplier_model_id": sid}
	opsFind(t, p.ok(t, "supplierModel.list", ref), "id", sid)
	item := p.ok(t, "supplierModel.get", get)["supplier_model"].(map[string]any)
	edit := opsSupplierRow("test-chat")
	edit["supplier_model_id"], edit["connection_id"], edit["view"], edit["enabled"], edit["expected_version"] = sid, id, "configured", false, item["version"]
	p.ok(t, "supplierModel.save", edit)
	if p.ok(t, "supplierModel.get", get)["supplier_model"].(map[string]any)["enabled"] != false {
		t.Fatal("edit failed")
	}
	noCreate := f.issueOps(t, p.space, "supplierModel.batchSave")
	separate := gin.H{"new_connection": in, "models": []gin.H{opsSupplierRow("x"), opsSupplierRow("x")}}
	noCreate.call(t, "supplierModel.batchSave", separate, 403)
	p.call(t, "supplierModel.batchSave", separate, 400)
	if len(p.ok(t, "supplier.list", nil)["items"].([]any)) != len(rows["items"].([]any)) {
		t.Fatal("partial supplier")
	}
	preview := p.ok(t, "supplier.previewDelete", ref)
	del := gin.H{"connection_id": id, "confirmation_token": preview["confirmation_token"]}
	change := gin.H{"connection_id": id, "expected_version": 1, "expected_credential_version": 1, "base_url": upstream.URL + "/v1", "adapter": "openai", "name": "Changed"}
	p.previewAndApply(t, "supplier.update", change)
	if stale := p.call(t, "supplier.delete", del, 409); stale["code"] != "supplier_connection_delete_preview_changed" {
		t.Fatal(stale)
	}
	del["confirmation_token"] = p.ok(t, "supplier.previewDelete", ref)["confirmation_token"]
	p.ok(t, "supplier.delete", del)
	p.call(t, "supplierModel.get", get, 404)
	only := p.ok(t, "supplier.create", gin.H{"name": "single", "api_key": secret})
	change["connection_id"], change["expected_version"] = only["connection_id"], 0
	p.call(t, "supplier.update", change, 409)
	if probe.Load() != 1 || seen.Load() != 3 {
		t.Fatal("unexpected traffic")
	}
}
