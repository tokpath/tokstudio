package portal

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

type opsClient struct {
	f                                 *testApp
	space, id, token, language, scope string
}

func setupOperations(t *testing.T) (*testApp, opsClient) {
	t.Helper()
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	return f, f.issueOps(t, f.a.Installation.OperatorID)
}

func (f *testApp) issueOps(t *testing.T, space string, methods ...string) opsClient {
	t.Helper()
	base := "/v1/operators/" + space + "/operation-keys"
	if len(methods) == 0 {
		status, out, _ := f.call(t, "GET", base, nil, "")
		mustOK(t, status, out)
		for _, item := range out["methods"].([]any) {
			methods = append(methods, item.(map[string]any)["method"].(string))
		}
	}
	command := uuid.NewString()
	p := gin.H{"action": "create", "name": "isolated-test", "methods": methods}
	status, out, _ := f.call(t, "POST", base, p, command)
	if status != 200 {
		t.Fatalf("credential creation failed %d %v", status, out["error"])
	}
	result := opsClient{f: f, space: space, id: out["key"].(map[string]any)["id"].(string), token: out["secret"].(string)}
	op, err := f.a.Organization.GetOperator(t.Context(), f.a.DB, space)
	opsCheck(t, err)
	result.scope = string(op.Kind)
	if result.scope == "channel" && op.ParentOperatorID != nil && *op.ParentOperatorID == f.a.Installation.OperatorID {
		result.scope = "direct"
	}
	status, out, _ = f.call(t, "POST", base, p, command)
	if status != 200 || out["secret"] != nil || out["key"].(map[string]any)["id"] != result.id {
		t.Fatal("credential replay")
	}
	return result
}

func (client opsClient) raw(t *testing.T, host, cmd, raw string, want int) map[string]any {
	t.Helper()
	return client.request(t, host, cmd, "application/json", strings.NewReader(raw), want)
}

func (client opsClient) request(t *testing.T, host, cmd, media string, data io.Reader, want int) map[string]any {
	t.Helper()
	req, e := http.NewRequest("POST", client.f.server.URL+"/admin/v1", data)
	if e != nil {
		t.Fatal(e)
	}
	req.Header.Set("Content-Type", media)
	if client.language != "" {
		req.Header.Set("Accept-Language", client.language)
	}
	if host != "" {
		req.Host = host
	}
	if cmd != "" {
		req.Header.Set("Idempotency-Key", cmd)
	}
	req.Header.Set("Authorization", "Bearer "+client.token)
	resp, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	body, e := io.ReadAll(resp.Body)
	if e != nil {
		t.Fatal(e)
	}
	if resp.Header.Get("X-Request-ID") == "" || bytes.Contains(body, []byte(client.token)) {
		t.Fatal("missing trace or reflected credential")
	}
	if want == 200 && resp.StatusCode == 200 && !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		return map[string]any{"bytes": body, "mime": resp.Header.Get("Content-Type")}
	}
	var out map[string]any
	if json.Unmarshal(body, &out) != nil || out["request_id"] != resp.Header.Get("X-Request-ID") {
		t.Fatalf("missing response envelope HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode != want {
		t.Fatalf("expected %d got %d, error %v", want, resp.StatusCode, out["error"])
	}
	if want != 200 {
		return out["error"].(map[string]any)
	}
	return out["result"].(map[string]any)
}

func (client opsClient) call(t *testing.T, method string, params gin.H, want int, cmd ...string) map[string]any {
	t.Helper()
	if params == nil {
		params = gin.H{}
	}
	key := ""
	if len(cmd) > 0 {
		key = cmd[0]
	} else if m := operationIndex[method]; m != nil && m.writes() && params["dry_run"] != true {
		key = uuid.NewString()
	}
	data := opJSON(gin.H{"method": method, "params": params})
	out := client.raw(t, "", key, string(data), want)
	verifyOperationResponse(t, method, want, out)
	t.Logf("operations HTTP %d %s scope=%s preview=%t", want, method, client.scope, params["dry_run"] == true)
	return out
}

func (client opsClient) ok(t *testing.T, method string, p gin.H) map[string]any {
	t.Helper()
	return client.call(t, method, p, 200)
}

// Exercise the preview contract with the exact same input used for delivery.
// A preview can update "last used", but must not mint a receipt or a credential.
func (client opsClient) previewAndApply(t *testing.T, method string, p gin.H, cmd ...string) map[string]any {
	t.Helper()
	receipts := func() int64 {
		var n int64
		opsCheck(t, client.f.a.DB.Model(&operationActivity{}).Where("key_id = ?", client.id).Count(&n).Error)
		return n
	}
	before := receipts()
	in := maps.Clone(p)
	in["dry_run"] = true
	plan := client.ok(t, method, in)
	if plan["dry_run"] != true || (plan["status"] != "preview" && plan["status"] != "unchanged") ||
		plan["operation_id"] != nil || plan["secret"] != nil || receipts() != before {
		t.Fatalf("%s: side effect or invalid preview", method)
	}
	return client.call(t, method, p, 200, cmd...)
}

