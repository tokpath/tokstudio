package portal

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func (f *testApp) taskFixture(t *testing.T, queue, kind, key, status string, exhausted bool, at time.Time, payload string) jobs.Job {
	t.Helper()
	j, err := f.a.Jobs.Enqueue(t.Context(), jobs.Input{Queue: queue, Kind: kind, BusinessKey: key, Payload: json.RawMessage(payload), MaxAttempts: 12})
	if err != nil {
		t.Fatal(err)
	}
	updates := map[string]any{"status": status, "created_at": at, "updated_at": at}
	if exhausted {
		updates["exhausted_at"], updates["attempts"], updates["last_error"] = at, 12, kind+": dependency_or_state_requires_review"
	}
	if err = f.a.DB.Model(&jobs.Job{}).Where("id=?", j.ID).Updates(updates).Error; err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.First(&j, "id=?", j.ID).Error; err != nil {
		t.Fatal(err)
	}
	return j
}

func (f *testApp) taskScheduleFixture(t *testing.T, subject string, job jobs.Job, payload string) {
	t.Helper()
	if err := f.a.DB.Create(&scheduledTask{ID: job.Kind + ":" + subject, Kind: job.Kind, Payload: json.RawMessage(payload), LastJobID: &job.ID, NextDueAt: time.Now().Add(time.Hour), CreatedAt: job.CreatedAt}).Error; err != nil {
		t.Fatal(err)
	}
}

func TestPostgresCompletedMaintenancePruningPreservesOutcomeAndException(t *testing.T) {
	f := setupPortal(t)
	old := time.Now().UTC().AddDate(0, 0, -35)
	plain := f.taskFixture(t, "portal-maintenance", "retention", "retention:subject:1", "completed", false, old, `{}`)
	exhausted := f.taskFixture(t, "portal-maintenance", "retention", "retention:subject:2", "completed", true, old.Add(time.Minute), `{}`)
	checkpoint := f.taskFixture(t, "portal-maintenance", "retention", "retention:subject:3", "completed", false, old.Add(2*time.Minute), `{}`)
	current := f.taskFixture(t, "portal-maintenance", "retention", "retention:subject:4", "pending", false, old.Add(3*time.Minute), `{}`)
	business := f.taskFixture(t, "portal-maintenance", "package_change", "package_change:subject:1", "completed", false, old, `{}`)
	f.taskScheduleFixture(t, "subject", current, `{}`)
	completed := []string{plain.ID, exhausted.ID, checkpoint.ID, business.ID}
	if err := f.a.DB.Model(&jobs.Job{}).Where("id IN ?", completed).Update("completed_at", old).Error; err != nil {
		t.Fatal(err)
	}
	removed, err := f.a.pruneCompletedMaintenanceJobs(t.Context(), time.Now().UTC().AddDate(0, 0, -30), 10)
	if err != nil || removed != 1 {
		t.Fatal("maintenance cleanup removed an unsafe range", removed, err)
	}
	var found int64
	if err = f.a.DB.Model(&jobs.Job{}).Where("id=?", plain.ID).Count(&found).Error; err != nil || found != 0 {
		t.Fatal("old completed scan was retained", found, err)
	}
}

