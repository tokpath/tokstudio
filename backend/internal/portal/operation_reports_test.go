package portal

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func (f *testApp) opsSQL(t *testing.T, query string, params ...any) {
	t.Helper()
	if e := f.a.DB.Exec(query, params...).Error; e != nil {
		t.Fatal(e)
	}
}

func TestPostgresOperationsReferencesAndReceipts(t *testing.T) {
	f, p := setupOperations(t)
	f.opsSQL(t, `INSERT INTO model_directory_rows(provider,model_id,definition,search_text) VALUES('anthropic','demo','{"provider":"anthropic","provider_name":"Anthropic","source":"models.dev","name":"demo","id":"demo","input_modalities":["text"],"output_modalities":["text"]}','demo')`)
	f.opsSQL(t, `INSERT INTO model_pricing_rows(id,provider,model,mode,definition) VALUES('demo','openai','demo','chat','{"input_cost_per_token":0.00001}')`)
	for _, tc := range []gin.H{{"source": "models.dev", "provider": "anthropic"}, {"source": "bifrost", "provider": "openai"}} {
		tc["capability"] = "chat"
		opsFind(t, p.ok(t, "directory.list", tc), "id", "demo")
		delete(tc, "capability")
		tc["id"] = "demo"
		if p.ok(t, "directory.get", tc)["verified"] != false {
			t.Fatal("suggestion is not verification")
		}
	}
	settings := p.ok(t, "source.list", nil)
	for i, name := range []string{"bifrost", "models.dev"} {
		r := opsFind(t, settings, "source", name)
		args := gin.H{"source": name, "expected_version": r["version"], "interval_hours": i + 6, "dry_run": true}
		if p.ok(t, "source.setInterval", args)["status"] != "preview" {
			t.Fatal("not a preview")
		}
		if opsFind(t, p.ok(t, "source.list", nil), "source", name)["version"] != r["version"] {
			t.Fatal("preview persisted")
		}
		delete(args, "dry_run")
		cmd := uuid.NewString()
		before := p.call(t, "source.setInterval", args, 200, cmd)
		replay := p.call(t, "source.setInterval", args, 200, cmd)
		if before["operation_id"] != replay["operation_id"] {
			t.Fatal("lost replay")
		}
		p.call(t, "source.sync", gin.H{"source": name}, 409, cmd)
		p.call(t, "source.setInterval", args, 409)
		p.ok(t, "source.sync", gin.H{"source": name})
		p.ok(t, "audit.get", gin.H{"operation_id": before["operation_id"]})
	}
	settings = p.ok(t, "source.list", nil)
	if opsFind(t, settings, "source", "bifrost")["sync_interval_hours"] != float64(6) || opsFind(t, settings, "source", "models.dev")["sync_interval_hours"] != float64(7) {
		t.Fatal(settings)
	}
}

