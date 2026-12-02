package usage

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPostgresPlatformUsageExportSupportsFullPageAndSeparateCosts(t *testing.T) {
	f := setup(t, "100", nil)
	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := sqlDB.Conn(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = conn.Raw(func(driverConn any) error {
		pg, ok := driverConn.(*stdlib.Conn)
		if !ok {
			return fmt.Errorf("expected a pgx connection, got %T", driverConn)
		}
		t.Logf("pgx query mode: %s", pg.Conn().Config().DefaultQueryExecMode)
		return nil
	})
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	from := time.Now().UTC().Truncate(time.Microsecond)
	to := from.Add(time.Minute)
	if err := f.db.Exec(`INSERT INTO usage_requests
 (id,customer_id,operator_id,brand_id,ownership_version,key_id,source,business_key,fingerprint,model_id,operation,streaming,status,
  accepted_at,usage_deadline,window_start,estimate_atg,supply_holds,price_snapshot,candidates)
 SELECT gen_random_uuid(),?,?,?,1,?,'api','bulk-'||n,'synthetic','public-model','chat',false,'completed',
  ?::timestamptz+n*interval '1 microsecond',?::timestamptz,?,0,'[]','{}','[]'
 FROM generate_series(1,100001) n`, f.customer, f.operator, f.brand, f.key.Key.ID, from, to, from).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Exec(`INSERT INTO usage_attempts
 (id,request_id,request_accepted_at,upstream_id,provider_id,definition,state,started_at,
  reference_cost_currency,reference_cost_amount,reported_cost_currency,reported_cost_amount)
 SELECT gen_random_uuid(),r.id,r.accepted_at,'fixture','fixture','{}','completed',r.accepted_at,
  CASE WHEN v.reference IS NULL THEN '' ELSE 'USD' END,v.reference,v.currency,v.reported
 FROM usage_requests r CROSS JOIN (VALUES (0.02,'USD',0.10),(0.03,'USD',0.05),(NULL,'EUR',1.20)) v(reference,currency,reported)
 WHERE r.key_id=? AND r.business_key IN ('bulk-32766','bulk-100000','bulk-100001')`, f.key.Key.ID).Error; err != nil {
		t.Fatal(err)
	}
	amounts := func(values []modelruntime.Money) []string {
		out := make([]string, len(values))
		for i, v := range values {
			out[i] = v.Currency + ":" + ledger.MustDecimal(v.Amount).String()
		}
		return out
	}
	for _, sample := range []struct{ limit, costRows int }{{32766, 1}, {100000, 2}} {
		t.Run(fmt.Sprint(sample.limit), func(t *testing.T) {
			rows, err := f.s.OperationalRequests(f.ctx, nil, f.operator, "", from, to, sample.limit)
			if err != nil || len(rows) != sample.limit {
				t.Fatalf("export returned %d / %d requests: %v", len(rows), sample.limit, err)
			}
			var costRows int
			for _, r := range rows {
				if len(r.SupplierReferenceCosts) == 0 && len(r.SupplierReportedCosts) == 0 {
					continue
				}
				costRows++
				if !slices.Equal(amounts(r.SupplierReferenceCosts), []string{"USD:0.05"}) ||
					!slices.Equal(amounts(r.SupplierReportedCosts), []string{"EUR:1.2", "USD:0.15"}) {
					t.Fatalf("request costs lost an independent source or currency: %+v", r)
				}
			}
			if costRows != sample.costRows {
				t.Fatalf("found costs for %d selected requests, want %d", costRows, sample.costRows)
			}
		})
	}
}