func TestPostgresTerminalWorkerHistoryPruningRetainsUnsettledSchedules(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	old := time.Now().UTC().AddDate(0, 0, -35)
	cutoff := old.AddDate(0, 0, 5)
	const kind, queue = "registration_reward", "portal-maintenance"
	promise := func(user, state string) string {
		t.Helper()
		status, out, _ := f.call(t, "POST", "/v1/auth/registrations", map[string]string{"email": user + "@history.test", "password": "customer-password-test", "display_name": user}, "")
		mustOK(t, status, out)
		id := out["registration_id"].(string)
		if err := f.a.DB.Table("incentives_registration_promises").Where("intent_id=?", id).Update("status", state).Error; err != nil {
			t.Fatal(err)
		}
		return id
	}
	job := func(id string, cycle int, status string, exhausted bool) jobs.Job {
		t.Helper()
		p := fmt.Sprintf(`{"id":%q}`, id)
		j := f.taskFixture(t, queue, kind, fmt.Sprintf("%s:%s:%d", kind, id, cycle), status, exhausted, old.Add(time.Duration(cycle)*time.Second), p)
		if status == "completed" {
			if err := f.a.DB.Model(&jobs.Job{}).Where("id=?", j.ID).Update("completed_at", j.UpdatedAt).Error; err != nil {
				t.Fatal(err)
			}
		}
		return j
	}
	terminal := promise("terminal", "released")
	for _, cycle := range []int{1, 2} {
		job(terminal, cycle, "completed", false)
	}
	last := job(terminal, 3, "completed", false)
	f.taskScheduleFixture(t, terminal, last, string(last.Payload))
	open := promise("open", "reserved")
	openJob := job(open, 1, "completed", false)
	f.taskScheduleFixture(t, open, openJob, string(openJob.Payload))
	failed := promise("failed", "released")
	job(failed, 1, "dead", true)
	failedLast := job(failed, 2, "completed", false)
	f.taskScheduleFixture(t, failed, failedLast, string(failedLast.Payload))

	for i, expected := range []int64{1, 2, 0} {
		count, err := f.a.pruneTerminalObjectJobs(t.Context(), cutoff, 1)
		if err != nil || count != expected {
			t.Fatalf("batch %d removed %d jobs, want %d: %v", i, count, expected, err)
		}
	}
	var schedules, remaining, business int64
	if err := f.a.DB.Model(&scheduledTask{}).Where("kind=?", kind).Count(&schedules).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Model(&jobs.Job{}).Where("kind=?", kind).Count(&remaining).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Table("incentives_registration_promises").Where("intent_id IN ?", []string{terminal, open, failed}).Count(&business).Error; err != nil {
		t.Fatal(err)
	}
	if schedules != 2 || remaining != 3 || business != 3 {
		t.Fatal("retention changed a business fact or left an orphan schedule", schedules, remaining, business)
	}
}

func TestPostgresTerminalUsageAndDeliveryHistoryLeaveBusinessFactsIntact(t *testing.T) {
	f := setupPortal(t)
	ctx := t.Context()
	customer, secret := f.modelTaskClient(t, "task-retention@example.test")
	operator, brand := f.a.Installation.OperatorID, f.a.Installation.BrandID
	key, err := f.a.Usage.AuthenticateKey(ctx, brand, secret)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	old, cutoff := now.AddDate(0, 0, -35), now.AddDate(0, 0, -30)
	request := func(status string, isImage bool) string {
		t.Helper()
		id := uuid.NewString()
		mustPartitionExec(t, f.a.DB, insertPartitionRequestSQL, id, customer, operator, brand, key.ID, id, now, now.Add(time.Minute), now)
		updates := map[string]any{"status": status}
		if isImage {
			updates["async_image"], updates["operation"], updates["delivered_at"] = true, modelruntime.Image, now
		}
		if err := f.a.DB.Table("usage_requests").Where("id=? AND accepted_at=?", id, now).Updates(updates).Error; err != nil {
			t.Fatal(err)
		}
		return id
	}
	order := func(status string) string {
		t.Helper()
		id := uuid.NewString()
		mustPartitionExec(t, f.a.DB, `INSERT INTO commerce_orders
 (id,operator_id,original_operator_id,brand_id,customer_id,ownership_version,original_ownership_version,business_key,fingerprint,kind,
  due_money,paid_atg,package_gift_atg,merchant_gift_atg,kol_gift_atg,internal_money,commission_money,
  internal_status,coverage_status,status,period,timezone,expires_at,created_at)
 VALUES (?,?,?,?,?,1,1,?,'fixture','package',1,1,0,0,0,0,0,'none','none',?,'lifetime','UTC',?,?)`,
			id, operator, operator, brand, customer, id, status, now.Add(time.Minute), now)
		return id
	}
	type sample struct {
		kind, source, id, state string
		remove                  bool
	}
	samples := []sample{
		{"usage", "usage_requests", request("completed", false), "completed", true},
		{"usage", "usage_requests", request("awaiting_usage", false), "awaiting_usage", false},
		{"image_task", "usage_requests", request("free", true), "free", true},
		{"image_task", "usage_requests", request("executing", true), "executing", false},
		{"delivery", "commerce_orders", order("completed"), "completed", true},
		{"delivery", "commerce_orders", order("closed"), "closed", true},
		{"delivery", "commerce_orders", order("exception"), "exception", false},
	}
	for _, sample := range samples {
		queue := "portal-maintenance"
		if sample.kind == "image_task" {
			queue = imageTaskQueue
		}
		payload := fmt.Sprintf(`{"id":%q}`, sample.id)
		job := f.taskFixture(t, queue, sample.kind, sample.kind+":"+sample.id+":1", "completed", false, old, payload)
		mustPartitionExec(t, f.a.DB, `UPDATE durable_jobs SET completed_at=? WHERE id=?`, old, job.ID)
		f.taskScheduleFixture(t, sample.id, job, payload)
	}
	// A terminal order with a still-pending technical cycle retains its schedule
	// even when its earlier successful cycle is past the retention cutoff.
	guarded := order("closed")
	payload := fmt.Sprintf(`{"id":%q}`, guarded)
	previous := f.taskFixture(t, "portal-maintenance", "delivery", "delivery:"+guarded+":1", "completed", false, old, payload)
	mustPartitionExec(t, f.a.DB, `UPDATE durable_jobs SET completed_at=? WHERE id=?`, old, previous.ID)
	pending := f.taskFixture(t, "portal-maintenance", "delivery", "delivery:"+guarded+":2", "pending", false, old, payload)
	f.taskScheduleFixture(t, guarded, pending, payload)
	removed, err := f.a.pruneTerminalObjectJobs(ctx, cutoff, 10)
	if err != nil || removed != 4 {
		t.Fatalf("expected four completed technical jobs to be pruned, got %d (%v)", removed, err)
	}
	for _, sample := range samples {
		var plans int64
		if err = f.a.DB.Model(&scheduledTask{}).Where("id=?", sample.kind+":"+sample.id).Count(&plans).Error; err != nil || (plans == 0) != sample.remove {
			t.Fatalf("unexpected %s plan retention for %s: %d (%v)", sample.kind, sample.state, plans, err)
		}
		var state string
		if err = f.a.DB.Table(sample.source).Select("status").Where("id=?", sample.id).Row().Scan(&state); err != nil || state != sample.state {
			t.Fatalf("retention modified %s business state %s: %s (%v)", sample.kind, sample.state, state, err)
		}
	}
	var jobsLeft int64
	if err := f.a.DB.Model(&jobs.Job{}).Where("id IN ?", []string{previous.ID, pending.ID}).Count(&jobsLeft).Error; err != nil || jobsLeft != 2 {
		t.Fatalf("retention touched pending or associated current history: %d (%v)", jobsLeft, err)
	}
}