func TestPostgresOperationsReportsAndPrivateExports(t *testing.T) {
	f, p := setupOperations(t)
	from := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	to := from.Add(2 * time.Hour)
	q := gin.H{"from": from, "to": to}
	p.ok(t, "report.summary", q)
	p.ok(t, "report.financial", q)
	for _, kind := range []string{"ledger", "orders", "payments", "requests", "procurement", "financial"} {
		q["kind"] = kind
		v := p.ok(t, "export.preview", q)
		if v["record_count"] != float64(0) || v["can_export"] != (kind == "financial") {
			t.Fatal(kind, v)
		}
		if kind != "financial" {
			p.call(t, "export.create", q, 409)
		}
	}
	f.opsSQL(t, `INSERT INTO tokenhub_provider_credentials(id,provider_id,ciphertext,fingerprint,enabled,version) VALUES('test-report','test-provider','fake','fake',true,1)`)
	cost := gin.H{"provider_id": "test-provider", "amount": "0", "currency": "USD", "starts_at": from, "ends_at": to, "note": "invoice"}
	first := p.previewAndApply(t, "supplierCost.register", cost)
	cost["id"] = first["id"]
	cost["amount"] = "2.91"
	cost["expected_version"] = 1
	p.previewAndApply(t, "supplierCost.update", cost)
	row := opsFind(t, p.ok(t, "supplierCost.list", nil), "id", first["id"])
	if row["version"] != float64(2) || row["amount"] != "2.91" {
		t.Fatal(row)
	}
	check := p.ok(t, "export.preview", q)
	if check["record_count"] != float64(1) || check["request_count"] != float64(0) || check["movement_count"] != float64(1) {
		t.Fatal(check)
	}
	cmd := uuid.NewString()
	p.language = "en-US"
	job := p.call(t, "export.create", q, 200, cmd)
	p.language = "zh"
	if r := p.call(t, "export.create", q, 200, cmd); r["export_id"] != job["export_id"] || r["locale"] != "en" || job["locale"] != "en" {
		t.Fatal("replay changed task or file language")
	}
	if n := len(p.ok(t, "export.list", nil)["items"].([]any)); n != 1 {
		t.Fatal(n)
	}
	arg := gin.H{"export_id": job["export_id"]}
	if p.ok(t, "export.get", arg)["state"] != "pending" {
		t.Fatal("state")
	}
	second := f.issueOps(t, p.space, "export.get", "export.download", "export.list")
	second.call(t, "export.get", arg, 404)
	if len(second.ok(t, "export.list", nil)["items"].([]any)) != 0 {
		t.Fatal("shared history")
	}
	jobs, e := f.a.Operations.RunExports(t.Context(), 5)
	if e != nil || len(jobs) != 1 || jobs[0].State != "ready" {
		t.Fatal(e, jobs)
	}
	second.call(t, "export.download", arg, 404)
	data := p.ok(t, "export.download", arg)["bytes"].([]byte)
	meta := p.ok(t, "export.get", arg)
	hash := sha256.Sum256(data)
	if meta["locale"] != "en" || meta["sha256"] != hex.EncodeToString(hash[:]) || !bytes.HasPrefix(data, []byte("\ufeff")) || bytes.HasPrefix(data, []byte("\ufeff分类,")) {
		t.Fatal("downloaded file must match task digest and creation language")
	}
	for _, language := range []string{"en", "zh", "ja"} {
		p.language = language
		if !bytes.Equal(data, p.ok(t, "export.download", arg)["bytes"].([]byte)) {
			t.Error("content changed on download", language)
		}
	}
	rows, e := csv.NewReader(bytes.NewReader(data)).ReadAll()
	if e != nil || len(rows)-1 != jobs[0].RowCount || float64(len(rows)-1) != check["row_count"] {
		t.Fatal(len(rows), e, jobs[0].RowCount, check)
	}
	if _, err := f.a.Operations.DownloadExport(t.Context(), f.a.Installation.OwnerStaffID, p.space, jobs[0].ID); err == nil {
		t.Fatal("browser accessed tool job")
	}
	// A scope that once meant the platform alone no longer describes the same
	// set of operators after a new channel joins. Revalidate even a ready file.
	createPartnerChannel(t, f)
	p.call(t, "export.download", arg, 403)
	p.ok(t, "export.create", q)
	f.opsSQL(t, "UPDATE portal_operation_keys SET status='disabled' WHERE id=?", p.id)
	p.call(t, "export.download", arg, 401)
	jobs, e = f.a.Operations.RunExports(t.Context(), 5)
	if e != nil || len(jobs) != 1 || jobs[0].State != "failed" || jobs[0].ErrorCode != "forbidden" {
		t.Fatal(e, jobs)
	}
}

