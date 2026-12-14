package portal

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

func TestPostgresOpenAPIUsageKeepsKeyHistoryAndSeparatesOperatorScope(t *testing.T) {
	f := setupPortal(t)
	ctx := t.Context()
	op, actor := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	old, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{
		ActorStaffID: actor, ParentOperatorID: op, Kind: organization.Channel, Name: "Previous channel",
	})
	if err != nil {
		t.Fatal(err)
	}
	var registered organization.RegistrationResult
	if err := f.a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		registered, err = f.a.Organization.CreatePartnerCustomer(ctx, tx, op, actor, uuid.NewString(), "Usage fixture", nil, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	customer, brand := registered.Customer.ID, registered.Customer.BrandID
	newKey := func(name string) usage.KeySecret {
		t.Helper()
		key, err := f.a.Usage.CreateKey(ctx, customer, uuid.NewString(), usage.KeyInput{Name: name, Period: ledger.Month, Timezone: "UTC"})
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	first, second := newKey("First key"), newKey("Other key")
	var now time.Time
	if err := f.a.DB.WithContext(ctx).Raw("SELECT clock_timestamp()").Row().Scan(&now); err != nil {
		t.Fatal(err)
	}
	addUsage := func(key usage.Key, accountBrand, operator string, source usage.RequestSource, at time.Time, finished bool) string {
		t.Helper()
		row := usage.Request{
			ID: uuid.NewString(), CustomerID: key.CustomerID, OperatorID: operator, BrandID: accountBrand, OwnershipVersion: 1,
			KeyID: key.ID, Source: source, BusinessKey: uuid.NewString(), Fingerprint: "usage-query-fixture",
			ModelID: "model-in-use", Operation: modelruntime.Chat, Status: "awaiting_usage",
			AcceptedAt: at, UsageDeadline: at.Add(time.Minute), WindowStart: at,
			PriceSnapshot: json.RawMessage("{}"), Candidates: json.RawMessage("[]"),
		}
		if finished {
			row.Status = "completed"
			completed := at.Add(time.Second)
			row.CompletedAt = &completed
			row.ChargedATG = ledger.MustDecimal("1.25")
			row.ActualATG = row.ChargedATG
			row.CorrectedATG = ledger.MustDecimal("0.25")
			row.CorrectedChargedATG = row.CorrectedATG
			row.Settlement = json.RawMessage(`{"procurement":[{"private_cost":"1"}],"usage":{"reliable":true,"evidence":{"secret":"must-not-leak"},"measurements":[{"component":"input","unit":"token","quantity":1000,"supplier":"hidden"},{"component":"output","unit":"token","quantity":"-2"},{"component":"private","unit":"provider","quantity":"1"}]}}`)
		}
		if err := f.a.DB.WithContext(ctx).Create(&row).Error; err != nil {
			t.Fatal(err)
		}
		return row.ID
	}
	historic := addUsage(first.Key, brand, old.Operator.ID, usage.SourcePlayground, now.Add(-2*time.Minute), true)
	current := addUsage(first.Key, brand, op, usage.SourceAPI, now.Add(-time.Minute), false)
	addUsage(second.Key, brand, op, usage.SourceAPI, now.Add(-time.Second), false)
	addUsage(first.Key, uuid.NewString(), op, usage.SourceAPI, now.Add(-500*time.Millisecond), false)

	get := func(secret, query string, expected int) (http.Header, map[string]any) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, f.server.URL+"/v1/usage"+query, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+secret)
		response, err := f.client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var body map[string]any
		if err := json.NewDecoder(response.Body).Decode(&body); err != nil || response.StatusCode != expected {
			t.Fatalf("GET usage: %d, %+v, %v", response.StatusCode, body, err)
		}
		return response.Header, body
	}
	header, firstPage := get(first.Secret, "?limit=1", 200)
	items := firstPage["items"].([]any)
	if len(items) != 1 || header.Get("X-Request-ID") == "" {
		t.Fatalf("first page: %+v", firstPage)
	}
	pending := items[0].(map[string]any)
	if pending["model_request_id"] != current || pending["charged_atg"] != nil || pending["net_charged_atg"] != nil || pending["corrected_charged_atg"] != nil || pending["measurements"] != nil {
		t.Fatalf("unexpected in-flight usage: %+v", pending)
	}
	cursor := firstPage["next_cursor"].(string)
	cursorQuery := "?limit=1&cursor=" + url.QueryEscape(cursor)
	_, invalidScope := get(second.Secret, cursorQuery, 400)
	if invalidScope["error"].(map[string]any)["code"] != "invalid_cursor" {
		t.Fatalf("another Key used the cursor: %+v", invalidScope)
	}
	encoded, tag, _ := strings.Cut(cursor, ".")
	payload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	tamperedPayload := strings.Replace(string(payload), current, historic, 1)
	if tamperedPayload == string(payload) {
		t.Fatal("cursor fixture lacked the prior record ID")
	}
	tampered := base64.RawURLEncoding.EncodeToString([]byte(tamperedPayload)) + "." + tag
	_, invalidCursor := get(first.Secret, "?limit=1&cursor="+url.QueryEscape(tampered), 400)
	if invalidCursor["error"].(map[string]any)["code"] != "invalid_cursor" {
		t.Fatalf("modified cursor payload was accepted: %+v", invalidCursor)
	}
	from := usage.ReviewWindowStart(now).Add(-time.Second).Format(time.RFC3339Nano)
	_, invalidWindow := get(first.Secret, "?from="+url.QueryEscape(from), 400)
	if invalidWindow["error"].(map[string]any)["code"] != "invalid_params" {
		t.Fatalf("out-of-window request was reinterpreted: %+v", invalidWindow)
	}
	rangeFrom := url.QueryEscape(now.Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano))
	rangeTo := url.QueryEscape(now.Add(-time.Minute).UTC().Format(time.RFC3339Nano))
	_, halfOpen := get(first.Secret, "?from="+rangeFrom+"&to="+rangeTo, 200)
	onlyHistoric := halfOpen["items"].([]any)
	if len(onlyHistoric) != 1 || onlyHistoric[0].(map[string]any)["model_request_id"] != historic {
		t.Fatalf("query must include from and exclude to: %+v", halfOpen)
	}
	rotated, err := f.a.Usage.ResetKey(ctx, customer, first.Key.ID, uuid.NewString(), first.Key.Version)
	if err != nil || rotated.Key.ID != first.Key.ID {
		t.Fatal("rotated key: ", err)
	}
	_, finalPage := get(rotated.Secret, cursorQuery, 200)
	items = finalPage["items"].([]any)
	if len(items) != 1 || finalPage["next_cursor"] != nil {
		t.Fatalf("unexpected final page: %+v", finalPage)
	}
	final := items[0].(map[string]any)
	if final["model_request_id"] != historic || final["charged_atg"] != "1.25" || final["corrected_charged_atg"] != "0.25" || final["net_charged_atg"] != "1" {
		t.Fatalf("old Key usage or corrected amounts missing: %+v", final)
	}
	measurements := final["measurements"].([]any)
	if len(measurements) != 2 || measurements[0].(map[string]any)["quantity"] != "1000" || measurements[1].(map[string]any)["quantity"] != nil || len(measurements[0].(map[string]any)) != 3 {
		t.Fatalf("measurement whitelist or decimal validation failed: %+v", measurements)
	}
	caller := partnerCaller{ID: actor, OperatorID: op, BrandID: brand}
	resolve := func(ctx context.Context, id, external string) (string, error) {
		row, _, err := f.a.resolvePartnerCustomer(ctx, nil, caller, partnerCustomerSelector{CustomerID: id, ExternalUserID: external})
		return row.ID, err
	}
	params, err := json.Marshal(map[string]string{"customer_id": customer, "key_id": first.Key.ID})
	if err != nil {
		t.Fatal(err)
	}
	listed, err := f.a.partnerUsageList(ctx, op, params, resolve)
	if err != nil {
		t.Fatal(err)
	}
	itemsOfOperator := listed.(gin.H)["items"].([]gin.H)
	if len(itemsOfOperator) != 1 || itemsOfOperator[0]["model_request_id"] != current {
		t.Fatalf("operator saw a different ownership, brand or Key: %+v", itemsOfOperator)
	}

	// A retail Key outside the integration pool must work for its holder
	// without becoming visible through either partner query.
	pool := createFlagTestPool(t, f, "Separate pool")
	if err := f.a.Catalog.SetPoolListing(ctx, op, pool, true, 0); err != nil {
		t.Fatal(err)
	}
	separate, err := f.a.Usage.CreateKey(ctx, customer, uuid.NewString(), usage.KeyInput{Name: "Separate", PoolID: pool, Period: ledger.Month, Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	own := addUsage(separate.Key, brand, op, usage.SourceAPI, now.Add(-time.Second), true)
	if _, holder := get(separate.Secret, "", 200); len(holder["items"].([]any)) != 1 || holder["items"].([]any)[0].(map[string]any)["model_request_id"] != own {
		t.Fatal("retail key missing its own usage")
	}
	for _, k := range []string{"", separate.Key.ID} {
		p := map[string]string{"customer_id": customer}
		n := 2
		if k != "" {
			p["key_id"], n = k, 0
		}
		raw, _ := json.Marshal(p)
		result, err := f.a.partnerUsageList(ctx, op, raw, resolve)
		if err != nil {
			t.Fatal(err)
		}
		if len(result.(gin.H)["items"].([]gin.H)) != n {
			t.Fatal("partner saw activity from outside the integration pool")
		}
	}

	// Keep the real HTTP cursor and partner decoder in the test. Two calls
	// share a timestamp, and the third is one microsecond into the prior
	// partition. Both surfaces should return the same identities in order.
	monthly := newKey("UTC reporting")
	now = now.UTC()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	before := start.Add(-time.Microsecond)
	last := addUsage(monthly.Key, brand, op, usage.SourceAPI, before, true)
	want := []string{addUsage(monthly.Key, brand, op, usage.SourceAPI, start, true), addUsage(monthly.Key, brand, op, usage.SourcePlayground, start, true), last}
	if want[0] < want[1] {
		want[0], want[1] = want[1], want[0]
	}
	// Capture just the two SELECTs submitted to PostgreSQL and inspect
	// their plans. The bound IDs and values never go to the test log.
	type statement struct {
		sql    string
		values []any
	}
	plans := make(chan statement, 2)
	if err := f.a.DB.Callback().Row().After("gorm:row").Register("test:month_plan", func(q *gorm.DB) {
		text := q.Statement.SQL.String()
		if strings.Contains(text, " AS measurements") && strings.Contains(text, "usage_requests") {
			select {
			case plans <- statement{text, append([]any(nil), q.Statement.Vars...)}:
			default:
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	db, err := f.a.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	assertPlan := func() {
		t.Helper()
		select {
		case captured := <-plans:
			var plan []byte
			if err := db.QueryRowContext(ctx, "EXPLAIN (FORMAT JSON) "+captured.sql, captured.values...).Scan(&plan); err != nil {
				t.Fatal(err)
			}
			tables := regexp.MustCompile(`"Relation Name": "usage_requests_([0-9]{4}_[0-9]{2})"`).FindAllSubmatch(plan, -1)
			if len(tables) != 2 || !bytes.Contains(plan, []byte("usage_requests_"+before.Format("2006_01"))) || !bytes.Contains(plan, []byte("usage_requests_"+start.Format("2006_01"))) {
				t.Fatalf("expected the adjacent monthly partitions, got %q", tables)
			}
		default:
			t.Fatal("no usage query captured")
		}
	}
	clientCursor, partnerCursor := "", ""
	for index, id := range want {
		query := "?limit=1"
		input := map[string]any{"customer_id": customer, "key_id": monthly.Key.ID, "limit": 1}
		if index > 0 {
			if clientCursor == "" || partnerCursor == "" {
				t.Fatal("missing next page")
			}
			query += "&cursor=" + url.QueryEscape(clientCursor)
			input["cursor"] = partnerCursor
		}
		_, client := get(monthly.Secret, query, 200)
		if index == 0 {
			assertPlan()
		}
		body, _ := json.Marshal(input)
		listed, err := f.a.partnerUsageList(ctx, op, body, resolve)
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			assertPlan()
		}
		var partner map[string]any
		wire, err := json.Marshal(listed)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(wire, &partner); err != nil {
			t.Fatal(err)
		}
		for _, response := range []map[string]any{client, partner} {
			rows := response["items"].([]any)
			if len(rows) != 1 {
				t.Fatal("unexpected page size", len(rows))
			}
			row := rows[0].(map[string]any)
			if row["model_request_id"] != id || row["charged_atg"] != "1.25" || row["corrected_charged_atg"] != "0.25" || row["net_charged_atg"] != "1" {
				t.Fatalf("wrong order or correction on page %d", index+1)
			}
		}
		clientCursor, _ = client["next_cursor"].(string)
		partnerCursor, _ = partner["next_cursor"].(string)
	}
	if clientCursor != "" || partnerCursor != "" {
		t.Fatal("unexpected continuation after last row")
	}
	t.Log("3 records, two tied timestamps, model Key and operator 3 pages each, gross 1.25, correction 0.25, net 1; both SELECT plans only visit", before.Format("2006_01"), start.Format("2006_01"))
}
