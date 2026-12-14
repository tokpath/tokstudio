package portal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
	"gorm.io/gorm"
)

const insertLegacyPartitionRequestSQL = `INSERT INTO usage_requests
 (id,customer_id,operator_id,brand_id,ownership_version,key_id,business_key,fingerprint,model_id,operation,streaming,status,
  accepted_at,usage_deadline,window_start,estimate_atg,supply_holds,price_snapshot,candidates)
 VALUES (?,?,?,?,1,?,?,'fp','model','chat',false,'accepted',?,?,?,1,'[]','{}','[]')`

const insertPartitionRequestSQL = `INSERT INTO usage_requests
 (id,customer_id,operator_id,brand_id,ownership_version,key_id,business_key,fingerprint,model_id,operation,streaming,status,
  accepted_at,usage_deadline,window_start,estimate_atg,price_snapshot,candidates)
 VALUES (?,?,?,?,1,?,?,'fp','model','chat',false,'accepted',?,?,?,1,'{}','[]')`

func TestPostgresUpgradeMonthlyPartitions(t *testing.T) {
	gdb := dbtest.New(t)
	ctx := context.Background()
	if err := db.Apply(gdb, beforeMonthlyPartitions(t)); err != nil {
		t.Fatal(err)
	}
	platform, buyer, brand, customer, key := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	request, attempt, hold, journal := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	cancelled, settled := uuid.NewString(), uuid.NewString()
	entry, event, source, commission := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	boundary := time.Now().UTC().AddDate(0, -4, 0)
	next := time.Date(boundary.Year(), boundary.Month(), 1, 0, 0, 0, 0, time.UTC)
	prior := next.Add(-time.Microsecond)

	if err := gdb.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO organization_brands(id,kind,name,owner_operator_id) VALUES (?,'official','Platform',?)`, brand, platform).Error; err != nil {
			return err
		}
		return tx.Exec(`INSERT INTO organization_operators(id,brand_id,parent_operator_id,kind,name,created_at)
 VALUES (?, ?, NULL, 'platform','Platform',?), (?, ?, ?, 'channel','Channel',?)`,
			platform, brand, prior, buyer, brand, platform, prior).Error
	}); err != nil {
		t.Fatal(err)
	}
	asset, control := uuid.NewString(), uuid.NewString()
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO ledger_accounts(id,operator_id,owner_id,purpose,unit,allow_negative,balance,held)
 VALUES (?, ?, ?, 'account','ATG',false,3,1), (?, ?, ?, 'control:test','ATG',true,-3,0)`, asset, buyer, customer, control, buyer, buyer).Error; err != nil {
			return err
		}
		if err := tx.Exec(`INSERT INTO ledger_journals(id,operator_id,business_key,kind,source_id,fingerprint,actor_id,reason,created_at)
 VALUES (?,?,'original','usage','original','fp','test','test',?)`, journal, buyer, prior).Error; err != nil {
			return err
		}
		return tx.Exec(`INSERT INTO ledger_entries(id,journal_id,account_id,unit,amount,balance_after,created_at)
 VALUES (?, ?, ?, 'ATG',3,3,?), (gen_random_uuid(), ?, ?, 'ATG',-3,-3,?)`,
			entry, journal, asset, prior, journal, control, prior).Error
	}); err != nil {
		t.Fatal(err)
	}
	mustPartitionExec(t, gdb, `INSERT INTO ledger_holds(id,operator_id,business_key,fingerprint,purpose,status,expires_at,created_at)
 VALUES (?, ?, 'hold','fp','model','active',clock_timestamp()+interval '1 day',?)`, hold, buyer, prior)
	mustPartitionExec(t, gdb, `INSERT INTO ledger_hold_allocations(hold_id,account_id,amount) VALUES (?,?,1)`, hold, asset)
	mustPartitionExec(t, gdb, `INSERT INTO usage_keys(id,customer_id,brand_id,name,prefix,token_hash,status,period,timezone,version,created_at,updated_at)
 VALUES (?,?,?,'key','test','unique-hash','active','lifetime','UTC',1,?,?)`, key, customer, brand, prior, prior)

	mustPartitionExec(t, gdb, insertLegacyPartitionRequestSQL, request, customer, buyer, brand, key, "unchanged", prior, next, prior)
	mustPartitionExec(t, gdb, insertLegacyPartitionRequestSQL, cancelled, customer, buyer, brand, key, "historic-cancellation", prior, next, prior)
	mustPartitionExec(t, gdb, "UPDATE usage_requests SET status='cancelled', reason='request_cancelled_before_dispatch', cancel_requested=true WHERE id=?", cancelled)
	mustPartitionExec(t, gdb, insertLegacyPartitionRequestSQL, settled, customer, buyer, brand, key, "historic-charge", prior, next, prior)
	mustPartitionExec(t, gdb, "UPDATE usage_requests SET status='completed', actual_atg=1, charged_atg=1, completed_at=? WHERE id=?", prior, settled)
	mustPartitionExec(t, gdb, `INSERT INTO usage_attempts(id,request_id,upstream_id,provider_id,definition,state,started_at,reported_cost_currency,reported_cost_amount)
 VALUES (?,?,'upstream','provider','{}','completed',?,'EUR',0.125)`, attempt, request, next)
	mustPartitionExec(t, gdb, `INSERT INTO usage_results(request_id,content_type,object_key,digest,state,expires_at,created_at)
 VALUES (?,'application/json','retained-result','test','ready',?,?)`, request, next.Add(time.Hour), next)
	const insertSettlement = `INSERT INTO cooperation_procurement_settlements
 (request_id,buyer_id,hold_id,actual,deducted,shortfall,cost_money,source_allocations,created_at,supplier_id)
 VALUES (?,?,?,1,1,0,0.125,'[]',?,?)`
	mustPartitionExec(t, gdb, insertSettlement, request, buyer, hold, next, platform)

	const insertConfirmation = `INSERT INTO incentives_confirmation_events
 (id,source_event_id,operator_id,customer_id,order_id,kind,paid_money,policy_id,occurred_at,source_occurred_at,confirm_at,status,fingerprint)
 VALUES (?,?,?,?,?,'usage',2,(SELECT id FROM incentives_policies WHERE operator_id=? AND version=0),?,?,?,'pending','original')`
	order := uuid.NewString()
	mustPartitionExec(t, gdb, insertConfirmation, event, source, buyer, customer, order, buyer, prior, prior, next)
	const insertCommission = `INSERT INTO incentives_commission_entries
 (id,event_id,operator_id,order_id,beneficiary_id,hop,amount_money,status,confirm_at,created_at)
 VALUES (?,?,?,?,?,1,0.125,'frozen',?,?)`
	mustPartitionExec(t, gdb, insertCommission, commission, event, buyer, order, customer, next, prior)
	mustPartitionExec(t, gdb, `INSERT INTO incentives_commission_bases(event_id,order_id,beneficiary_id,hop,base_money)
 VALUES (?,?,?,1,2)`, event, order, customer)

	if err := db.Apply(gdb, migrationsBefore(t, map[string]string{"usage": "0020_drop_request_cancel_flag.sql"})); err != nil {
		t.Fatal(err)
	}
	var wasRequested bool
	if err := gdb.Raw("SELECT cancel_requested FROM usage_requests WHERE id=? AND accepted_at=?", cancelled, prior).Scan(&wasRequested).Error; err != nil || !wasRequested {
		t.Fatalf("pre-upgrade cancellation flag missing in the partition: %v, %v", wasRequested, err)
	}
	// Prove the constraints and late corrections on the last legacy schema
	// before retiring the old procurement and commission tables.
	current := time.Now().UTC()
	partitionSQLState(t, "23505", gdb.Exec(insertSettlement, request, buyer, nil, current, platform).Error)
	partitionSQLState(t, "23505", gdb.Exec(insertSettlement, uuid.NewString(), buyer, hold, current, platform).Error)
	partitionSQLState(t, "23505", gdb.Exec(insertConfirmation, uuid.NewString(), source, buyer, customer, order, buyer, next, next, next).Error)
	partitionSQLState(t, "23505", gdb.Exec(insertCommission, uuid.NewString(), event, buyer, order, customer, next, next).Error)
	partitionSQLState(t, "23514", gdb.Exec("UPDATE incentives_confirmation_events SET paid_money=3 WHERE id=?", event).Error)
	mustPartitionExec(t, gdb, "UPDATE incentives_confirmation_events SET status='confirmed' WHERE id=?", event)

	lateEvent := uuid.NewString()
	mustPartitionExec(t, gdb, `INSERT INTO incentives_confirmation_events
 (id,source_event_id,operator_id,customer_id,order_id,kind,paid_money,policy_id,occurred_at,source_occurred_at,confirm_at,status,fingerprint,original_event_id)
 SELECT ?,gen_random_uuid(),operator_id,customer_id,order_id,'correction',-1,policy_id,?,?,confirm_at,'pending','correction',id
 FROM incentives_confirmation_events WHERE id=?`, lateEvent, next, next, event)
	mustPartitionExec(t, gdb, `INSERT INTO incentives_commission_funding_lots
 (entry_id,operator_id,original_operator_id,customer_id,amount_money,created_at) VALUES (?,?,?,?,0.125,?)`, commission, buyer, buyer, customer, next)
	if err := db.Apply(gdb, AllMigrations()); err != nil {
		t.Fatal(err)
	}
	if err := db.Readiness(ctx, gdb, AllMigrations()); err != nil {
		t.Fatal(err)
	}
	var legacyColumns int64
	if err := gdb.Raw(`SELECT count(*) FROM pg_attribute
 WHERE attrelid IN (SELECT relid FROM pg_partition_tree('usage_requests'))
 AND attname='cancel_requested' AND NOT attisdropped`).Scan(&legacyColumns).Error; err != nil || legacyColumns != 0 {
		t.Fatalf("request cancellation flag survived on %d tables: %v", legacyColumns, err)
	}
	var historicalStatus string
	if err := gdb.Raw(`SELECT status || ':' || reason FROM usage_requests WHERE id=? AND accepted_at=?`, cancelled, prior).Scan(&historicalStatus).Error; err != nil || historicalStatus != "cancelled:request_cancelled_before_dispatch" {
		t.Fatalf("historical cancellation status changed: %q, %v", historicalStatus, err)
	}
	var charged ledger.Decimal
	if err := gdb.Raw("SELECT charged_atg FROM usage_requests WHERE id=? AND accepted_at=? AND status='completed'", settled, prior).Scan(&charged).Error; err != nil || charged.Cmp(ledger.FromInt64(1)) != 0 {
		t.Fatalf("historical charge changed: %s, %v", charged, err)
	}

	for _, row := range []struct {
		table, column, id string
		at                time.Time
	}{
		{"usage_requests", "id", request, prior},
		{"usage_attempts", "id", attempt, prior},
		{"ledger_entries", "id", entry, prior},
		{"ledger_journals", "id", journal, prior},
		{"ledger_holds", "id", hold, prior},
		{"ledger_hold_allocations", "hold_id", hold, prior},
	} {
		var got string
		err := gdb.Table(row.table).Select("tableoid::regclass::text").Where(row.column+"=?", row.id).Scan(&got).Error
		if expected := row.table + "_" + row.at.Format("2006_01"); err != nil || got != expected {
			t.Fatalf("%s: partition %q, want %q, error %v", row.table, got, expected, err)
		}
	}
	var saved bool
	if err := gdb.Raw(`SELECT to_regclass('incentives_commission_entries') IS NULL
 AND to_regclass('cooperation_procurement_settlements') IS NULL
 AND EXISTS(SELECT 1 FROM history_events WHERE kind='usage_cost' AND parent_ref=? AND amount=0.125 AND quantity=1)
 AND EXISTS(SELECT 1 FROM history_commissions WHERE event_id=? AND entry_id=? AND operator_id=? AND basis=2 AND amount=0.125 AND status='frozen')
 AND EXISTS(SELECT 1 FROM history_events WHERE source_key=? AND amount=-1)`, request, event, commission, buyer, lateEvent).Row().Scan(&saved); err != nil || !saved {
		t.Fatalf("historical procurement, commission or correction lost: %v", err)
	}
	var budget, cost string
	if err := gdb.Raw("SELECT held_atg::text FROM usage_key_budget_totals WHERE key_id=? AND bucket_start='-infinity'", key).Scan(&budget).Error; err != nil || budget != "1.000000000000000000" {
		t.Fatalf("budget copied or lost: %q, %v", budget, err)
	}
	if err := gdb.Raw("SELECT amount::text FROM history_events WHERE kind='supplier_charge' AND source_key=? AND parent_ref=? AND currency='EUR' AND operator_id=?", attempt, request, platform).Scan(&cost).Error; err != nil || cost != "0.125" {
		t.Fatalf("late cost copied or lost: %q, %v", cost, err)
	}
	if err := gdb.Raw(`SELECT count(*)=0 FROM information_schema.columns WHERE table_schema=current_schema()
		AND ((table_name='usage_requests' AND column_name='supply_holds') OR
		(table_name='usage_attempts' AND column_name LIKE '%cost%'))`).Row().Scan(&saved); err != nil || !saved {
		t.Fatal("obsolete per-call procurement or cost fields still active", err)
	}
	partitionSQLState(t, "23505", gdb.Exec(insertPartitionRequestSQL, uuid.NewString(), customer, buyer, brand, key, "unchanged", next, next.Add(time.Hour), next).Error)
	partitionSQLState(t, "23503", gdb.Exec(`INSERT INTO usage_attempts
 (id,request_id,upstream_id,provider_id,definition,state,started_at,request_accepted_at)
 VALUES (gen_random_uuid(),?,'upstream','provider','{}','pending',?,?)`, request, next, next).Error)
	partitionSQLState(t, "23503", gdb.Exec("DELETE FROM usage_requests WHERE id=?", request).Error)
	j, err := ledger.New(gdb).Post(ctx, nil, ledger.Posting{OperatorID: buyer, BusinessKey: "after-upgrade",
		Kind: "usage_reversal", SourceID: request, ActorID: "test", Reason: "reverse", OriginalID: &journal,
		Lines: []ledger.Line{{AccountID: asset, Amount: ledger.FromInt64(1)}, {AccountID: control, Amount: ledger.FromInt64(-1)}}})
	if err != nil {
		t.Fatal(err)
	}
	if j.OriginalID == nil || *j.OriginalID != journal {
		t.Fatalf("original journal lost: %+v", j)
	}

	concurrent := make(chan error, 2)
	for _, acceptedAt := range []time.Time{prior, next} {
		go func() {
			concurrent <- gdb.Exec(insertPartitionRequestSQL, uuid.NewString(), customer, buyer, brand, key, "concurrent", acceptedAt, acceptedAt.Add(time.Hour), acceptedAt).Error
		}()
	}
	firstErr, secondErr := <-concurrent, <-concurrent
	if firstErr != nil && secondErr == nil {
		firstErr, secondErr = secondErr, firstErr
	}
	if firstErr != nil {
		t.Fatalf("neither concurrent insert won: %v, %v", firstErr, secondErr)
	}
	partitionSQLState(t, "23505", secondErr)

	assertMonthlyLookupPlan(t, gdb, "ledger_journals", prior, "SELECT id FROM ledger_journals WHERE id=? AND created_at=(SELECT created_at FROM ledger_journal_identities WHERE id=?)", journal, journal)
	assertMonthlyLookupPlan(t, gdb, "ledger_holds", prior, "SELECT id FROM ledger_holds WHERE id=? AND created_at=(SELECT created_at FROM ledger_hold_identities WHERE id=?)", hold, hold)
	partitionSQLState(t, "23505", gdb.Exec(`INSERT INTO ledger_journals(id,operator_id,business_key,kind,source_id,fingerprint,actor_id,reason)
 SELECT gen_random_uuid(),operator_id,business_key,kind,source_id,fingerprint,actor_id,reason FROM ledger_journals WHERE id=?`, journal).Error)
	partitionSQLState(t, "23505", gdb.Exec(`INSERT INTO ledger_holds(id,operator_id,business_key,purpose,status,fingerprint,expires_at)
 SELECT gen_random_uuid(),operator_id,business_key,purpose,status,fingerprint,expires_at FROM ledger_holds WHERE id=?`, hold).Error)
	assertMonthlyLookupPlan(t, gdb, "usage_attempts", prior,
		"SELECT id FROM usage_attempts WHERE request_id=? AND request_accepted_at=?", request, prior)
}