func TestPostgresOperationsExportHistoryPage(t *testing.T) {
	f, p := setupOperations(t)
	from := time.Now().UTC().Add(-time.Hour)
	q := gin.H{"kind": "financial", "from": from, "to": from.Add(time.Hour)}
	all := p.ok(t, "export.create", q)["export_id"]
	assertVisible := func(n int, testScopeChange bool) func() {
		return func() {
			page := p.ok(t, "export.list", gin.H{"limit": 100})
			rows := page["items"].([]any)
			if len(rows) != n || page["next_cursor"] != nil {
				t.Fatal("wrong page size", len(rows))
			}
			for _, item := range rows {
				row := item.(map[string]any)
				if row["id"] == all && testScopeChange {
					if row["state"] != "forbidden" || row["row_count"] != float64(0) || row["filter"].(map[string]any)["subject_id"] != nil {
						t.Fatal("obsolete scope disclosed")
					}
				} else if row["state"] != "pending" {
					t.Fatal("unchanged scope hidden")
				}
			}
		}
	}
	small := measureCalls(t, f, "export.list/1", assertVisible(1, false))
	q["filter"] = gin.H{"subject_id": p.space, "provider": "demo"}
	single := p.ok(t, "export.create", q)["export_id"]
	// Duplicate the synthetic job, not its file or access token.
	f.opsSQL(t, `INSERT INTO operations_exports(id,requested_by,operator_id,tool_id,kind,created_at,expires_at,from_at,to_at,state,report_filter,report_scope)
	  SELECT gen_random_uuid(), requested_by,operator_id,tool_id,kind,created_at,expires_at,from_at,to_at,state,report_filter,report_scope
	  FROM operations_exports CROSS JOIN generate_series(1,98) WHERE id=?`, single)
	big := measureCalls(t, f, "export.list/100", assertVisible(100, false))
	if big > small+1 {
		t.Fatalf("identity checks repeated for each row: %d to %d", small, big)
	}
	createPartnerChannel(t, f)
	assertVisible(100, true)()
	p.call(t, "export.get", gin.H{"export_id": all}, 403)
	p.ok(t, "export.get", gin.H{"export_id": single})
}

func TestPostgresOperationsCompositeGrants(t *testing.T) {
	f, p, a := opsRetail(t)
	minimal := []string{"overview.get", "reference.list", "report.summary", "export.preview", "export.create", "export.list", "export.get", "export.download"}
	limited := f.issueOps(t, a.space, minimal...)
	for _, purpose := range []string{"buyer", "customer", "recipient", "invoice"} {
		a.ok(t, "reference.list", gin.H{"purpose": purpose})
		limited.call(t, "reference.list", gin.H{"purpose": purpose}, 403)
	}
	platform := f.issueOps(t, p.space, "reference.list", "overview.get", "report.financial")
	for _, purpose := range []string{"supplier", "model", "buyer"} {
		platform.call(t, "reference.list", gin.H{"purpose": purpose}, 403)
	}
	view := platform.ok(t, "overview.get", nil)["summary"].(map[string]any)
	for _, key := range []string{"task_exceptions", "open_routes", "public_models"} {
		if _, ok := view[key]; ok {
			t.Fatal("health data without grants", key)
		}
	}
	summary := limited.ok(t, "overview.get", nil)
	if len(summary["items"].([]any)) != 0 || len(summary["summary"].(map[string]any)) != 2 {
		t.Fatal("summary tool received non-summary fields")
	}
	from := time.Now().UTC().Add(-time.Hour)
	q := gin.H{"kind": "financial", "from": from, "to": from.Add(time.Hour)}
	limited.call(t, "export.preview", q, 403)
	limited.call(t, "export.create", q, 403)
	limited.ok(t, "export.preview", gin.H{"kind": "orders", "from": from, "to": q["to"]})
	allowed := f.issueOps(t, a.space, append(minimal, "report.financial")...)
	cmd := uuid.NewString()
	job := allowed.call(t, "export.create", q, 200, cmd)
	jobs, e := f.a.Operations.RunExports(t.Context(), 1)
	if e != nil || len(jobs) != 1 || jobs[0].State != "ready" {
		t.Fatal("missing export", e)
	}
	next := allowed.ok(t, "export.create", q)
	status, reply, _ := f.call(t, "POST", "/v1/operators/"+a.space+"/operation-keys", gin.H{"action": "edit", "name": "summary", "key_id": allowed.id, "methods": minimal, "expected_version": 1}, "")
	mustOK(t, status, reply)
	allowed.call(t, "export.create", q, 403, cmd)
	arg := gin.H{"export_id": job["export_id"]}
	allowed.call(t, "export.get", arg, 403)
	allowed.call(t, "export.download", arg, 403)
	page := allowed.ok(t, "export.list", nil)
	for _, job := range []map[string]any{job, next} {
		row := opsFind(t, page, "id", job["export_id"])
		if row["state"] != "forbidden" || row["row_count"] != float64(0) {
			t.Fatal("scope not redacted")
		}
	}
	jobs, e = f.a.Operations.RunExports(t.Context(), 1)
	if e != nil || len(jobs) != 1 || jobs[0].ErrorCode != "forbidden" {
		t.Fatal("queued job should be denied", e)
	}
}
