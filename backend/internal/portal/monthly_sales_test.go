package portal

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"gorm.io/gorm"
)

// Late payment evidence uses the original order's UTC month. The stock debit
// and credit journal belong to the actual delivery month.
func TestMonthlySalesAndLateReceipt(t *testing.T) {
	f, _, orders := pooledInvoiceFixture(t)
	a, ctx := f.a, t.Context()
	gdb := a.DB
	seed := orders[0]
	op, actor := seed.OperatorID, a.Installation.OwnerStaffID
	now := time.Now().UTC()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	before := start.Add(-time.Microsecond)
	makeClosed := func(at time.Time, business string) atg.Order {
		o := seed
		o.ID = uuid.NewString()
		o.HoldID = uuid.NewString()
		o.BusinessKey = business
		o.CreatedAt = at
		o.ExpiresAt = at.Add(15 * time.Minute)
		o.Status = "expired"
		o.ClosedAt = &o.ExpiresAt
		o.ReceiptID = nil
		o.CompletedAt = nil
		o.CreditJournalID = nil
		mustPartitionExec(t, gdb, `INSERT INTO ledger_holds(id,operator_id,business_key,purpose,status,fingerprint,created_at,expires_at,resolved_at)
 VALUES(?,?,?,'stock','released','before',?,?,?)`, o.HoldID, op, "order:"+o.ID, at, o.ExpiresAt, o.ExpiresAt)
		return o
	}
	o := makeClosed(before.Add(-time.Hour), "paid-on-time")
	if err := gdb.Create(&o).Error; err != nil {
		t.Fatal(err)
	}
	in := atg.Receipt{OrderID: o.ID, Amount: o.Amount, Currency: o.Currency, PaidAt: o.CreatedAt.Add(10 * time.Minute), Reference: "late-notice"}
	receipt, err := a.ATG.Receive(ctx, nil, op, actor, in)
	if err != nil || receipt.Payment.ExceptionCode != "closed" || receipt.Order.CompletedAt != nil {
		t.Fatalf("late report not separated from late payment: %v %s", err, receipt.Payment.ExceptionCode)
	}
	stock, err := a.ATG.Stock(ctx, nil, op)
	if err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	detail := func() map[string]any {
		t.Helper()
		status, out, _ := f.call(t, "GET", "/v1/operators/"+op+"/atg/exceptions?id="+receipt.Payment.ID, nil, "")
		mustOK(t, status, out)
		rows := out["items"].([]any)
		if len(rows) != 1 {
			t.Fatal(rows)
		}
		return rows[0].(map[string]any)
	}
	impact, ok := detail()["impact"].(map[string]any)
	if !ok || impact["quantity"] != "1000" || impact["required"] != "1000" || impact["commission"] != "0" ||
		impact["available"] != stock.Available.String() || impact["after"] != stock.Available.Sub(o.Quantity).String() {
		t.Fatal(impact)
	}
	for range 2 {
		result, err := a.ATG.Supplement(ctx, nil, op, actor, receipt.Payment.ID, "delayed bank notice")
		if err != nil || result.Order.Status != "expired" || result.Order.CompletedAt == nil || !result.Payment.Supplied {
			t.Fatal("supplement failed", err)
		}
	}
	if view := detail(); view["impact"] != nil || view["supplied"] != true {
		t.Fatal(view)
	}
	after, err := a.ATG.Stock(ctx, nil, op)
	if err != nil || stock.Available.Sub(after.Available).Cmp(o.Quantity) != 0 || !after.Held.IsZero() {
		t.Fatalf("wrong stock movement %v %v %v", stock, after, err)
	}
	assertMonthlyLookupPlan(t, gdb, "atg_orders", before, "SELECT id FROM atg_orders WHERE id=? AND created_at=(SELECT created_at FROM atg_order_identities WHERE id=?)", o.ID, o.ID)
	// Different IDs, same external business key in two adjacent partitions.
	one, two := makeClosed(before, "racing-sale"), makeClosed(start, "racing-sale")
	race := func(left, right any) {
		t.Helper()
		ready := make(chan struct{})
		results := make(chan error, 2)
		for _, row := range []any{left, right} {
			go func() { <-ready; results <- gdb.Create(row).Error }()
		}
		close(ready)
		first, second := <-results, <-results
		if first != nil {
			first, second = second, first
		}
		if first != nil {
			t.Fatal(first)
		}
		partitionSQLState(t, "23505", second)
	}
	race(&one, &two)
	commission := func(at time.Time) *atg.Commission {
		return &atg.Commission{ID: uuid.NewString(), CustomerID: o.CustomerID, OperatorID: op, OrderID: o.ID, Hop: 1, Rate: ledger.MustDecimal("0.05"), Basis: ledger.FromInt64(1000), Amount: ledger.FromInt64(50), CreatedAt: at}
	}
	race(commission(before), commission(start))
	partitionSQLState(t, "23503", gdb.Exec("INSERT INTO atg_order_identities VALUES (gen_random_uuid(),now(),?,'dangling',gen_random_uuid())", o.CustomerID).Error)
	// A failure to prepare the next month must surface; a retry after repair succeeds.
	err = gdb.Transaction(func(tx *gorm.DB) error {
		tab := "atg_commissions_" + start.AddDate(0, 2, 0).Format("2006_01")
		if e := tx.Exec("ALTER TABLE atg_commissions DETACH PARTITION " + tab).Error; e != nil {
			t.Fatal(e)
		}
		return db.EnsureMonthlyPartitions(ctx, tx)
	})
	if err == nil {
		t.Fatal("blocked partition setup did not report failure")
	}
	if err = db.EnsureMonthlyPartitions(ctx, gdb); err != nil {
		t.Fatal(err)
	}
	t.Logf("paid at 10m; one supplement, delta %s, held %s, duplicate sale and hop rejected across UTC months; partition alarm recovered", stock.Available.Sub(after.Available), after.Held)
}