func TestOperationsAllExamplesPassRuntimeSchema(t *testing.T) {
	if len(operationMethods) != 167 {
		t.Fatalf("approved operations changed: %d", len(operationMethods))
	}
	seen := map[string]bool{}
	for _, spec := range operationMethods {
		if seen[spec.ID] || spec.Example.Method != spec.Method || strings.HasPrefix(spec.Method, "adminKey.") {
			t.Fatal(spec.Method)
		}
		seen[spec.ID] = true
		if _, err := spec.parse(spec.Example.Params); err != nil {
			t.Errorf("%s sample invalid %v", spec.Method, err)
		}
		if _, err := spec.parse(opJSON(gin.H{"operator_id": uuid.NewString()})); err == nil {
			t.Errorf("%s accepted identity", spec.Method)
		}
	}
}

func TestPostgresOperationsBoundKeyLifecycle(t *testing.T) {
	f, p := setupOperations(t)
	base := "/v1/operators/" + p.space + "/operation-keys"
	q := f.issueOps(t, p.space, "system.info", "system.methods", "system.describe")
	first := p.ok(t, "system.info", nil)
	if first["operator"].(map[string]any)["id"] != p.space || len(first) != 4 {
		t.Fatal(first)
	}
	page := p.ok(t, "system.methods", gin.H{"limit": 1})
	cursor := page["next_cursor"].(string)
	p.ok(t, "system.methods", gin.H{"cursor": cursor})
	q.call(t, "system.methods", gin.H{"cursor": cursor}, 400)
	p.call(t, "system.methods", gin.H{"prefix": "system", "cursor": cursor}, 400)
	p.ok(t, "system.describe", gin.H{"method": "system.info"})
	q.call(t, "system.describe", gin.H{"method": "audit.get"}, 403)
	for _, action := range []string{"list", "get", "create", "update", "edit", "disable", "enable", "rotate", "revoke"} {
		p.call(t, "adminKey."+action, nil, 403)
	}
	for _, id := range []string{p.space, uuid.NewString()} {
		p.call(t, "system.info", gin.H{"operator_id": id}, 400)
	}
	for _, raw := range []string{`{"method":"system.info","params":{},"params":{}}`, `{"Method":"system.info","params":{}}`, `{"method":"system.info","params":{"dry_run":true}}`, `{"method":"system.methods","params":{"limit":101}}`} {
		p.raw(t, "", "", raw, 400)
	}
	p.raw(t, "www.tokpath.com", "", `{"method":"system.info","params":{}}`, 401)
	p.ok(t, "overview.get", nil)
	for _, purpose := range []string{"buyer", "recipient", "supplier", "model"} {
		p.ok(t, "reference.list", gin.H{"purpose": purpose})
	}
	if len(p.ok(t, "audit.list", nil)["items"].([]any)) != 0 {
		t.Fatal("key changes exposed to tool")
	}
	status, detail, _ := f.call(t, "GET", base+"/"+p.id, nil, "")
	mustOK(t, status, detail)
	if bytes.Contains(opJSON(detail), []byte(p.token)) {
		t.Fatal("secret in details")
	}
	event := detail["activity"].([]any)[0].(map[string]any)["id"]
	p.call(t, "audit.get", gin.H{"operation_id": event}, 404)
	var version = 1
	change := func(action string, want int) map[string]any {
		t.Helper()
		body := gin.H{"action": action, "key_id": p.id, "expected_version": version}
		if action == "edit" {
			body["name"] = "limited"
			body["methods"] = []string{"system.info", "system.methods"}
		}
		status, out, _ := f.call(t, "POST", base, body, "")
		if status != want {
			t.Fatalf("%s expected %d got %d %v", action, want, status, out["error"])
		}
		if want == 200 {
			version++
		}
		return out
	}
	change("edit", 200)
	p.call(t, "audit.list", nil, 403)
	change("disable", 200)
	p.call(t, "system.info", nil, 401)
	q.ok(t, "system.info", nil)
	change("enable", 200)
	p.ok(t, "system.info", nil)
	rotated := change("rotate", 200)
	p.call(t, "system.info", nil, 401)
	p.token = rotated["secret"].(string)
	p.ok(t, "system.info", nil)
	change("revoke", 200)
	p.call(t, "system.info", nil, 401)
	change("enable", 409)
	change("rotate", 409)
	q.ok(t, "system.info", nil)
	if e := f.a.DB.Exec("UPDATE organization_staff_memberships SET status='suspended' WHERE operator_id=?", p.space).Error; e != nil {
		t.Fatal(e)
	}
	q.call(t, "system.info", nil, 403)
}

