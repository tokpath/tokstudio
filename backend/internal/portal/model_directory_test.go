package portal

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPostgresModelDirectorySettingsAndReference(t *testing.T) {
	f := setupPortal(t)
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"google":{"name":"Google","models":{"gemini-portal-fixture":{"name":"Gemini Portal Fixture","limit":{"context":1000,"output":64},"modalities":{"input":["text"],"output":["text"]},"cost":{"input":1.25,"output":2.5}}}}}`)
	}))
	t.Cleanup(feed.Close)
	f.a.ModelPricing.TestDirectorySourceURL = feed.URL
	if err := f.a.ModelPricing.RunDirectorySync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Exec("UPDATE model_pricing_settings SET sync_requested=false WHERE id='platform'").Error; err != nil {
		t.Fatal(err)
	}

	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + f.a.Installation.OperatorID
	status, page, _ := f.call(t, "GET", base+"/bifrost", nil, "")
	mustOK(t, status, page)
	rows := page["items"].([]any)
	if len(rows) != 2 {
		t.Fatal(page)
	}
	bifrost, directory := rows[0].(map[string]any), rows[1].(map[string]any)
	if bifrost["id"] != "platform" || directory["id"] != "models.dev" ||
		bifrost["allowed_actions"].([]any)[0] != "sync" || directory["allowed_actions"].([]any)[0] != "sync_directory" {
		t.Fatal(rows)
	}
	directoryValues := directory["values"].(map[string]any)
	if directoryValues["last_success_at"] == nil || directoryValues["version_label"] == "" || directoryValues["sync_requested"] != false {
		t.Fatal(directoryValues)
	}
	checkDue := func(values map[string]any, after string, delay time.Duration) {
		t.Helper()
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(values[after]))
		if err != nil {
			t.Fatal(err)
		}
		due, err := time.Parse(time.RFC3339Nano, fmt.Sprint(values["next_sync_at"]))
		if err != nil || !due.Equal(at.Add(delay)) {
			t.Fatal("page and scheduler disagree", at, due, delay, err)
		}
	}
	checkDue(directoryValues, "last_success_at", time.Hour)
	for _, row := range []map[string]any{bifrost, directory} {
		if values := row["values"].(map[string]any); values["sync_interval_hours"] != float64(1) || values["sync_settings_version"] != float64(1) {
			t.Fatal("unexpected default feed interval", values)
		}
	}
	for action, interval := range map[string]int{"set_sync_interval": 4, "set_directory_interval": 17} {
		status, out, _ := f.call(t, "POST", base+"/bifrost", map[string]any{"action": action, "interval_hours": interval, "expected_version": 1}, uuid.NewString())
		mustOK(t, status, out)
		if status, out, _ := f.call(t, "POST", base+"/bifrost", map[string]any{"action": action, "interval_hours": 2, "expected_version": 1}, uuid.NewString()); status != http.StatusConflict {
			t.Fatal("stale feed interval change was accepted", status, out)
		}
		if status, out, _ := f.call(t, "POST", base+"/bifrost", map[string]any{"action": action, "interval_hours": 721, "expected_version": 2}, uuid.NewString()); status != http.StatusBadRequest {
			t.Fatal("invalid feed interval was accepted", status, out)
		}
	}
	throttled := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "private feed diagnostic", http.StatusTooManyRequests)
	}))
	t.Cleanup(throttled.Close)
	f.a.ModelPricing.TestSourceURL = throttled.URL
	if err := f.a.ModelPricing.RequestSync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := f.a.ModelPricing.RunSync(t.Context()); err != nil {
		t.Fatal(err)
	}
	status, page, _ = f.call(t, "GET", base+"/bifrost", nil, "")
	mustOK(t, status, page)
	rows = page["items"].([]any)
	failed := rows[0].(map[string]any)["values"].(map[string]any)
	checkDue(failed, "last_attempt_at", 5*time.Minute)
	if failed["sync_note"] != "数据源限制请求频率，稍后自动重试。" {
		t.Fatal(failed["sync_note"])
	}
	checkDue(rows[1].(map[string]any)["values"].(map[string]any), "last_success_at", 17*time.Hour)
	status, search, _ := f.call(t, "GET", base+"/references/official-models?provider=gemini&q=portal-fixture", nil, "")
	mustOK(t, status, search)
	results := search["items"].([]any)
	if len(results) != 1 {
		t.Fatal(search)
	}
	selected := results[0].(map[string]any)["defaults"].(map[string]any)
	if selected["provider"] != "google" || selected["model"] != "gemini-portal-fixture" {
		t.Fatal(selected)
	}
	ref := selected["official_model"].(map[string]any)
	if ref["version"] != directoryValues["version"] || ref["source"] != "models.dev" ||
		ref["pricing"].(map[string]any)["base"].(map[string]any)["input"] != "1.25" {
		t.Fatal(ref)
	}
	status, out, _ := f.call(t, "POST", base+"/bifrost", map[string]any{"action": "sync_directory"}, uuid.NewString())
	mustOK(t, status, out)
	bifrostState, err := f.a.ModelPricing.Settings(t.Context())
	if err != nil || bifrostState.SyncRequested || bifrostState.SyncIntervalHours != 4 {
		t.Fatal("directory request queued Bifrost", bifrostState, err)
	}
	directoryState, err := f.a.ModelPricing.DirectorySettings(t.Context())
	if err != nil || !directoryState.SyncRequested || directoryState.SyncIntervalHours != 17 {
		t.Fatal("directory refresh was not queued", directoryState, err)
	}
}
