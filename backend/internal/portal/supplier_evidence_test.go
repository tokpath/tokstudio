package portal

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresSupplierEvidenceDrilldownScopeAndPeriods(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	op := f.a.Installation.OperatorID
	oem, err := f.a.Organization.CreateOperator(t.Context(), nil, organization.CreateOperatorInput{ActorStaffID: f.a.Installation.OwnerStaffID, ParentOperatorID: op, Kind: organization.OEM, Name: "Cost review OEM", BrandName: "Cost review", LegalName: "Cost review Ltd"})
	if err != nil {
		t.Fatal(err)
	}
	key, customer, brand := uuid.NewString(), uuid.NewString(), f.a.Installation.BrandID
	now := time.Now().UTC().Truncate(time.Second)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if now.Sub(month) < time.Hour {
		month = month.AddDate(0, -1, 0)
	}
	prior := month.Add(-time.Minute)
	observed := month.Add(time.Minute)
	mustPartitionExec(t, f.a.DB, `INSERT INTO usage_keys(id,customer_id,brand_id,name,prefix,token_hash,status,period,timezone,version,created_at,updated_at)
 VALUES (?,?,?,'review','fixture','supplier-privacy-key','active','month','UTC',1,now(),now())`, key, customer, brand)
	addRequest := func(operator, status string, at time.Time) string {
		id := uuid.NewString()
		mustPartitionExec(t, f.a.DB, insertPartitionRequestSQL, id, customer, operator, brand, key, id, at, at.Add(15*time.Minute), at)
		mustPartitionExec(t, f.a.DB, `UPDATE usage_requests SET status=? WHERE id=? AND accepted_at=?`, status, id, at)
		return id
	}
	addAttempt := func(request, state string, at time.Time) string {
		id := uuid.NewString()
		mustPartitionExec(t, f.a.DB, `INSERT INTO usage_attempts(id,request_id,request_accepted_at,upstream_id,provider_id,definition,state,started_at)
 VALUES (?,?,?,'private-upstream','provider-fixture','{"provider":"test","upstream_model":"sample-model","credential_id":"supplier-private-credential"}',?,?)`, id, request, at, state, at)
		return id
	}
	oldRequest := addRequest(oem.Operator.ID, "completed", prior)
	late := addAttempt(oldRequest, "completed", prior)
	mustPartitionExec(t, f.a.DB, `UPDATE usage_attempts SET cost_status='confirmed',cost_recorded_at=?,reference_cost_recorded_at=?,reference_cost_currency='USD',reference_cost_amount=2,reported_cost_recorded_at=?,reported_cost_currency='USD',reported_cost_amount=0 WHERE id=? AND request_accepted_at=?`, prior, prior, observed, late, prior)
	missingAt := now.Add(-time.Hour)
	foreign := addRequest(oem.Operator.ID, "failed", missingAt)
	missing := addAttempt(foreign, "failed", missingAt)
	usageAt := now.Add(-time.Minute)
	awaiting := addRequest(op, "awaiting_usage", usageAt)
	addAttempt(awaiting, "submitted", usageAt)
	addRequest(op, "executing", usageAt)
	addAttempt(awaiting, "not_dispatched", usageAt)
	addRequest(oem.Operator.ID, "awaiting_usage", usageAt)
	actual := uuid.NewString()
	mustPartitionExec(t, f.a.DB, `INSERT INTO model_actual_costs(id,provider_id,starts_at,ends_at,currency,amount,created_at) VALUES (?,'provider-fixture',?,?,'EUR',0,?)`, actual, prior.Add(-time.Hour), month, observed)
	path := "/v1/operators/" + op
	read := func(path string, query url.Values) map[string]any {
		t.Helper()
		status, body, _ := f.call(t, "GET", path+"?"+query.Encode(), nil, "")
		mustOK(t, status, body)
		return body
	}
	workbench := read(path+"/overview", nil)
	counts := map[string]float64{"pending_usage": 1, "unverified_costs": 1}
	for _, raw := range workbench["items"].([]any) {
		values := raw.(map[string]any)["values"].(map[string]any)
		metric := values["metric"].(string)
		count, ok := counts[metric]
		if !ok {
			continue
		}
		delete(counts, metric)
		status, view, want := "awaiting_usage", "requests", awaiting
		if metric == "unverified_costs" {
			status, view, want = "missing_evidence", "supplier-costs", missing
		}
		items := read(path+"/requests", url.Values{"from": {values["review_from"].(string)}, "to": {values["review_to"].(string)}, "status": {status}, "view": {view}})["items"].([]any)
		if float64(len(items)) != count || items[0].(map[string]any)["id"] != want || values["value"] != "1" {
			t.Fatalf("%s card and list diverged: %v %v", metric, values, items)
		}
	}
	if len(counts) != 0 {
		t.Fatal("missing workbench metrics", counts)
	}
	for _, id := range []string{oldRequest, late} {
		items := read(path+"/requests", url.Values{"view": {"supplier-costs"}, "q": {id}})["items"].([]any)
		if len(items) != 1 || items[0].(map[string]any)["id"] != late {
			t.Fatal("exact evidence lookup did not resolve the original partition", id, items)
		}
	}
	observationRange := url.Values{"from": {month.Format(time.RFC3339)}, "to": {observed.Add(time.Second).Format(time.RFC3339)}}
	encoded, _ := json.Marshal(read(path+"/reports/financial", observationRange))
	var report operations.FinancialReport
	if err = json.Unmarshal(encoded, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.SupplierCostMonths) != 2 {
		t.Fatalf("expected actual and observed groups, got %+v", report.SupplierCostMonths)
	}
	for _, period := range report.SupplierCostMonths {
		if len(period.Totals) != 1 {
			t.Fatal(period)
		}
		total := period.Totals[0]
		if period.AcceptedMonth == nil {
			if total.Currency != "EUR" || total.SupplierActualCount != 1 || !total.SupplierActualCost.IsZero() {
				t.Fatal("registered zero bill missing", total)
			}
			items := read(path+"/supplier-costs", url.Values{"from": observationRange["from"], "to": observationRange["to"], "currency": {"EUR"}, "view": {"api-billed"}})["items"].([]any)
			if len(items) != 1 || items[0].(map[string]any)["id"] != actual {
				t.Fatal("bill amount drilldown did not preserve the period", items)
			}
			bill := items[0].(map[string]any)["values"].(map[string]any)
			if bill["reference_amount"] != nil || bill["supplier_reported_costs"] != nil {
				t.Fatal("listing invoices ran per-statement usage queries", bill)
			}
			detail := read(path+"/supplier-costs", url.Values{"record": {actual}})["items"].([]any)[0].(map[string]any)["values"].(map[string]any)
			reported := detail["supplier_reported_costs"].([]any)
			if detail["reference_amount"] != "2.000000000000000000" || detail["reference_currency"] != "USD" || len(reported) != 1 || reported[0].(map[string]any)["currency"] != "USD" || reported[0].(map[string]any)["amount"] != "0.000000000000000000" || detail["amount"] != "0" || detail["currency"] != "EUR" {
				t.Fatal("service-period observations replaced or mixed statement money", detail)
			}
			continue
		}
		if period.AcceptedMonth.Format("2006-01") != prior.Format("2006-01") || total.Currency != "USD" || total.SupplierReportedCount != 1 || total.SupplierReferenceCount != 0 || !total.SupplierReportedCost.IsZero() {
			t.Fatal("late report and missing reference were conflated", period)
		}
		params := url.Values{"view": {"supplier-costs"}, "status": {"reported"}, "currency": {"USD"}, "basis": {"recorded"}, "accepted_month": {period.AcceptedMonth.Format("2006-01")}, "from": observationRange["from"], "to": observationRange["to"]}
		items := read(path+"/requests", params)["items"].([]any)
		if len(items) != 1 || items[0].(map[string]any)["id"] != late {
			t.Fatal("late evidence did not resolve its acceptance partition", items)
		}
		item := items[0].(map[string]any)["values"].(map[string]any)
		if item["reported_amount"] != "0" || item["original_request_id"] != oldRequest {
			t.Fatal("reported zero was lost", item)
		}
		contents, _ := json.Marshal(item)
		for _, private := range []string{customer, oem.Operator.ID, "private-upstream", "supplier-private-credential", "supplier-privacy-key", "charged_atg", "settlement"} {
			if strings.Contains(string(contents), private) {
				t.Fatal("cross-operator evidence included private request fields", private)
			}
		}
		params.Set("accepted_month", month.Format("2006-01"))
		if items := read(path+"/requests", params)["items"].([]any); len(items) != 0 {
			t.Fatal("observation query crossed the selected acceptance partition", items)
		}
	}
	status, _, _ := f.call(t, "GET", "/v1/operators/"+oem.Operator.ID+"/requests?view=supplier-costs", nil, "")
	if status != http.StatusForbidden {
		t.Fatal("OEM could open platform supplier evidence", status)
	}
	var plan []string
	if err = f.a.DB.Raw(`EXPLAIN (COSTS OFF) SELECT a.id FROM usage_attempts a WHERE a.request_accepted_at>=? AND a.request_accepted_at<? AND COALESCE(a.reported_cost_recorded_at,a.cost_recorded_at)>=? AND COALESCE(a.reported_cost_recorded_at,a.cost_recorded_at)<?`, month.AddDate(0, -1, 0), month, month, observed.Add(time.Second)).Scan(&plan).Error; err != nil {
		t.Fatal(err)
	}
	text := strings.Join(plan, "\n")
	if !strings.Contains(text, "usage_attempts_"+prior.Format("2006_01")) || strings.Contains(text, "usage_attempts_"+month.Format("2006_01")) {
		t.Fatal("period predicates did not prune the other partition", text)
	}
	for range 51 {
		addAttempt(foreign, "failed", missingAt)
	}
	params := url.Values{"view": {"supplier-costs"}, "status": {"missing_evidence"}, "supplier": {"provider-fixture"}}
	first := read(path+"/requests", params)
	next, ok := first["next_cursor"].(string)
	if !ok || len(first["items"].([]any)) != 50 {
		t.Fatal("missing first page of attempts", first)
	}
	params.Set("cursor", next)
	second := read(path+"/requests", params)
	firstRows, secondRows := first["items"].([]any), second["items"].([]any)
	if len(secondRows) != 2 || firstRows[49].(map[string]any)["id"].(string) <= secondRows[0].(map[string]any)["id"].(string) {
		t.Fatal("evidence cursor skipped or repeated a row", secondRows)
	}
	params.Set("status", "reported")
	status, _, _ = f.call(t, "GET", path+"/requests?"+params.Encode(), nil, "")
	if status != http.StatusBadRequest {
		t.Fatal("evidence cursor was accepted with different filters", status)
	}
}
