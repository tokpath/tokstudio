package incentives

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/payments"
)

func TestPostgresCampaignReservationExpiresIndependentlyOfPayment(t *testing.T) {
	f := setup(t)
	kol := f.register(t, "quota-kol@example.test", "")
	customer := f.register(t, "quota-first@example.test", kol.InviteCode).Customer.ID
	other := f.register(t, "quota-second@example.test", kol.InviteCode).Customer.ID
	f.qualify(t, kol.Customer.ID, "qualify-quota")
	now := time.Now()
	publish := func(name string) string {
		t.Helper()
		v, err := f.s.PublishKOLCampaign(f.ctx, nil, kol.Customer.ID, CampaignInput{OperatorID: f.operator, PackageID: f.quote.PackageID, Name: name, Eligibility: "any", Enabled: true, StartsAt: now.Add(-time.Hour), EndsAt: now.Add(time.Hour), ConcessionRate: d("0.1"), PerCustomerLimit: 1, TotalUseLimit: 1})
		if err != nil {
			t.Fatal(err)
		}
		return v.CampaignID
	}
	first, second := publish("First"), publish("Second")
	create := func(key, campaign string) (commerce.Order, error) {
		selection, _ := json.Marshal(ActivitySelection{KOLCampaignID: campaign})
		return f.commerce.CreateOrder(f.ctx, nil, commerce.CreateOrderInput{OperatorID: f.operator, CustomerID: customer, QuoteID: f.quote.ID, BusinessKey: key, ExpectedOwnershipVersion: 1, ActivitySelection: selection})
	}
	offer := func(customer, id string) bool {
		t.Helper()
		rows, err := f.s.EligibleActivities(f.ctx, nil, f.operator, customer, f.quote.PackageID)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.ID == id {
				return row.Eligible
			}
		}
		t.Fatalf("activity %s missing from eligibility result", id)
		return false
	}
	age := func(order string) {
		t.Helper()
		if err := f.db.Exec(`UPDATE commerce_orders SET expires_at=statement_timestamp()-interval '41 minutes',
 created_at=statement_timestamp()-interval '61 minutes' WHERE id=?`, order).Error; err != nil {
			t.Fatal(err)
		}
	}
	original, err := create("initial", first)
	if err != nil {
		t.Fatal(err)
	}
	if offer(customer, first) || offer(customer, second) || offer(other, first) {
		t.Fatal("a live checkout lost a customer, cross-campaign or total reservation")
	}
	if err := f.db.Exec(`UPDATE commerce_orders SET expires_at=statement_timestamp()-interval '1 minute',
 created_at=statement_timestamp()-interval '21 minutes' WHERE id=?`, original.ID).Error; err != nil {
		t.Fatal(err)
	}
	if offer(customer, first) || offer(customer, second) || offer(other, first) {
		t.Fatal("ending the payment window released the activity place before the reservation cutoff")
	}
	age(original.ID)
	if !offer(customer, first) || !offer(customer, second) || !offer(other, first) {
		t.Fatal("an elapsed checkout still occupied a marketing place in the read-only list")
	}
	for _, list := range []func() ([]ManagedCampaign, error){
		func() ([]ManagedCampaign, error) { return f.s.OwnCampaigns(f.ctx, nil, f.operator, kol.Customer.ID) },
		func() ([]ManagedCampaign, error) { return f.s.CampaignsForOperator(f.ctx, nil, f.owner, f.operator) },
	} {
		rows, err := list()
		if err != nil || len(rows) != 2 {
			t.Fatalf("campaign listing: %+v %v", rows, err)
		}
		for _, row := range rows {
			if row.Campaign.ReservedUses != 0 || !row.Campaign.ReservedGiftATG.IsZero() || row.Campaign.ID == "" {
				t.Fatalf("campaign list kept stale reservations: %+v", row.Campaign)
			}
		}
	}
	// A callback that has not committed may still turn the order into a paid
	// order. Checkout keeps its place while the payment lock is busy.
	payment := f.db.Begin()
	defer payment.Rollback()
	if err = payments.LockOrderPayment(payment, original.ID); err != nil {
		t.Fatal(err)
	}
	if _, err = create("callback-race", second); !errors.Is(err, ErrLimit) {
		t.Fatal("checkout ignored an in-flight payment", err)
	}
	if err = payment.Rollback().Error; err != nil {
		t.Fatal(err)
	}
	type result struct {
		order commerce.Order
		err   error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	var attempts sync.WaitGroup
	for _, key := range []string{"replacement-one", "replacement-two"} {
		attempts.Go(func() {
			<-start
			order, err := create(key, second)
			results <- result{order, err}
		})
	}
	close(start)
	attempts.Wait()
	close(results)
	var replacement commerce.Order
	for result := range results {
		if result.err == nil && replacement.ID == "" {
			replacement = result.order
		} else if !errors.Is(result.err, ErrLimit) {
			t.Fatal("duplicate or unexpected checkout", result.err)
		}
	}
	if replacement.ID == "" || offer(customer, first) || !offer(other, first) {
		t.Fatal("a replacement did not reserve exactly one place")
	}
	var saved snapshotRow
	if err = f.db.Take(&saved, "order_id=?", original.ID).Error; err != nil || saved.Status != "released" {
		t.Fatal("replacement did not physically release the old campaign reservation", saved.Status, err)
	}
	unpaid, err := f.commerce.GetOrder(f.ctx, nil, customer, original.ID)
	if err != nil || unpaid.Status != "pending" || unpaid.CoverageStatus != "reserved" {
		t.Fatal("campaign expiry changed the original charge or coverage", unpaid, err)
	}
	age(replacement.ID)
	merchant := uuid.NewString()
	if err = f.db.Exec(`INSERT INTO payments_merchants(id,operator_id,driver,definition,credentials_ciphertext,enabled,version)
 VALUES(?,?,'kvoucher','{}','fixture',true,1)`, merchant, f.operator).Error; err != nil {
		t.Fatal(err)
	}
	if err = f.db.Exec(`INSERT INTO payments_verified_facts(id,merchant_id,operator_id,order_id,kind,fingerprint,fact,valuation,state,observed_at)
 VALUES(?,?,?,?,'receipt','fixture','{}','{}','awaiting_settlement',clock_timestamp())`, uuid.NewString(), merchant, f.operator, replacement.ID).Error; err != nil {
		t.Fatal(err)
	}
	selection, _ := json.Marshal(ActivitySelection{KOLCampaignID: first})
	another, err := f.commerce.CreateOrder(f.ctx, nil, commerce.CreateOrderInput{OperatorID: f.operator, CustomerID: other, QuoteID: f.quote.ID, BusinessKey: "worker-expiry", ExpectedOwnershipVersion: 1, ActivitySelection: selection})
	if err != nil {
		t.Fatal(err)
	}
	age(another.ID)
	if err = f.db.Exec(`INSERT INTO payments_verified_facts(id,merchant_id,operator_id,order_id,kind,fingerprint,fact,valuation,state,observed_at)
 VALUES(?,?,?,?,'receipt','fixture',jsonb_build_object('occurred_at',clock_timestamp()-interval '30 seconds'),'{}','awaiting_settlement',clock_timestamp())`,
		uuid.NewString(), merchant, f.operator, another.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !offer(other, first) {
		t.Fatal("a verified payment after the deadline hid the activity")
	}
	ready, err := f.s.HasExpiredCampaignReservations(f.ctx)
	if err != nil || !ready {
		t.Fatal("the order with a verified late payment did not wake expiry work", ready, err)
	}
	if err = f.s.ExpireCampaignReservations(f.ctx, 50); err != nil {
		t.Fatal(err)
	}
	var expired snapshotRow
	if err = f.db.Take(&expired, "order_id=?", another.ID).Error; err != nil || expired.Status != "released" {
		t.Fatal("expiry work did not release the stale reservation", expired.Status, err)
	}
	if ready, err = f.s.HasExpiredCampaignReservations(f.ctx); err != nil || ready {
		t.Fatal("a verified receipt became expiry work", ready, err)
	}
	var receiptFacts int64
	if err = f.db.Table("payments_verified_facts").Where("order_id=? AND kind='receipt'", another.ID).Count(&receiptFacts).Error; err != nil || receiptFacts != 1 {
		t.Fatal("campaign expiry changed the late payment evidence", receiptFacts, err)
	}
	if !offer(customer, first) || !offer(other, second) {
		t.Fatal("a verified receipt waiting for settlement prolonged an expired reservation")
	}
}

func TestPostgresTimelyCampaignPaymentRestoresOriginalPlaceAfterTemporaryHold(t *testing.T) {
	f := setup(t)
	kol := f.register(t, "restore-kol@example.test", "")
	customer := f.register(t, "restore-customer@example.test", kol.InviteCode).Customer.ID
	f.qualify(t, kol.Customer.ID, "qualify-restoration")
	now := time.Now().UTC()
	input := CampaignInput{OperatorID: f.operator, PackageID: f.quote.PackageID, Eligibility: "any", Enabled: true, StartsAt: now.Add(-time.Hour), EndsAt: now.Add(time.Hour), ConcessionRate: d("0.1"), PerCustomerLimit: 1, TotalUseLimit: 1}
	firstVersion, err := f.s.PublishKOLCampaign(f.ctx, nil, kol.Customer.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	selection, _ := json.Marshal(ActivitySelection{KOLCampaignID: firstVersion.CampaignID})
	create := func(key string) commerce.Order {
		t.Helper()
		order, err := f.commerce.CreateOrder(f.ctx, nil, commerce.CreateOrderInput{OperatorID: f.operator, CustomerID: customer, QuoteID: f.quote.ID, BusinessKey: key, ExpectedOwnershipVersion: 1, ActivitySelection: selection})
		if err != nil {
			t.Fatal(err)
		}
		return order
	}
	original := create("timely-late-notice")
	deadline := now.Add(-41 * time.Minute)
	if err = f.db.Exec("UPDATE commerce_orders SET expires_at=?,created_at=? WHERE id=?", deadline, deadline.Add(-commerce.UnpaidPaymentWindow), original.ID).Error; err != nil {
		t.Fatal(err)
	}
	input.CampaignID, input.ExpectedVersion, input.ConcessionRate = firstVersion.CampaignID, firstVersion.Version, d("0.05")
	if _, err = f.s.PublishKOLCampaign(f.ctx, nil, kol.Customer.ID, input); err != nil {
		t.Fatal(err)
	}
	replacement := create("temporary-hold")
	if replacement.KOLGiftATG.Cmp(d("5")) != 0 {
		t.Fatal("the replacement did not use the new version", replacement.KOLGiftATG)
	}
	paidAt, due, zero := deadline.Add(-time.Second), original.DueMoney, d("0")
	receipt, err := f.commerce.RecordManualReceipt(f.ctx, nil, f.owner, commerce.VerifiedReceipt{OperatorID: f.operator, VerifiedOrderID: &original.ID, ProviderReceiptID: "confirmed-timely-payment", Currency: "USD", OriginalAmount: due.String(), GrossMoney: due, NetMoney: &due, FeeMoney: &zero, PaidAt: &paidAt, ObservedAt: now, ValuationEvidence: "verified original amount"})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.db.Exec("UPDATE commerce_receipts SET first_verified_at=?,allocation_ready_at=? WHERE id=?", deadline.Add(time.Second), deadline.Add(time.Second), receipt.ID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err = f.commerce.AllocateReceipt(f.ctx, nil, commerce.AllocateReceiptInput{OperatorID: f.operator, BusinessKey: "link-timely-receipt", ReceiptID: receipt.ID, OrderID: original.ID, AmountMoney: due}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.commerce.Fulfill(f.ctx, nil, original.ID, "test:delivery"); !errors.Is(err, ErrLimit) {
		t.Fatal("the original order took the replacement's open place", err)
	}
	received, err := f.commerce.GetOrder(f.ctx, nil, customer, original.ID)
	if err != nil || received.Status != "paid" || received.ExternalAllocatedMoney.Cmp(due) != 0 {
		t.Fatal("the timely allocated funds did not survive the temporary conflict", received, err)
	}
	if _, err = f.commerce.CloseOrder(f.ctx, nil, customer, replacement.ID, commerce.PaymentClosureProof{VerifiedUnpaid: true, EvidenceReference: "replacement cancelled unpaid"}); err != nil {
		t.Fatal(err)
	}
	delivery, err := f.commerce.Fulfill(f.ctx, nil, original.ID, "test:delivery")
	if err != nil || delivery.GrantID == nil {
		t.Fatal("the original activity was not restored after cancellation", delivery, err)
	}
	replayed, err := f.commerce.Fulfill(f.ctx, nil, original.ID, "test:delivery")
	if err != nil || replayed.ID != delivery.ID {
		t.Fatal("a repeat delivery changed the original grant", replayed, err)
	}
	var campaign campaignRow
	if err = f.db.Take(&campaign, "id=?", firstVersion.CampaignID).Error; err != nil || campaign.ReservedUses != 0 || campaign.UsedUses != 1 || campaign.UsedGiftATG.Cmp(d("10")) != 0 {
		t.Fatal("restoration did not use the original concession exactly once", campaign, err)
	}
	var snap snapshotRow
	if err = f.db.Take(&snap, "order_id=?", original.ID).Error; err != nil || snap.Status != "fulfilled" || snap.KOLVersionID == nil || *snap.KOLVersionID != firstVersion.ID {
		t.Fatal("the original activity snapshot was lost", snap, err)
	}
}