type monthlyLookupPlanNode struct {
	Table string                  `json:"Relation Name"`
	Loops int                     `json:"Actual Loops"`
	Rows  int                     `json:"Actual Rows"`
	Plans []monthlyLookupPlanNode `json:"Plans"`
}

func (p monthlyLookupPlanNode) scannedPartitions(parent string) []string {
	var tables []string
	if p.Loops > 0 && strings.HasPrefix(p.Table, parent+"_") {
		tables = append(tables, p.Table)
	}
	for _, plan := range p.Plans {
		tables = append(tables, plan.scannedPartitions(parent)...)
	}
	return tables
}

func assertMonthlyLookupPlan(t *testing.T, gdb *gorm.DB, parent string, at time.Time, query string, args ...any) {
	t.Helper()
	var planJSON string
	if err := gdb.Raw("EXPLAIN (ANALYZE, COSTS OFF, FORMAT JSON) "+query, args...).Scan(&planJSON).Error; err != nil {
		t.Fatal(err)
	}
	var plan []struct {
		Plan          monthlyLookupPlanNode
		ExecutionTime float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal([]byte(planJSON), &plan); err != nil || len(plan) != 1 {
		t.Fatalf("invalid execution plan: %s, %v", planJSON, err)
	}
	tables := plan[0].Plan.scannedPartitions(parent)
	want := parent + "_" + at.Format("2006_01")
	if len(tables) != 1 || tables[0] != want || plan[0].Plan.Rows != 1 {
		t.Fatalf("expected one row from %s: %s", want, planJSON)
	}
	t.Logf("lookup scanned %s, %d row, %.3f ms execution", want, plan[0].Plan.Rows, plan[0].ExecutionTime)
}

func TestPostgresPrepareMonthlyPartitions(t *testing.T) {
	gdb := dbtest.New(t)
	ctx := context.Background()
	if err := db.Apply(gdb, AllMigrations()); err != nil {
		t.Fatal(err)
	}
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL TIME ZONE 'Asia/Shanghai'").Error; err != nil {
			return err
		}
		return db.EnsureMonthlyPartitions(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	var count int64
	err := gdb.Raw(`SELECT count(*) FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relispartition
 AND relname IN (SELECT parent||to_char(date_trunc('month',clock_timestamp() AT TIME ZONE 'UTC')+interval '2 months','_YYYY_MM')
 FROM unnest(ARRAY['usage_requests','usage_attempts','ledger_entries','ledger_hold_allocations',
        'ledger_journals','ledger_holds','atg_orders','atg_commissions']) parent)`).Scan(&count).Error
	if err != nil || count != 8 {
		t.Fatalf("future UTC month: %d partitions, %v", count, err)
	}
}

func TestPostgresConcurrentMonthlyRequestAndAttemptWrites(t *testing.T) {
	gdb := dbtest.New(t)
	if err := db.Apply(gdb, AllMigrations()); err != nil {
		t.Fatal(err)
	}

	const clientCount, requestsPerClient = 8, 10
	type caller struct{ key, customer string }
	callers := make([]caller, 0, clientCount)
	op, brand := uuid.NewString(), uuid.NewString()
	now := time.Now().UTC()
	next := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	prior := next.Add(-time.Microsecond)
	for range clientCount {
		client := caller{key: uuid.NewString(), customer: uuid.NewString()}
		mustPartitionExec(t, gdb, `INSERT INTO usage_keys(id,customer_id,brand_id,name,prefix,token_hash,status,period,timezone,version,created_at,updated_at)
 VALUES (?,?,?,'test key','test',?,'active','lifetime','UTC',1,?,?)`, client.key, client.customer, brand, uuid.NewString(), prior, prior)
		callers = append(callers, client)
	}

	start := time.Now()
	outcomes := make(chan error, clientCount)
	for _, client := range callers {
		go func() {
			for requestNo := range requestsPerClient {
				at := prior
				if requestNo%2 == 1 {
					at = next
				}
				id, attempt := uuid.NewString(), uuid.NewString()
				err := gdb.Transaction(func(tx *gorm.DB) error {
					if err := tx.Exec(insertPartitionRequestSQL, id, client.customer, op, brand, client.key,
						fmt.Sprintf("normal-%d", requestNo), at, at.Add(15*time.Minute), at).Error; err != nil {
						return err
					}
					return tx.Exec(`INSERT INTO usage_attempts
 (id,request_id,upstream_id,provider_id,definition,state,started_at,request_accepted_at)
 VALUES (?,?,'upstream','provider','{}','dispatching',?,?)`, attempt, id, at.Add(time.Second), at).Error
				})
				if err != nil {
					outcomes <- err
					return
				}
			}
			outcomes <- nil
		}()
	}
	for range clientCount {
		if err := <-outcomes; err != nil {
			t.Error(err)
		}
	}
	elapsed := time.Since(start)

	var written []struct {
		RequestPartition, AttemptPartition string
		Requests, Attempts                 int
	}
	err := gdb.Raw(`SELECT r.tableoid::regclass::text AS request_partition,a.tableoid::regclass::text AS attempt_partition,
 count(DISTINCT r.id) AS requests,count(DISTINCT a.id) AS attempts
 FROM usage_requests r JOIN usage_attempts a ON a.request_id=r.id AND a.request_accepted_at=r.accepted_at
 GROUP BY r.tableoid,a.tableoid ORDER BY request_partition`).Scan(&written).Error
	if err != nil || len(written) != 2 {
		t.Fatalf("expected two request/attempt month pairs, got %+v, %v", written, err)
	}
	for i, at := range []time.Time{prior, next} {
		row := written[i]
		suffix := at.Format("2006_01")
		if row.RequestPartition != "usage_requests_"+suffix || row.AttemptPartition != "usage_attempts_"+suffix ||
			row.Requests != clientCount*requestsPerClient/2 || row.Attempts != row.Requests {
			t.Fatalf("unexpected counts in %s: %+v", suffix, row)
		}
		t.Logf("%s: %d unique requests and %d unique attempts", suffix, row.Requests, row.Attempts)
	}
	t.Logf("%d clients committed %d request-and-attempt transactions in %s", clientCount, clientCount*requestsPerClient, elapsed)
}

func beforeMonthlyPartitions(t *testing.T) []db.ModuleMigrations {
	t.Helper()
	return migrationsBefore(t, map[string]string{
		"usage":       "0016_attempt_request_time.sql",
		"ledger":      "0010_hold_allocation_time.sql",
		"incentives":  "0020_commission_basis_time.sql",
		"cooperation": "0017_procurement_settlement_locator.sql",
		"portal":      "0090_monthly_partition_support.sql",
	})
}

func migrationsBefore(t *testing.T, first map[string]string) []db.ModuleMigrations {
	t.Helper()
	modules := AllMigrations()
	for i := range modules {
		module := &modules[i]
		boundary, needed := first[module.Module]
		if !needed {
			boundary, needed = map[string]string{"ledger": "0012", "usage": "0023", "operations": "0022", "incentives": "0024", "atg": "0004", "transition": "0001"}[module.Module]
		}
		if !needed {
			continue
		}
		files, err := fs.ReadDir(module.FS, ".")
		if err != nil {
			t.Fatal(err)
		}
		legacy := fstest.MapFS{}
		for _, file := range files {
			name := file.Name()
			if name >= boundary {
				break
			}
			if file.IsDir() {
				continue
			}
			content, err := fs.ReadFile(module.FS, name)
			if err != nil {
				t.Fatal(err)
			}
			legacy[name] = &fstest.MapFile{Data: content}
		}
		module.FS = legacy
	}
	return modules
}

func mustPartitionExec(t *testing.T, gdb *gorm.DB, query string, args ...any) {
	t.Helper()
	if err := gdb.Exec(query, args...).Error; err != nil {
		t.Fatal(err)
	}
}

func partitionSQLState(t *testing.T, want string, err error) {
	t.Helper()
	var pg *pgconn.PgError
	if !errors.As(err, &pg) || pg.Code != want {
		t.Fatalf("PostgreSQL SQLSTATE %q, got %v", want, err)
	}
}
