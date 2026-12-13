package usage

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
)

func TestPostgresPlatformUsageExportSupportsFullPage(t *testing.T) {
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
	for _, limit := range []int{32766, 100000} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			rows, err := f.s.OperationalRequests(f.ctx, nil, f.operator, "", from, to, limit)
			if err != nil || len(rows) != limit {
				t.Fatalf("export returned %d/%d: %v", len(rows), limit, err)
			}
			if !rows[0].AcceptedAt.Equal(from.Add(time.Microsecond)) || !rows[limit-1].AcceptedAt.Equal(from.Add(time.Duration(limit)*time.Microsecond)) {
				t.Fatal("not chronological")
			}
		})
	}
}
