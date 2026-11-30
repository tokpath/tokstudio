package portal

import (
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/operations"
)

func TestPostgresRenewalFundingNoticesFollowAvailableMoneyOncePerStage(t *testing.T) {
	f, customer, orders := pooledInvoiceFixture(t)
	ctx := t.Context()
	op, owner := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	old, err := f.a.Commerce.GetQuote(ctx, nil, *orders[0].QuoteID)
	if err != nil {
		t.Fatal(err)
	}
	price := ledger.FromInt64(20)
	quote, err := f.a.Commerce.PublishPackage(ctx, nil, commerce.PublishPackageInput{
		OperatorID: op, ActorStaffID: owner, PackageID: old.PackageID, ExpectedVersion: old.Version,
		Name: "Purchase A", PriceMoney: price, PaidATG: old.PaidATG, GiftATG: old.GiftATG, Period: old.Period,
		Timezone: old.Timezone, TermsReference: old.TermsReference, TermsSummary: old.TermsSummary, NewPurchaseEnabled: true, RenewalEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Exec("UPDATE organization_operator_statuses SET renewal=true WHERE operator_id=?", op).Error; err != nil {
		t.Fatal(err)
	}
	subscription, err := f.a.Commerce.EnableAutoRenewal(ctx, nil, customer, orders[0].ID, "test authorizes auto-renewal", false)
	if err != nil {
		t.Fatal(err)
	}
	wallet, err := f.a.Ledger.FindAccount(ctx, nil, op, customer, "customer:money")
	if err != nil || wallet.Available().Cmp(price) != 0 {
		t.Fatal("fixture must start with exactly enough available money", wallet, err)
	}
	payload := workerPayload{ID: subscription.ID, OperatorID: op, CustomerID: customer}
	run := func() {
		t.Helper()
		if err := f.a.runRenewal(ctx, payload); err != nil {
			t.Fatal(err)
		}
	}
	setDue := func(due time.Time) {
		t.Helper()
		if err := f.a.DB.Table("commerce_subscriptions").Where("id=?", subscription.ID).Update("next_due_at", due).Error; err != nil {
			t.Fatal(err)
		}
	}
	assertNotices := func(advance, failed int64) {
		t.Helper()
		for stage, expected := range map[string]int64{"advance": advance, "failed": failed} {
			var count int64
			err := f.a.DB.Model(&operations.Notification{}).Where("reference=? AND email_key LIKE ?", "subscription:"+subscription.ID, "renewal-funds:"+stage+":%").Count(&count).Error
			if err != nil || count != expected {
				t.Fatalf("%s notices: got %d, want %d: %v", stage, count, expected, err)
			}
		}
	}
	setDue(time.Now().Add(24 * time.Hour))
	run()
	assertNotices(0, 0)
	if _, err = f.a.Ledger.Reserve(ctx, nil, ledger.Reservation{OperatorID: op, BusinessKey: "reserve-renewal-test-wallet", Purpose: "other purchase", ExpiresAt: time.Now().Add(48 * time.Hour), Amounts: []ledger.Line{{AccountID: wallet.ID, Amount: price}}}); err != nil {
		t.Fatal(err)
	}
	setDue(time.Now().Add(renewalNoticeWindow + time.Hour))
	run()
	assertNotices(0, 0)

	f.box.mu.Lock()
	f.box.messages = nil
	f.box.mu.Unlock()
	due := time.Now().UTC().Truncate(time.Microsecond).Add(4 * time.Second)
	setDue(due)
	run()
	run()
	assertNotices(1, 0)
	if deliveries, err := f.a.Operations.RunNotifications(ctx, 20); err != nil || len(deliveries) != 1 || deliveries[0].State != "accepted" {
		t.Fatal("advance mail was not submitted once", deliveries, err)
	}
	time.Sleep(time.Until(due))
	run()
	run()
	updated, err := f.a.Commerce.GetSubscription(ctx, nil, customer, subscription.ID)
	if err != nil || updated.Status != "needs_funds" {
		t.Fatal("renewal must wait for usable money", updated.Status, err)
	}
	if _, err = f.a.Commerce.ConfirmRenewal(ctx, nil, customer, subscription.ID, quote.ID, "reconfirm current terms", updated.Version, false); err != nil {
		t.Fatal(err)
	}
	run()
	if err = f.a.queueCommerceNotifications(ctx); err != nil {
		t.Fatal(err)
	}
	if err = f.a.runPortalJobs(ctx, "portal-commerce-notifications", "renewal-notification-test", 100); err != nil {
		t.Fatal(err)
	}
	assertNotices(1, 1)
	if deliveries, err := f.a.Operations.RunNotifications(ctx, 20); err != nil || len(deliveries) != 1 || deliveries[0].State != "accepted" {
		t.Fatal("actual shortfall mail was not submitted once", deliveries, err)
	}
	f.box.mu.Lock()
	defer f.box.mu.Unlock()
	if len(f.box.messages) != 2 || f.box.messages[0].Subject != "续费资金不足提醒" || f.box.messages[1].Subject != "续费资金不足" {
		t.Fatal("unexpected email subjects or number of messages", f.box.messages)
	}
	for _, message := range f.box.messages {
		if message.To != "pooled-invoice@example.test" {
			t.Fatal("funding alert went to anyone other than the subscription customer")
		}
	}
}