func TestPostgresTaskExceptionsGroupCurrentFailuresAndGuardRecovery(t *testing.T) {
	f := setupPortal(t)
	ctx, now := t.Context(), time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	// Successful later cycles hide old failures, independently for each subject.
	old := f.taskFixture(t, "portal-maintenance", "retention", "retention:recovered:1", "dead", true, now, `{}`)
	done := f.taskFixture(t, "portal-maintenance", "retention", "retention:recovered:2", "completed", false, now.Add(time.Minute), `{}`)
	f.taskScheduleFixture(t, "recovered", done, `{}`)
	f.taskFixture(t, "portal-maintenance", "retention", "retention:broken:1", "dead", true, now, `{}`)
	latest := f.taskFixture(t, "portal-maintenance", "retention", "retention:broken:2", "dead", true, now.Add(2*time.Minute), `{}`)
	f.taskScheduleFixture(t, "broken", latest, `{}`)
	f.taskFixture(t, "portal-maintenance", "retention", "retention:retrying:1", "dead", true, now.Add(3*time.Minute), `{}`)
	retrying := f.taskFixture(t, "portal-maintenance", "retention", "retention:retrying:2", "pending", false, now.Add(4*time.Minute), `{}`)
	f.taskScheduleFixture(t, "retrying", retrying, `{}`)
	// Separate one-off work must never be collapsed just because the kind matches.
	one := f.taskFixture(t, "portal-price-check", "coverage", "price-one", "dead", true, now.Add(5*time.Minute), `{"model_id":"public-model-one"}`)
	f.taskFixture(t, "portal-price-check", "coverage", "price-two", "dead", true, now.Add(5*time.Minute), `{"model_id":"public-model-two"}`)
	f.taskFixture(t, "portal-price-check", "coverage", "completed", "completed", true, now.Add(6*time.Minute), `{}`)
	f.taskFixture(t, "portal-mail", "verification", "normal-retry", "pending", false, now.Add(7*time.Minute), `{}`)
	if err := f.a.DB.Model(&jobs.Job{}).Where("id=?", one.ID).Update("last_error", "secret-provider-response-must-not-leak").Error; err != nil {
		t.Fatal(err)
	}
	rows, err := f.a.taskExceptions(ctx, "", 100)
	if err != nil || len(rows) != 4 {
		t.Fatal(len(rows), err)
	}
	if rows[2].CurrentJobID != retrying.ID || rows[3].ID != latest.ID {
		t.Fatal("wrong grouping or failed-time sort", rows)
	}
	raw, _ := json.Marshal(taskCursor{At: *rows[1].ExhaustedAt, ID: rows[1].ID})
	next, err := f.a.taskExceptions(ctx, base64.RawURLEncoding.EncodeToString(raw), 2)
	if err != nil || len(next) != 2 || next[0].ID != rows[2].ID || next[1].ID != rows[3].ID {
		t.Fatal("unstable exception cursor", next, err)
	}
	if _, err = f.a.taskExceptions(ctx, "bad-cursor", 10); err == nil {
		t.Fatal("accepted invalid cursor")
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	path := "/v1/operators/" + f.a.Installation.OperatorID + "/jobs"
	status, out, _ := f.call(t, "GET", path+"?status=completed", nil, "")
	mustOK(t, status, out)
	encoded, _ := json.Marshal(out)
	if out["title"] != "后台任务异常" || out["status_supported"] != false || len(out["items"].([]any)) != 4 || strings.Contains(string(encoded), "secret-provider") || strings.Contains(string(encoded), "business_key") {
		t.Fatal(out)
	}
	for _, item := range out["items"].([]any) {
		r := item.(map[string]any)
		if r["status"] == "pending" && len(r["allowed_actions"].([]any)) != 0 {
			t.Fatal("offered obsolete recurring recovery", r)
		}
	}
	status, out, _ = f.call(t, "POST", path+"/"+old.ID+"/redrive", map[string]any{}, uuid.NewString())
	if status != 409 {
		t.Fatal("restarted a superseded cycle", status, out)
	}
	key := uuid.NewString()
	for range 2 {
		status, out, _ = f.call(t, "POST", path+"/"+latest.ID+"/redrive", map[string]any{}, key)
		mustOK(t, status, out)
	}
	var restored jobs.Job
	if err = f.a.DB.First(&restored, "id=?", latest.ID).Error; err != nil || restored.MaxAttempts != 15 || restored.Attempts != 12 || restored.ExhaustedAt == nil || restored.Status != "pending" {
		t.Fatal(restored, err)
	}
	rows, err = f.a.taskExceptions(ctx, "", 100)
	if err != nil || len(rows) != 4 {
		t.Fatal("retry disappeared before a successful result", rows, err)
	}
	if err = f.a.DB.Model(&jobs.Job{}).Where("id IN ?", []string{retrying.ID, latest.ID}).Update("status", "completed").Error; err != nil {
		t.Fatal(err)
	}
	rows, err = f.a.taskExceptions(ctx, "", 100)
	if err != nil || len(rows) != 2 {
		t.Fatal("success left old failures as pending work", rows, err)
	}
}

func TestPostgresTaskExceptionsRespectScopeAndRetiredSchedules(t *testing.T) {
	f := setupPortal(t)
	roles := f.seedPaymentOperatorRoles(t)
	op := f.a.Installation.OperatorID
	for i, target := range []string{op, roles[0]["operator"]} {
		payload := fmt.Sprintf(`{"operator_id":%q}`, target)
		job := f.taskFixture(t, "portal-maintenance", "risks", "risks:"+target+":1", "dead", true, time.Now().Add(time.Duration(i)*time.Second), payload)
		f.taskScheduleFixture(t, target, job, payload)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	status, out, _ := f.call(t, "GET", "/v1/operators/"+op+"/jobs", nil, "")
	mustOK(t, status, out)
	rows := out["items"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["values"].(map[string]any)["impact_name"] != "Payment oem" {
		t.Fatal("wrong responsibility label or retired platform risk exposed", out)
	}
	id := rows[0].(map[string]any)["id"].(string)
	for _, role := range roles {
		f.login(t, "staff", role["email"], role["password"])
		for _, operator := range []string{op, role["operator"]} {
			status, out, _ = f.call(t, "GET", "/v1/operators/"+operator+"/jobs", nil, "")
			if status != 403 {
				t.Fatal("nonplatform read", status, out)
			}
			status, out, _ = f.call(t, "POST", "/v1/operators/"+operator+"/jobs/"+id+"/redrive", map[string]any{}, uuid.NewString())
			if status != 403 {
				t.Fatal("nonplatform recovery", status, out)
			}
		}
	}
}
