package portal

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

type renewalCoverageFixture struct {
	*cooperation.Service
	blocked bool
}

func (f *renewalCoverageFixture) Reserve(ctx context.Context, tx *gorm.DB, order commerce.Order) (commerce.Commitment, error) {
	if f.blocked && order.Kind == "renewal" {
		return commerce.Commitment{}, cooperation.ErrCoverage
	}
	return f.Service.Reserve(ctx, tx, order)
}

func TestPostgresRenewalRestockWakesTheOriginalUnchargedCycle(t *testing.T) {
	price := ledger.FromInt64(40)
	f, customer, orders := pooledInvoiceFixtureWithBalance(t, price)
	ctx, operator := t.Context(), f.a.Installation.OperatorID
	s := prepareRenewalTask(t, f, customer, orders[0], false)
	coverage := &renewalCoverageFixture{Service: f.a.Cooperation, blocked: true}
	f.a.Commerce.SetSalesCoverage(coverage)
	due := renewalTestDeadline(t, f, -time.Second)
	if err := f.a.DB.Table("commerce_subscriptions").Where("id=?", s.ID).Update("next_due_at", due).Error; err != nil {
		t.Fatal(err)
	}
	drain := func() {
		t.Helper()
		if err := f.a.discoverRenewalTasks(ctx); err != nil {
			t.Fatal(err)
		}
		if err := f.a.RunMaintenanceJobs(ctx, "renewal-coverage", 50); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	var retry time.Time
	if err := f.a.DB.Raw("SELECT next_check_at FROM portal_renewal_work WHERE subscription_id=? AND NOT due_pending", s.ID).Row().Scan(&retry); err != nil || retry.Before(time.Now().Add(10*time.Minute)) {
		t.Fatal("no bounded retry for unavailable capacity", retry, err)
	}
	if account, err := f.a.Ledger.FindAccount(ctx, nil, operator, customer, "customer:money"); err != nil || account.Available().Cmp(price) != 0 {
		t.Fatal("failed renewal changed the customer's wallet", account.Available(), err)
	}
	account, err := f.a.Ledger.EnsureAccount(ctx, nil, ledger.Account{OperatorID: operator, OwnerID: operator, Purpose: "procurement:atg", Unit: "ATG"})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Create(&cooperation.ProcurementPosition{BuyerID: operator, SupplierID: uuid.NewString(), AccountID: account.ID, Quantity: price, Cost: price}).Error; err != nil {
		t.Fatal(err)
	}
	coverage.blocked = false
	if err = f.a.DB.Create(&cooperation.ProcurementLot{ID: uuid.NewString(), BuyerID: operator, OrderID: "renewal-restock", ReceiptReference: "verified-restock",
		PaidMoney: price, PaidATG: price, Remaining: price, PaidATGRemainder: "0", Fingerprint: "test", ExitTerms: json.RawMessage(`{}`), DeliveredAt: time.Now().UTC()}).Error; err != nil {
		t.Fatal(err)
	}
	drain()
	drain()
	var completed int64
	if err = f.a.DB.Table("commerce_orders").Where("subscription_id=? AND cycle_due_at=? AND status='completed'", s.ID, due).Count(&completed).Error; err != nil || completed != 1 {
		t.Fatal("restock did not recover the original cycle exactly once", completed, err)
	}
}
