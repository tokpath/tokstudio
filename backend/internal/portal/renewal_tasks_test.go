package portal

import (
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"gorm.io/gorm"
)

func prepareRenewalTask(t *testing.T, f *testApp, customer string, order commerce.Order, allowCommission bool) commerce.Subscription {
	t.Helper()
	ctx := t.Context()
	op, staff := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	original, err := f.a.Commerce.GetQuote(ctx, nil, *order.QuoteID)
	if err != nil {
		t.Fatal(err)
	}
	quote, err := f.a.Commerce.PublishPackage(ctx, nil, commerce.PublishPackageInput{
		OperatorID: op, ActorStaffID: staff, PackageID: original.PackageID, ExpectedVersion: original.Version,
		Name: order.BusinessKey, PriceMoney: original.PriceMoney, GiftATG: original.GiftATG,
		Period: original.Period, Timezone: original.Timezone, TermsSummary: original.TermsSummary,
		NewPurchaseEnabled: true, RenewalEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Exec("UPDATE organization_operator_statuses SET renewal=true WHERE operator_id=?", op).Error; err != nil {
		t.Fatal(err)
	}
	subscription, err := f.a.Commerce.EnableAutoRenewal(ctx, nil, customer, order.ID, "test authorizes renewal", allowCommission, quote.ID)
	if err != nil {
		t.Fatal(err)
	}
	return subscription
}

func assertRenewalJobs(t *testing.T, f *testApp, count int64) {
	t.Helper()
	var actual int64
	if err := f.a.DB.Model(&jobs.Job{}).Where("kind='renewal'").Count(&actual).Error; err != nil || actual != count {
		t.Fatalf("renewal jobs = %d, want %d (%v)", actual, count, err)
	}
}

func assertShortfallNotices(t *testing.T, f *testApp, subID, stage string, count int64) {
	t.Helper()
	var actual int64
	err := f.a.DB.Model(&operations.Notification{}).Where("reference=? AND email_key LIKE ?", "subscription:"+subID, "renewal-funds:"+stage+":%").Count(&actual).Error
	if err != nil || actual != count {
		t.Fatalf("%s shortfall notices = %d, want %d (%v)", stage, actual, count, err)
	}
}

func renewalTestDeadline(t *testing.T, f *testApp, delay time.Duration) time.Time {
	t.Helper()
	var due time.Time
	err := f.a.DB.Raw("SELECT clock_timestamp() + (? * interval '1 second')", delay.Seconds()).Row().Scan(&due)
	if err != nil {
		t.Fatal(err)
	}
	return due
}

func waitForRenewalTestDeadline(t *testing.T, f *testApp, due time.Time) {
	t.Helper()
	for start := time.Now(); time.Since(start) < 15*time.Second; {
		var ready bool
		err := f.a.DB.Raw("SELECT clock_timestamp()>=?", due).Row().Scan(&ready)
		if err != nil {
			t.Fatal(err)
		}
		if ready {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("database deadline did not arrive", due)
}

func TestPostgresRenewalDeadlinesKeepChangesDuringRunningJob(t *testing.T) {
	price := ledger.FromInt64(40)
	f, customer, orders := pooledInvoiceFixtureWithBalance(t, price)
	ctx, operator := t.Context(), f.a.Installation.OperatorID
	s := prepareRenewalTask(t, f, customer, orders[0], false)
	wallet, err := f.a.Ledger.FindAccount(ctx, nil, operator, customer, "customer:money")
	if err != nil {
		t.Fatal(err)
	}
	drain := func() {
		t.Helper()
		if err := f.a.RunMaintenanceJobs(ctx, "renewal-tasks-test", 20); err != nil {
			t.Fatal(err)
		}
	}
	discover := func() {
		t.Helper()
		if err := f.a.discoverRenewalTasks(ctx); err != nil {
			t.Fatal(err)
		}
	}
	drain()
	discover()
	assertRenewalJobs(t, f, 0)
	due := renewalTestDeadline(t, f, 6*time.Second)
	if err := f.a.DB.Table("commerce_subscriptions").Where("id=?", s.ID).Update("next_due_at", due).Error; err != nil {
		t.Fatal(err)
	}
	discover()
	discover()
	assertRenewalJobs(t, f, 1)

	claimed, err := f.a.Jobs.Claim(ctx, "portal-maintenance", "advance", time.Minute, 1)
	if err != nil || len(claimed) != 1 || claimed[0].Kind != "renewal" {
		t.Fatal("advance check was not claimed", claimed, err)
	}
	var work renewalJobPayload
	if err := json.Unmarshal(claimed[0].Payload, &work); err != nil || work.Stage != renewalAdvance {
		t.Fatal("unexpected advance task", work, err)
	}
	if err := f.a.runScheduledRenewal(ctx, claimed[0]); err != nil {
		t.Fatal(err)
	}
	assertShortfallNotices(t, f, s.ID, "advance", 0)
	hold, err := f.a.Ledger.Reserve(ctx, nil, ledger.Reservation{
		OperatorID: operator, BusinessKey: "renewal-worker-test-hold", Purpose: "other purchase", ExpiresAt: due.Add(time.Hour),
		Amounts: []ledger.Line{{AccountID: wallet.ID, Amount: price}},
	})
	if err != nil {
		t.Fatal(err)
	}
	discover()
	assertRenewalJobs(t, f, 1)
	if err = f.a.Jobs.Complete(ctx, claimed[0].ID, "advance", claimed[0].Fence); err != nil {
		t.Fatal(err)
	}
	discover()
	drain()
	assertShortfallNotices(t, f, s.ID, "advance", 1)
	discover()
	assertRenewalJobs(t, f, 2)

	waitForRenewalTestDeadline(t, f, due)
	discover()
	claimed, err = f.a.Jobs.Claim(ctx, "portal-maintenance", "interrupted", time.Minute, 1)
	if err != nil || len(claimed) != 1 || claimed[0].Kind != "renewal" {
		t.Fatal("due task was not persisted", claimed, err)
	}
	failure := errors.New("synthetic dependency issue")
	if err = f.a.Jobs.Fail(ctx, claimed[0].ID, "interrupted", claimed[0].Fence, safeWorkerError("renewal", failure)); err != nil {
		t.Fatal(err)
	}
	discover()
	assertRenewalJobs(t, f, 3)
	if err = f.a.DB.Model(&jobs.Job{}).Where("id=?", claimed[0].ID).Update("available_at", due).Error; err != nil {
		t.Fatal(err)
	}
	drain()
	discover()
	assertRenewalJobs(t, f, 3)
	waiting, err := f.a.Commerce.GetSubscription(ctx, nil, customer, s.ID)
	if err != nil || waiting.Status != "needs_funds" {
		t.Fatal("due job did not stop for insufficient funds", waiting, err)
	}
	if err = f.a.queueCommerceNotifications(ctx); err != nil {
		t.Fatal(err)
	}
	if err = f.a.runPortalJobs(ctx, "portal-commerce-notifications", "renewal-tasks-test", 20); err != nil {
		t.Fatal(err)
	}
	assertShortfallNotices(t, f, s.ID, "advance", 1)
	assertShortfallNotices(t, f, s.ID, "failed", 1)

	if _, err = f.a.Ledger.Release(ctx, nil, operator, hold.ID, "renewal-worker-test-release"); err != nil {
		t.Fatal(err)
	}
	discover()
	drain()
	discover()
	assertRenewalJobs(t, f, 4)
	renewed, err := f.a.Commerce.GetSubscription(ctx, nil, customer, s.ID)
	if err != nil || renewed.Status != "active" || !renewed.NextDueAt.After(due) {
		t.Fatal("available money did not recover the original cycle", renewed, err)
	}
	var ordersCreated int64
	if err = f.a.DB.Table("commerce_orders").Where("subscription_id=? AND cycle_due_at=? AND status='completed'", s.ID, due).Count(&ordersCreated).Error; err != nil || ordersCreated != 1 {
		t.Fatal("renewal debited the original cycle more or less than once", ordersCreated, err)
	}
}

func TestPostgresRenewalDueDispatchSupersedesRetryAndSharesWallet(t *testing.T) {
	f, customer, orders := pooledInvoiceFixtureWithBalance(t, ledger.FromInt64(40))
	ctx := t.Context()
	first := prepareRenewalTask(t, f, customer, orders[0], false)
	second := prepareRenewalTask(t, f, customer, orders[1], false)
	if err := f.a.RunMaintenanceJobs(ctx, "drain", 20); err != nil {
		t.Fatal(err)
	}
	due := renewalTestDeadline(t, f, 3*time.Second)
	if err := f.a.DB.Table("commerce_subscriptions").Where("id IN ?", []string{first.ID, second.ID}).Update("next_due_at", due).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.a.discoverRenewalTasks(ctx); err != nil {
		t.Fatal(err)
	}
	assertRenewalJobs(t, f, 2)
	if err := f.a.DB.Model(&jobs.Job{}).Where("kind='renewal'").Update("available_at", due.Add(time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	waitForRenewalTestDeadline(t, f, due)
	var workers sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		workers.Go(func() { errs <- f.a.discoverRenewalTasks(ctx) })
	}
	workers.Wait()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	assertRenewalJobs(t, f, 4)
	for _, player := range []string{"first-worker", "second-worker"} {
		workers.Go(func() { errs <- f.a.RunMaintenanceJobs(ctx, player, 3) })
	}
	workers.Wait()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	statuses := map[string]int{}
	for _, s := range []commerce.Subscription{first, second} {
		subscription, err := f.a.Commerce.GetSubscription(ctx, nil, customer, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		statuses[subscription.Status]++
	}
	if statuses["active"] != 1 || statuses["needs_funds"] != 1 {
		t.Fatal("the concurrent renewals did not use one shared available wallet", statuses)
	}
	var completed int64
	if err := f.a.DB.Table("commerce_orders").Where("kind='renewal' AND status='completed'").Count(&completed).Error; err != nil || completed != 1 {
		t.Fatal("exactly one due cycle should use the money", completed, err)
	}
	// A debit while another due job is in flight leaves at most one dirty
	// check. Once processed, the resulting shortfall stays idle.
	if err := f.a.discoverRenewalTasks(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.a.RunMaintenanceJobs(ctx, "wallet-recheck", 20); err != nil {
		t.Fatal(err)
	}
	var before int64
	if err := f.a.DB.Model(&jobs.Job{}).Where("kind='renewal'").Count(&before).Error; err != nil || before > 5 {
		t.Fatal("too many tasks for one shared wallet debit", before, err)
	}
	if err := f.a.discoverRenewalTasks(ctx); err != nil {
		t.Fatal(err)
	}
	assertRenewalJobs(t, f, before)
}

func TestPostgresRenewalChangesRecheckCommissionSourcesAndQuote(t *testing.T) {
	commission := ledger.FromInt64(20)
	f, customer, orders := pooledInvoiceFixtureWithBalance(t, commission)
	ctx := t.Context()
	operator, staff := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	s := prepareRenewalTask(t, f, customer, orders[0], true)
	policy, err := f.a.Incentives.CurrentPolicy(ctx, nil, operator)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	event := incentives.ConfirmationEvent{
		ID: uuid.NewString(), SourceEventID: uuid.NewString(), OperatorID: operator, CustomerID: customer, OrderID: orders[1].ID,
		Kind: "usage", PaidMoney: ledger.FromInt64(40), PolicyID: policy.ID, OccurredAt: now,
		SourceOccurredAt: now, ConfirmAt: now, Status: "confirmed", Fingerprint: "renewal test commission source",
	}
	entry := incentives.CommissionEntry{
		ID: uuid.NewString(), EventID: event.ID, OperatorID: operator, OrderID: event.OrderID, BeneficiaryID: customer,
		Hop: 1, AmountMoney: commission, Status: "available", ConfirmAt: now, CreatedAt: now,
	}
	if err = f.a.DB.Table("incentives_confirmation_events").Omit("BusinessSequence").Create(&event).Error; err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Table("incentives_commission_entries").Create(&entry).Error; err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Exec(`
 INSERT INTO incentives_commission_funding_lots(entry_id,operator_id,original_operator_id,customer_id,amount_money)
 VALUES(?,?,?,?,?)`, entry.ID, operator, operator, customer, commission).Error; err != nil {
		t.Fatal(err)
	}
	available, err := f.a.Ledger.EnsureAccount(ctx, nil, ledger.Account{OperatorID: operator, OwnerID: customer, Purpose: "commission:available", Unit: ledger.MoneyUnit})
	if err != nil {
		t.Fatal(err)
	}
	control, err := f.a.Ledger.EnsureAccount(ctx, nil, ledger.Account{OperatorID: operator, OwnerID: operator, Purpose: "control:commissions", Unit: ledger.MoneyUnit, AllowNegative: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.a.Ledger.Post(ctx, nil, ledger.Posting{
		OperatorID: operator, BusinessKey: "test-renewal-commission-credit", Kind: "commission_release",
		SourceID: entry.ID, ActorID: "system:test", Reason: "test commission release",
		Lines: []ledger.Line{{AccountID: available.ID, Amount: commission}, {AccountID: control.ID, Amount: commission.Neg()}},
	}); err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Table("commerce_subscriptions").Where("id=?", s.ID).Update("next_due_at", now.Add(time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	check := func(expected int64) {
		t.Helper()
		if err := f.a.discoverRenewalTasks(ctx); err != nil {
			t.Fatal(err)
		}
		if err := f.a.RunMaintenanceJobs(ctx, "commission-recheck", 20); err != nil {
			t.Fatal(err)
		}
		assertRenewalJobs(t, f, expected)
	}
	check(1)
	assertShortfallNotices(t, f, s.ID, "advance", 0)
	if err = f.a.DB.Transaction(func(tx *gorm.DB) error {
		return f.a.Incentives.FlagCommissionSource(ctx, tx, staff, operator, event.SourceEventID,
			"renewal-commission-dispute", "provider verified dispute", commission, commission)
	}); err != nil {
		t.Fatal(err)
	}
	check(2)
	assertShortfallNotices(t, f, s.ID, "advance", 1)
	wallet, err := f.a.Ledger.FindAccount(ctx, nil, operator, customer, "commission:available")
	if err != nil || wallet.Available().Cmp(commission) != 0 {
		t.Fatal("the provenance restriction should leave the wallet amount unchanged", wallet, err)
	}
	if err = f.a.DB.Transaction(func(tx *gorm.DB) error {
		return f.a.Incentives.ReleaseCommissionRestrictions(ctx, tx, staff, operator,
			"renewal-commission-dispute", "provider verified release")
	}); err != nil {
		t.Fatal(err)
	}
	check(3)
	original, err := f.a.Commerce.GetQuote(ctx, nil, s.AuthorizedQuoteID)
	if err != nil {
		t.Fatal(err)
	}
	quote, err := f.a.Commerce.PublishPackage(ctx, nil, commerce.PublishPackageInput{
		OperatorID: operator, ActorStaffID: staff, PackageID: original.PackageID, ExpectedVersion: original.Version,
		Name: orders[0].BusinessKey, PriceMoney: original.PriceMoney.Sub(ledger.FromInt64(1)),
		GiftATG: original.GiftATG.Add(ledger.FromInt64(1)), Period: original.Period,
		Timezone: original.Timezone, TermsSummary: original.TermsSummary, NewPurchaseEnabled: true, RenewalEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	check(4)
	current, err := f.a.Commerce.GetSubscription(ctx, nil, customer, s.ID)
	if err != nil || current.NoticeQuoteID == nil || *current.NoticeQuoteID != quote.ID {
		t.Fatal("published quote was not checked for this cycle", current, err)
	}
	if _, err = f.a.Commerce.ConfirmRenewal(ctx, nil, customer, s.ID, quote.ID, "remove commission consent", current.Version, false); err != nil {
		t.Fatal(err)
	}
	check(5)
	if _, err = f.a.Incentives.SetFunctionState(ctx, nil, staff, operator, customer, "suspended", "block commission use", true); err != nil {
		t.Fatal(err)
	}
	check(5)
	assertShortfallNotices(t, f, s.ID, "advance", 1)
}

func TestPostgresRenewalDeadlineBackfill(t *testing.T) {
	f, customer, orders := pooledInvoiceFixture(t)
	far := prepareRenewalTask(t, f, customer, orders[0], false)
	near := prepareRenewalTask(t, f, customer, orders[1], false)
	_, migrations := Migrations()
	migration, err := fs.ReadFile(migrations, "0098_renewal_deadlines.sql")
	if err != nil {
		t.Fatal(err)
	}
	_, backfill, ok := strings.Cut(string(migration), "INSERT INTO portal_renewal_work")
	if !ok {
		t.Fatal("renewal work backfill missing")
	}
	backfill, _, ok = strings.Cut(backfill, ";")
	if !ok {
		t.Fatal("renewal work backfill statement incomplete")
	}
	for _, overdue := range []bool{false, true} {
		due, status := time.Now().UTC().Add(time.Hour), "active"
		if overdue {
			due, status = time.Now().UTC().Add(-time.Hour), "needs_funds"
		}
		due = due.Truncate(time.Microsecond)
		if err := f.a.DB.Table("commerce_subscriptions").Where("id=?", near.ID).Updates(map[string]any{"next_due_at": due, "status": status}).Error; err != nil {
			t.Fatal(err)
		}
		if err := f.a.DB.Exec("DELETE FROM portal_renewal_work").Error; err != nil {
			t.Fatal(err)
		}
		if err := f.a.DB.Exec("INSERT INTO portal_renewal_work" + backfill).Error; err != nil {
			t.Fatal(err)
		}
		for id, expected := range map[string]time.Time{far.ID: far.NextDueAt, near.ID: due} {
			var work renewalWork
			if err := f.a.DB.Take(&work, "subscription_id=?", id).Error; err != nil || !work.DuePending || !work.CycleDueAt.Equal(expected) {
				t.Fatal("missing due work for existing subscription", work, err)
			}
			if id == near.ID && overdue {
				if work.NextCheckAt != nil {
					t.Fatal("existing overdue subscription got a past advance check", work)
				}
			} else if work.NextCheckAt == nil || !work.NextCheckAt.Equal(expected.Add(-renewalNoticeWindow)) {
				t.Fatal("incorrect advance check time", work)
			}
		}
	}
}
