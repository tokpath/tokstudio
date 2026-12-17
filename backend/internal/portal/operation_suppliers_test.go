package portal

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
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
			if probe.Load() == 2 {
				http.Error(w, secret+" must not escape", http.StatusBadGateway)
				return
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
	if denied["status"] != "unauthorized" || denied["discovery_status"] != "unauthorized" || denied["http_status"] != float64(403) || denied["error_code"] != "permission_denied" {
		t.Fatal("unsupported discovery", denied)
	}
	deniedAudit := p.ok(t, "audit.get", gin.H{"operation_id": denied["operation_id"]})
	if deniedAudit["result"] != "unauthorized" || deniedAudit["summary"].(map[string]any)["http_status"] != float64(403) {
		t.Fatal("discovery audit", deniedAudit)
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
	if result["status"] != "verified" || result["verification"].(map[string]any)["status"] != "verified" || probe.Load() != 1 {
		t.Fatal("probe", result)
	}
	verify["expected_revision"] = p.ok(t, "supplier.get", ref)["connection"].(map[string]any)["revision"]
	retryID := uuid.NewString()
	failed := p.call(t, "supplier.verify", verify, 200, retryID)
	replay := p.call(t, "supplier.verify", verify, 200, retryID)
	proof := failed["verification"].(map[string]any)
	if failed["status"] != "failed" || failed["error_code"] != "upstream_error" || proof["code"] != "upstream_error" || proof["http_status"] != float64(502) ||
		replay["operation_id"] != failed["operation_id"] || replay["status"] != "failed" || probe.Load() != 2 {
		t.Fatal("failed probe was treated as a success or reissued", failed, replay)
	}
	audit := p.ok(t, "audit.get", gin.H{"operation_id": failed["operation_id"]})
	summary := audit["summary"].(map[string]any)
	if audit["result"] != "failed" || summary["error_code"] != "upstream_error" || summary["http_status"] != float64(502) || summary["operation"] != "chat" || summary["checked_at"] == nil ||
		bytes.Contains(opJSON([]any{failed, replay, audit}), []byte(secret)) {
		t.Fatal("incomplete or unsafe probe receipt")
	}
	verify["expected_revision"] = p.ok(t, "supplier.get", ref)["connection"].(map[string]any)["revision"]
	verify["operation"] = "image_generation"
	if err := p.call(t, "supplier.verify", verify, 400); err["code"] != "supplier_media_confirmation_required" {
		t.Fatal("media missing guard", err)
	}
	if p.ok(t, "supplier.discover", discover)["status"] != "empty" || p.ok(t, "supplier.discover", discover)["status"] != "discovered" {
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
	if probe.Load() != 2 || seen.Load() != 3 {
		t.Fatal("unexpected traffic")
	}
}

func TestSupplierVerificationFailureClassification(t *testing.T) {
	for _, tc := range []struct {
		status int
		err    error
		code   string
	}{
		{0, errSupplierNetwork, "network_error"}, {0, context.DeadlineExceeded, "timeout"},
		{200, errSupplierResponse, "invalid_response"}, {200, nil, ""},
		{302, nil, "http_error"}, {401, nil, "invalid_credential"}, {403, nil, "permission_denied"},
		{404, nil, "invalid_model"}, {429, nil, "rate_limited"}, {500, nil, "upstream_error"},
		{504, nil, "timeout"}, {524, nil, "timeout"},
	} {
		if got := supplierVerificationFailure(tc.status, tc.err); got != tc.code {
			t.Errorf("%d: got %s want %s", tc.status, got, tc.code)
		}
	}
}

func TestSupplierVideoAcceptanceAndMissingHTTPResponse(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		fmt.Fprint(w, `{"id":"synthetic-video-task"}`)
	}))
	defer upstream.Close()
	client := supplierHTTP{client: upstream.Client(), baseURL: upstream.URL, adapter: "openai", secret: "local-mock"}
	v := client.verify(t.Context(), "demo-video", modelruntime.Video)
	result := gin.H{"status": v.Status}
	addProbeDiagnostics(result, v.HTTPStatus, v.Code)
	if result["status"] != "submitted" || result["error_code"] != nil || result["http_status"] != 202 || v.Code != "submission_accepted" {
		t.Fatal("video acceptance must not be recorded as failure or completed verification", result)
	}
	ctx, cancel := context.WithDeadline(t.Context(), time.Unix(1, 0))
	defer cancel()
	v = client.verify(ctx, "demo-chat", modelruntime.Chat)
	result = gin.H{"status": v.Status}
	addProbeDiagnostics(result, v.HTTPStatus, v.Code)
	if result["status"] != "failed" || result["error_code"] != "timeout" || result["http_status"] != nil {
		t.Fatal("timeout without HTTP response", result)
	}
}