func TestPostgresOperationsRotationPreservesFinancialReceipt(t *testing.T) {
	f, p, a := opsRetail(t)
	second := f.issueOps(t, p.space, "system.info")
	base := "/v1/operators/" + p.space + "/operation-keys"
	other := "/v1/operators/" + a.space + "/operation-keys"
	// The same human is an owner in both spaces. Ownership still cannot
	// be substituted in the credential detail or its write operation.
	change := gin.H{"action": "rotate", "key_id": p.id, "expected_version": 1}
	for _, r := range []struct{ verb, path string }{{"GET", other + "/" + p.id}, {"POST", other}} {
		status, _, _ := f.call(t, r.verb, r.path, change, "")
		if status != 404 {
			t.Fatal("credential was not scoped", r.verb, status)
		}
	}
	for _, verb := range []string{"GET", "POST"} {
		req, err := http.NewRequest(verb, f.server.URL+base, bytes.NewReader(opJSON(change)))
		opsCheck(t, err)
		req.Header.Set("Authorization", "Bearer "+p.token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", uuid.NewString())
		resp, err := http.DefaultClient.Do(req)
		opsCheck(t, err)
		resp.Body.Close()
		if resp.StatusCode != 401 && resp.StatusCode != 403 {
			t.Fatalf("tool on staff %s returned %d", verb, resp.StatusCode)
		}
	}

	in, cmd := opsFunds(a.space, "100", "rotation"), uuid.NewString()
	first := p.call(t, "supply.register", in, 200, cmd)
	rotate := uuid.NewString()
	code, data, _ := f.call(t, "POST", base, change, rotate)
	mustOK(t, code, data)
	if data["key"].(map[string]any)["id"] != p.id {
		t.Fatal("logical ID changed")
	}
	code, again, _ := f.call(t, "POST", base, change, rotate)
	if code != 200 || again["secret"] != nil {
		t.Fatal("rotation delivered more than once", code)
	}
	p.call(t, "supply.register", in, 401, cmd)
	p.token = data["secret"].(string)
	replay := p.call(t, "supply.register", in, 200, cmd)
	if replay["operation_id"] != first["operation_id"] || replay["supply_id"] != first["supply_id"] {
		t.Fatal("lost original supply receipt")
	}
	a.stock(t, "100", "0")
	p.ok(t, "audit.get", gin.H{"operation_id": first["operation_id"]})
	second.ok(t, "system.info", nil)
	// A read-only employee may use the console but cannot view tool identities.
	person := reviewStaff(t, f, f.a.Installation.OwnerStaffID, p.space, "ops-reader@example.test", "readonly")
	const password = "example-operator-login"
	hash, err := organization.HashPassword(password)
	opsCheck(t, err)
	opsCheck(t, f.a.DB.Model(&person).Update("password_hash", hash).Error)
	f.login(t, "staff", person.Email, password)
	for _, path := range []string{base, base + "/" + p.id} {
		if code, _, _ := f.call(t, "GET", path, nil, ""); code != 403 {
			t.Fatal("reader credential access", code)
		}
	}
	if code, _, _ := f.call(t, "POST", base, change, ""); code != 403 {
		t.Fatal("reader rotation", code)
	}
	f.opsSQL(t, "UPDATE organization_staff_memberships SET status='suspended' WHERE operator_id=? AND staff_id=?", p.space, f.a.Installation.OwnerStaffID)
	p.call(t, "supply.register", in, 403, cmd)
	second.call(t, "system.info", nil, 403)
	a.stock(t, "100", "0")
}

func opsFind(t *testing.T, out map[string]any, k string, want any) map[string]any {
	t.Helper()
	for _, v := range out["items"].([]any) {
		r := v.(map[string]any)
		if fmt.Sprint(r[k]) == fmt.Sprint(want) {
			return r
		}
	}
	t.Fatalf("missing %s=%v", k, want)
	return nil
}

func opsStringSet(v any) []string {
	out := []string{}
	for _, s := range v.([]any) {
		out = append(out, s.(string))
	}
	slices.Sort(out)
	return out
}

func TestPostgresOperationsPermissionMatrix(t *testing.T) {
	f, p := setupOperations(t)
	q := f.issueOps(t, p.space, "system.info")
	r := f.issueOps(t, p.space, "system.methods")
	// Check grants before revealing input requirements or attachment handling.
	for _, m := range operationMethods {
		client := q
		if m.Method == "system.info" {
			client = r
		}
		client.call(t, m.Method, nil, 403)
	}
	var count int64
	opsCheck(t, f.a.DB.Model(&operationActivity{}).Where("source='tool'").Count(&count).Error)
	if count != 0 {
		t.Fatal("denied requests wrote activities", count)
	}
	f.a.Config.DisableOperationAPI = true
	p.call(t, "system.info", nil, 404)
	status, out, _ := f.call(t, "GET", "/v1/operators/"+p.space+"/operation-keys", nil, "")
	mustOK(t, status, out)
	f.a.Config.DisableOperationAPI = false
	p.ok(t, "system.info", nil)
}
