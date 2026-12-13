package portal

import (
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

func TestAuditMonthClampsInUTC(t *testing.T) {
	for end, want := range map[string]string{
		"2024-03-31T09:10:11Z":      "2024-02-29T09:10:11Z",
		"2025-03-31T09:10:11Z":      "2025-02-28T09:10:11Z",
		"2026-01-01T01:00:00Z":      "2025-12-01T01:00:00Z",
		"2026-12-01T00:30:00+08:00": "2026-10-30T16:30:00Z",
	} {
		at, err := time.Parse(time.RFC3339, end)
		if err != nil {
			t.Fatal(err)
		}
		if got := usage.ReviewWindowStart(at).Format(time.RFC3339); got != want {
			t.Errorf("%s: got %s, want %s", end, got, want)
		}
	}
}

func TestPostgresRequestReviewPagesAndHistoricLookup(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	op := f.a.Installation.OperatorID
	key, customer, brand := uuid.NewString(), uuid.NewString(), uuid.NewString()
	if err := f.a.DB.Exec(`INSERT INTO usage_keys(id,customer_id,brand_id,name,prefix,token_hash,status,period,timezone,version,created_at,updated_at)
 VALUES(?,?,?,'review','fixture','fixture','active','month','UTC',1,now(),now())`, key, customer, brand).Error; err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	path := "/v1/operators/" + op + "/requests"
	add := func(id, operator string, at time.Time) {
		t.Helper()
		if err := f.a.DB.Exec(`INSERT INTO usage_requests(id, customer_id,operator_id,brand_id,ownership_version,key_id,business_key,fingerprint,model_id,operation,streaming,status,accepted_at,usage_deadline,window_start,estimate_atg,supply_holds,price_snapshot,candidates)
 VALUES(?,?,?,?,1,?,?,'fixture','fixture','chat',false,'free',?,?,?,0,'[]','{}','[]')`, id, customer, operator, brand, key, id, at, at, at).Error; err != nil {
			t.Fatal(err)
		}
	}
	for range 53 {
		add(uuid.NewString(), op, now.Add(-time.Hour))
	}
	old := uuid.NewString()
	oldAt := usage.ReviewWindowStart(now).Add(-time.Hour)
	if err := f.a.DB.Exec("SELECT tokenhub_create_month_partition('usage_requests', ?::date)", oldAt.Format("2006-01")+"-01").Error; err != nil {
		t.Fatal(err)
	}
	add(old, op, oldAt)
	foreign := uuid.NewString()
	add(foreign, uuid.NewString(), now.Add(-time.Hour))
	fetch := func(query string) map[string]any {
		status, page, _ := f.call(t, "GET", path+query, nil, "")
		mustOK(t, status, page)
		return page
	}
	first := fetch("")
	firstRows := first["items"].([]any)
	next, ok := first["next_cursor"].(string)
	if !ok || len(firstRows) != 50 {
		t.Fatal("missing first page or cursor", len(firstRows))
	}
	second := fetch("?cursor=" + url.QueryEscape(next))
	secondRows := second["items"].([]any)
	if len(secondRows) != 4 {
		t.Fatalf("second page contains %d", len(secondRows))
	}
	previous := ""
	for _, row := range append(firstRows, secondRows...) {
		id := row.(map[string]any)["id"].(string)
		if previous != "" && previous <= id {
			t.Fatal("unstable order", previous, id)
		}
		previous = id
	}
	for search, count := range map[string]int{old: 1, foreign: 1} {
		if rows := fetch("?q=" + search)["items"].([]any); len(rows) != count {
			t.Fatalf("lookup %s returned %d", search, len(rows))
		}
	}
	// The platform-wide technical view must not change exports or customer lookups.
	rows, err := f.a.Usage.OperationalRequests(t.Context(), nil, op, "", now.Add(-time.Hour*2), now, 100)
	if err != nil || len(rows) != 53 {
		t.Fatal("export scope changed", len(rows), err)
	}
	if err = f.a.DB.Exec("UPDATE usage_requests SET reason='estimated_usage' WHERE id=? AND accepted_at=?", foreign, now.Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	for _, filter := range []string{"metering_exception", "estimated_usage"} {
		rows := fetch("?status=" + filter)["items"].([]any)
		if len(rows) != 1 || rows[0].(map[string]any)["id"] != foreign {
			t.Fatalf("incorrect %s filter: %v", filter, rows)
		}
	}
}
