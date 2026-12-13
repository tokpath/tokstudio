package portal

import (
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/payments"
)

func TestPostgresKVoucherFormFailureRecoversOriginalOrder(t *testing.T) {
	f, merchant, rule, creates := setupCheckoutApp(t, "form-outage")
	status, out, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, uuid.NewString())
	mustOK(t, status, out)
	id := out["id"].(string)
	intent, err := f.a.Payments.PaymentIntent(t.Context(), f.a.Installation.OperatorID, merchant, id)
	if err != nil || intent.State != "outcome_unknown" || intent.ProviderID != "51" || intent.Checkout != nil {
		t.Fatal("the accepted channel order was not durably preserved", intent, err)
	}
	base := "/v1/me/orders/" + id
	status, reconciled, _ := f.call(t, "POST", base+"/reconcile", map[string]any{}, uuid.NewString())
	mustOK(t, status, reconciled)
	status, opened, _ := f.call(t, "POST", base+"/payment/open", map[string]any{"expected_generation": 0}, uuid.NewString())
	mustOK(t, status, opened)
	if opened["status"] != "payment_ready" || creates.Load() != 1 {
		t.Fatal("recovery must deliver the original order's first form", opened, creates.Load())
	}
}

func TestPostgresKVoucherRefundCallbackReconcilesOriginalReceipt(t *testing.T) {
	for _, allocated := range []bool{false, true} {
		name := "unallocated"
		if allocated {
			name = "allocated before credit"
		}
		t.Run(name, func(t *testing.T) { verifyKVoucherRefund(t, allocated) })
	}
}

func verifyKVoucherRefund(t *testing.T, allocated bool) {
	t.Helper()
	var paid, refunded atomic.Bool
	f, merchant, rule, _ := setupCheckoutWithLookup(t, "success", &paid, func() (string, time.Time) {
		if refunded.Load() {
			return "refunded", time.Time{}
		}
		return "", time.Time{}
	})
	status, out, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, uuid.NewString())
	mustOK(t, status, out)
	id := out["id"].(string)
	paid.Store(true)
	acceptKVoucherTestWebhook(t, f, merchant, id, "order.pins_loaded")
	var receipt string
	if err := f.a.DB.Raw("SELECT receipt_id FROM payments_verified_facts WHERE kind='receipt' AND order_id=?", id).Row().Scan(&receipt); err != nil || receipt == "" {
		t.Fatal(receipt, err)
	}
	ctx, operator := t.Context(), f.a.Installation.OperatorID
	var wantAllocation ledger.Decimal
	if allocated {
		wantAllocation = ledger.FromInt64(2)
		if _, err := f.a.Commerce.AllocateReceipt(ctx, nil, commerce.AllocateReceiptInput{
			OperatorID: operator, BusinessKey: "allocation-before-channel-return", ReceiptID: receipt, OrderID: id, AmountMoney: wantAllocation,
		}); err != nil {
			t.Fatal(err)
		}
	}
	refunded.Store(true)
	acceptKVoucherTestWebhook(t, f, merchant, id, "order.refunded")
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + operator + "/payments"
	status, receiptPage, _ := f.call(t, "GET", base+"?q="+id+"&status=refund_in_progress", nil, "")
	mustOK(t, status, receiptPage)
	if rows := receiptPage["items"].([]any); len(rows) != 1 || rows[0].(map[string]any)["id"] != receipt {
		t.Fatal("the reported return did not have a receipt pending verification", receiptPage)
	}
	status, review, _ := f.call(t, "GET", base+"?view=kvoucher-review&q="+id, nil, "")
	mustOK(t, status, review)
	if len(review["items"].([]any)) != 1 {
		t.Fatal("the signed return disappeared after a verified receipt", review)
	}
	if err := f.a.RunDeliveryJobs(ctx, "review-refunded", 10); err != nil {
		t.Fatal(err)
	}
	path := base + "/" + id + ":" + merchant + "/confirm_kvoucher_refund"
	proof := map[string]any{"reference": "synthetic-provider-refund", "evidence": "matched the channel's full return receipt", "occurred_at": time.Now().UTC(), "money": map[string]string{"currency": "MYR", "amount": "1"}}
	status, _, _ = f.call(t, "POST", path, proof, uuid.NewString())
	if status != http.StatusBadRequest {
		t.Fatal("payment below the original face value could close the refund", status)
	}
	proof["money"] = map[string]string{"currency": "MYR", "amount": "8.71"}
	key := uuid.NewString()
	for range 2 {
		status, result, _ := f.call(t, "POST", path, proof, key)
		mustOK(t, status, result)
	}
	var order commerce.Order
	if err := f.a.DB.Table("commerce_orders").First(&order, "id=?", id).Error; err != nil || order.Status != "closed" || order.ExternalAllocatedMoney.Cmp(wantAllocation) != 0 {
		t.Fatal("returned receipt delivered instead of closing its original order", order.Status, err)
	}
	var delivered int64
	if err := f.a.DB.Table("commerce_deliveries").Where("order_id=?", id).Count(&delivered).Error; err != nil || delivered != 0 {
		t.Fatal("the returned top-up credited the customer wallet", delivered, err)
	}
	var settled ledger.Decimal
	if err := f.a.DB.Raw("SELECT COALESCE(sum(completed_money),0)::text FROM remediation_refund_capacity WHERE receipt_id=?", receipt).Row().Scan(&settled); err != nil || settled.Cmp(ledger.MustDecimal("2.04")) != 0 {
		t.Fatal("full original receipt capacity was not settled exactly once", settled, err)
	}
	status, receiptPage, _ = f.call(t, "GET", base+"?q="+id+"&status=refunded", nil, "")
	mustOK(t, status, receiptPage)
	if rows := receiptPage["items"].([]any); len(rows) != 1 || rows[0].(map[string]any)["values"].(map[string]any)["refunded_money"] != settled.String() {
		t.Fatal("a verified full return did not resolve the original receipt", receiptPage)
	}
	status, review, _ = f.call(t, "GET", base+"?view=kvoucher-review&q="+id, nil, "")
	mustOK(t, status, review)
	if len(review["items"].([]any)) != 0 {
		t.Fatal("resolved return remained in review", review)
	}
}

func TestPostgresKVoucherVerifiedReturnKeepsEvidenceWhenReceiptArrivesLater(t *testing.T) {
	var paid atomic.Bool
	f, merchant, rule, _ := setupCheckoutWithLookup(t, "success", &paid, func() (string, time.Time) {
		if !paid.Load() {
			return "refunded", time.Time{}
		}
		return "", time.Time{}
	})
	status, out, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, uuid.NewString())
	mustOK(t, status, out)
	id := out["id"].(string)
	acceptKVoucherTestWebhook(t, f, merchant, id, "order.refunded")
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + f.a.Installation.OperatorID + "/payments"
	path := base + "/" + id + ":" + merchant + "/confirm_kvoucher_refund"
	proof := map[string]any{"reference": "return-before-original-receipt", "evidence": "verified original refund evidence", "occurred_at": time.Now().UTC(), "money": map[string]string{"currency": "MYR", "amount": "8.71"}}
	status, result, _ := f.call(t, "POST", path, proof, uuid.NewString())
	mustOK(t, status, result)
	paid.Store(true)
	acceptKVoucherTestWebhook(t, f, merchant, id, "order.pins_loaded")
	status, review, _ := f.call(t, "GET", base+"?view=kvoucher-review&q="+id, nil, "")
	mustOK(t, status, review)
	items := review["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["values"].(map[string]any)["reference"] != proof["reference"] {
		t.Fatal("a late receipt did not reopen reconciliation with its original refund evidence", review)
	}
	proof["evidence"] = "the late receipt may attach without overwriting original evidence"
	status, result, _ = f.call(t, "POST", path, proof, uuid.NewString())
	mustOK(t, status, result)
	status, _, _ = f.call(t, "POST", path, proof, uuid.NewString())
	if status != http.StatusConflict {
		t.Fatal("a different command key returned the same receipt again", status)
	}
	var evidence string
	if err := f.a.DB.Raw(`SELECT p.evidence FROM remediation_payment_observations p JOIN remediation_refund_legs l ON l.id=p.leg_id
 JOIN payments_kvoucher_review_resolutions r ON r.receipt_id=l.receipt_id::text WHERE r.order_id=?`, id).Row().Scan(&evidence); err != nil || evidence != "return-before-original-receipt | verified original refund evidence" {
		t.Fatal("late receipt rewrote existing refund evidence", evidence, err)
	}
}

func TestPostgresKVoucherUnpaidReviewRetainsLaterTimelyReceipt(t *testing.T) {
	var paid atomic.Bool
	deadline := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	f, merchant, rule, _ := setupCheckoutWithLookup(t, "success", &paid, func() (string, time.Time) {
		if paid.Load() {
			return "pins_loaded", deadline.Add(-time.Second)
		}
		return "rejected", time.Time{}
	})
	status, out, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, uuid.NewString())
	mustOK(t, status, out)
	id := out["id"].(string)
	ageKVoucherCheckout(t, f, id, merchant, deadline)
	if err := f.a.DB.Table("commerce_orders").Where("id=?", id).Updates(map[string]any{"expires_at": deadline, "created_at": deadline.Add(-commerce.UnpaidPaymentWindow)}).Error; err != nil {
		t.Fatal(err)
	}
	// A terminal observation recorded before automatic closure was introduced remains reviewable.
	if err := f.a.DB.Exec(`UPDATE payments_intents SET kvoucher_terminal_status='rejected',
 kvoucher_terminal_checked_at=clock_timestamp() WHERE order_id=? AND merchant_id=?`, id, merchant).Error; err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	operator := f.a.Installation.OperatorID
	status, result, _ := f.call(t, "POST", "/v1/operators/"+operator+"/payments/"+id+":"+merchant+"/confirm_kvoucher_unpaid",
		map[string]string{"reference": "terminal-provider-reference", "evidence": "settlement feed showed the original transaction unpaid"}, uuid.NewString())
	mustOK(t, status, result)
	paid.Store(true)
	for range 2 {
		acceptKVoucherTestWebhook(t, f, merchant, id, "order.pins_loaded")
		if err := f.a.RunDeliveryJobs(t.Context(), "late-after-unpaid-review", 10); err != nil {
			t.Fatal(err)
		}
	}
	var order commerce.Order
	if err := f.a.DB.Table("commerce_orders").Where("id=?", id).Take(&order).Error; err != nil || order.Status != "closed" || !order.ClosedForPaymentTerminal || !order.ExternalAllocatedMoney.IsZero() {
		t.Fatal("contradictory late evidence reopened the original order", order.Status, err)
	}
	var receipts []commerce.Receipt
	if err := f.a.DB.Table("commerce_receipts").Where("verified_order_id=?", id).Find(&receipts).Error; err != nil || len(receipts) != 1 || !receipts[0].AllocatedMoney.IsZero() || !receipts[0].ObservedAt.Before(order.ExpiresAt) || !receipts[0].FirstVerifiedAt.After(*order.ClosedAt) {
		t.Fatal("late notifications did not preserve one original unallocated receipt", receipts, err)
	}
	var resolutions int64
	if err := f.a.DB.Table("payments_kvoucher_review_resolutions").Where("order_id=? AND outcome='unpaid'", id).Count(&resolutions).Error; err != nil || resolutions != 1 {
		t.Fatal("late verification erased the earlier review evidence", resolutions, err)
	}
}

func TestPostgresKVoucherSignedOrderWithoutMetadata(t *testing.T) {
	for _, scenario := range []string{"order-no", "custom-direct"} {
		t.Run(scenario, func(t *testing.T) { testKVoucherLateWebhook(t, scenario) })
	}
}
func testKVoucherLateWebhook(t *testing.T, scenario string) {
	var paid atomic.Bool
	f, merchant, rule, _ := setupCheckoutWithLookup(t, scenario, &paid, func() (string, time.Time) {
		if paid.Load() {
			if scenario == "custom-direct" {
				return "payment_verified", time.Time{}
			}
			return "pins_loaded", time.Time{}
		}
		return "expired", time.Time{}
	})
	ctx, op := t.Context(), f.a.Installation.OperatorID
	status, out, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, "")
	mustOK(t, status, out)
	id := out["id"].(string)
	if _, err := f.a.Payments.Reconcile(ctx, op, merchant, id); !errors.Is(err, payments.ErrPaymentClosed) {
		t.Fatal("expected provider expiry", err)
	}
	body := `{"event_id":"paid","event":"order.payment_verified","data":{"order_no":"B2B-1","amount":8.71,"currency":"MYR"}}`
	for _, invalid := range []string{
		`{"order_no":"B2B-unknown"}`, `{"id":999,"order_no":"B2B-1"}`, `{"amount":8.71}`,
		fmt.Sprintf(`{"order_no":"B2B-1","metadata":{"order_ref":%q}}`, uuid.NewString()),
	} {
		sendKVoucherWebhook(t, f, merchant, `{"event_id":"invalid","event":"order.payment_verified","data":`+invalid+`}`, http.StatusBadRequest)
	}
	for range 2 {
		sendKVoucherWebhook(t, f, merchant, body, http.StatusOK)
	}
	var count int
	if err := f.a.DB.Raw(`SELECT count(*) FROM payments_webhook_inbox WHERE merchant_id=? AND hint->>'order_id'=? AND hint->>'provider_id'='51'`, merchant, id).Row().Scan(&count); err != nil || count != 1 {
		t.Fatal("expected one hint for the original checkout", count, err)
	}
	if err := f.a.DB.Raw("SELECT count(*) FROM payments_verified_facts WHERE order_id=?", id).Row().Scan(&count); err != nil || count != 0 {
		t.Fatal("callback alone booked a receipt", count, err)
	}
	paid.Store(true)
	if scenario == "custom-direct" {
		if _, err := f.a.Payments.Reconcile(ctx, op, merchant, id); !errors.Is(err, payments.ErrNotFinal) {
			t.Fatal("polling alone established custom payment", err)
		}
	}
	sendKVoucherWebhook(t, f, merchant, `{"event_id":"loaded","event":"order.pins_loaded","data":{"order_no":"B2B-1","currency":"MYR","amount":8.71}}`, http.StatusOK)
	for _, event := range []string{"paid", "loaded"} {
		if _, err := f.a.Payments.ProcessInbox(ctx, merchant, event); err != nil {
			t.Fatal(err)
		}
	}
	var receipts []commerce.Receipt
	if err := f.a.DB.Table("commerce_receipts").Where("verified_order_id=?", id).Find(&receipts).Error; err != nil || len(receipts) != 1 || receipts[0].OriginalAmount != "8.33" || !receipts[0].AllocatedMoney.IsZero() {
		t.Fatal("expected one unallocated receipt for the voucher face value", err)
	}
	var order commerce.Order
	if err := f.a.DB.Table("commerce_orders").Where("id=?", id).Take(&order).Error; err != nil || order.Status != "closed" || !order.ExternalAllocatedMoney.IsZero() {
		t.Fatal("late callback reopened the order", err)
	}
}

func TestPostgresKVoucherOriginalReceiptAfterReservationStaysUnallocated(t *testing.T) {
	var paid atomic.Bool
	deadline := time.Now().UTC().Add(-45 * time.Minute).Truncate(time.Microsecond)
	f, merchant, rule, _ := setupCheckoutWithLookup(t, "success", &paid, func() (string, time.Time) {
		if paid.Load() {
			return "pins_loaded", deadline.Add(-time.Second)
		}
		return "", time.Time{}
	})
	status, out, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, "")
	mustOK(t, status, out)
	id := out["id"].(string)
	created := deadline.Add(-commerce.UnpaidPaymentWindow)
	ageKVoucherCheckout(t, f, id, merchant, deadline)
	if err := f.a.DB.Table("commerce_orders").Where("id=?", id).Updates(map[string]any{"expires_at": deadline, "created_at": created}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err := f.a.expireUnpaidOrders(ctx, 10); err != nil {
		t.Fatal(err)
	}
	paid.Store(true)
	for range 2 {
		acceptKVoucherTestWebhook(t, f, merchant, id, "order.pins_loaded")
	}
	var order commerce.Order
	if err := f.a.DB.Table("commerce_orders").Where("id=?", id).Take(&order).Error; err != nil || order.Status != "closed" || !order.ClosedForReservationExpiry || order.ClosedForPaymentTerminal || !order.ExternalAllocatedMoney.IsZero() {
		t.Fatal("late payment changed the hard-expired order", order, err)
	}
	var receipt commerce.Receipt
	if err := f.a.DB.Table("commerce_receipts").Where("verified_order_id=?", id).Take(&receipt).Error; err != nil || receipt.ObservedAt.After(deadline) || receipt.FirstVerifiedAt.Before(created.Add(commerce.OrderReservationWindow)) || !receipt.AllocatedMoney.IsZero() {
		t.Fatal("provider time was used as first verification or the original receipt was lost", receipt, err)
	}
	if err := f.a.deliverReceipt(ctx, order.OperatorID, receipt.ID, id); !errors.Is(err, commerce.ErrReservationExpired) {
		t.Fatal("an explicit delivery retry bypassed the original reservation cutoff", err)
	}
	var facts, jobs int64
	if err := f.a.DB.Table("payments_verified_facts").Where("order_id=? AND kind='receipt'", id).Count(&facts).Error; err != nil || facts != 1 {
		t.Fatal("duplicate callbacks changed the original fact", facts, err)
	}
	if err := f.a.DB.Table("durable_jobs").Where("queue='portal-delivery' AND business_key=?", receipt.ID+":"+id).Count(&jobs).Error; err != nil || jobs != 0 {
		t.Fatal("late receipt scheduled automated delivery", jobs, err)
	}
}

func TestPostgresKVoucherTerminalWithReceiptClaimKeepsReservation(t *testing.T) {
	var paid atomic.Bool
	f, merchant, rule, _ := setupCheckoutWithLookup(t, "success", &paid, func() (string, time.Time) {
		return "expired", time.Time{}
	})
	status, out, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, "")
	mustOK(t, status, out)
	id := out["id"].(string)
	queueKVoucherTestWebhook(t, f, merchant, id, "order.payment_verified")
	if _, err := f.a.Payments.Reconcile(t.Context(), f.a.Installation.OperatorID, merchant, id); !errors.Is(err, payments.ErrOutcomeUnknown) {
		t.Fatal("terminal result with signed payment evidence was treated as verified unpaid", err)
	}
	var order commerce.Order
	if err := f.a.DB.Table("commerce_orders").Where("id=?", id).Take(&order).Error; err != nil || order.Status != "pending" {
		t.Fatal("conflicting channel evidence released the reservation early", order, err)
	}
}

func TestPostgresKVoucherVerifiedReceiptSurvivesCutoffWithDeadDelivery(t *testing.T) {
	var paid atomic.Bool
	deadline := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	f, merchant, rule, _ := setupCheckoutWithLookup(t, "success", &paid, func() (string, time.Time) {
		if paid.Load() {
			return "pins_loaded", deadline.Add(-time.Second)
		}
		return "", time.Time{}
	})
	status, out, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, "")
	mustOK(t, status, out)
	id := out["id"].(string)
	ageKVoucherCheckout(t, f, id, merchant, deadline)
	if err := f.a.DB.Table("commerce_orders").Where("id=?", id).Updates(map[string]any{"expires_at": deadline, "created_at": deadline.Add(-commerce.UnpaidPaymentWindow)}).Error; err != nil {
		t.Fatal(err)
	}
	paid.Store(true)
	acceptKVoucherTestWebhook(t, f, merchant, id, "order.pins_loaded")
	var receiptID string
	if err := f.a.DB.Raw("SELECT receipt_id FROM payments_verified_facts WHERE order_id=? AND kind='receipt'", id).Row().Scan(&receiptID); err != nil || receiptID == "" {
		t.Fatal("the original payment must be persisted before moving past the cutoff", receiptID, err)
	}
	// Move the fixture past the cutoff while preserving the original order-to-payment timing.
	for _, query := range []struct {
		sql, key string
	}{
		{`UPDATE commerce_orders SET expires_at=expires_at-interval '41 minutes',created_at=created_at-interval '41 minutes' WHERE id=?`, id},
		{`UPDATE payments_verified_facts SET first_verified_at=first_verified_at-interval '41 minutes',allocation_ready_at=allocation_ready_at-interval '41 minutes' WHERE order_id=?`, id},
		{`UPDATE commerce_receipts SET first_verified_at=first_verified_at-interval '41 minutes',allocation_ready_at=allocation_ready_at-interval '41 minutes',observed_at=observed_at-interval '41 minutes' WHERE id=?`, receiptID},
		{`UPDATE durable_jobs SET status='dead',attempts=max_attempts,exhausted_at=clock_timestamp() WHERE queue='portal-delivery' AND business_key=?`, receiptID + ":" + id},
	} {
		if err := f.a.DB.Exec(query.sql, query.key).Error; err != nil {
			t.Fatal(err)
		}
	}
	ctx := t.Context()
	if err := f.a.expireUnpaidOrders(ctx, 10); err != nil {
		t.Fatal(err)
	}
	var order commerce.Order
	if err := f.a.DB.Table("commerce_orders").Where("id=?", id).Take(&order).Error; err != nil || order.Status != "paid" || order.ClosedAt != nil {
		t.Fatal("an exhausted delivery obscured a verified whole payment", order, err)
	}
	if err := f.a.RunDeliveryJobs(ctx, "reservation-recovery", 10); err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Table("commerce_orders").Where("id=?", id).Take(&order).Error; err != nil || order.Status != "completed" {
		t.Fatal("original collection did not recover its delivery", order, err)
	}
}

func TestPostgresKVoucherLateTimingEvidenceCannotReopenReservation(t *testing.T) {
	var paid atomic.Bool
	var verifiedAt atomic.Int64
	f, merchant, rule, _ := setupCheckoutWithLookup(t, "success", &paid, func() (string, time.Time) {
		if timestamp := verifiedAt.Load(); timestamp != 0 {
			return "pins_loaded", time.UnixMicro(timestamp)
		}
		return "", time.Time{}
	})
	status, out, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, "")
	mustOK(t, status, out)
	id := out["id"].(string)
	deadline := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	ageKVoucherCheckout(t, f, id, merchant, deadline)
	if err := f.a.DB.Exec("UPDATE commerce_orders SET expires_at=?,created_at=? WHERE id=?", deadline, deadline.Add(-commerce.UnpaidPaymentWindow), id).Error; err != nil {
		t.Fatal(err)
	}
	paid.Store(true)
	acceptKVoucherTestWebhook(t, f, merchant, id, "order.pins_loaded")
	var receipt commerce.Receipt
	if err := f.a.DB.Table("commerce_receipts").Where("verified_order_id=?", id).Take(&receipt).Error; err != nil || receipt.AllocationReadyAt != nil {
		t.Fatal("receipt without timely evidence was ready for allocation", receipt, err)
	}
	deadline = deadline.Add(-41 * time.Minute)
	created := deadline.Add(-commerce.UnpaidPaymentWindow)
	ageKVoucherCheckout(t, f, id, merchant, deadline)
	if err := f.a.DB.Exec("UPDATE commerce_orders SET expires_at=?,created_at=? WHERE id=?", deadline, created, id).Error; err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"UPDATE payments_verified_facts SET first_verified_at=first_verified_at-interval '41 minutes' WHERE order_id=?",
		"UPDATE commerce_receipts SET first_verified_at=first_verified_at-interval '41 minutes' WHERE verified_order_id=?",
	} {
		if err := f.a.DB.Exec(query, id).Error; err != nil {
			t.Fatal(err)
		}
	}
	verifiedAt.Store(deadline.Add(-time.Second).UnixMicro())
	acceptKVoucherTestWebhook(t, f, merchant, id, "order.completed")
	if err := f.a.DB.Table("commerce_receipts").Where("verified_order_id=?", id).Take(&receipt).Error; err != nil || receipt.AllocationReadyAt == nil ||
		!receipt.FirstVerifiedAt.Before(created.Add(commerce.OrderReservationWindow)) || receipt.AllocationReadyAt.Before(created.Add(commerce.OrderReservationWindow)) {
		t.Fatal("late evidence moved the original receipt's eligibility inside the reservation window", receipt, err)
	}
	ctx := t.Context()
	if err := f.a.deliverReceipt(ctx, receipt.OperatorID, receipt.ID, id); !errors.Is(err, commerce.ErrReservationExpired) {
		t.Fatal("delivery could use untimely evidence before the expiry worker closed the order", err)
	}
	if err := f.a.expireUnpaidOrders(ctx, 10); err != nil {
		t.Fatal(err)
	}
	var order commerce.Order
	if err := f.a.DB.Table("commerce_orders").Where("id=?", id).Take(&order).Error; err != nil || order.Status != "closed" || !order.ClosedForReservationExpiry || !order.ExternalAllocatedMoney.IsZero() {
		t.Fatal("late evidence prolonged the reservation or allocated funds", order, err)
	}
}

func TestPostgresKVoucherLiveCustomPayment(t *testing.T) {
	var paid atomic.Bool
	f, merchant, rule, _ := setupCheckoutWithLookup(t, "custom-direct", &paid, func() (string, time.Time) {
		return "payment_verified", time.Time{}
	})
	ctx := t.Context()
	status, out, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, "")
	mustOK(t, status, out)
	id := out["id"].(string)
	for _, tc := range []struct {
		event, kind, amount string
		want                error
	}{
		{"completed", "order.completed", "8.71", payments.ErrNotFinal},
		{"wrong", "order.payment_verified", "8.33", payments.ErrConflict},
		{"paid", "order.payment_verified", "8.71", nil},
		{"retry", "order.payment_verified", "8.71", nil},
	} {
		body := fmt.Sprintf(`{"event_id":%q,"event":%q,"data":{"order_no":"B2B-1","amount":%s,"currency":"MYR","payment_ref":"fixture-ref"}}`, tc.event, tc.kind, tc.amount)
		sendKVoucherWebhook(t, f, merchant, body, http.StatusOK)
		if _, err := f.a.Payments.ProcessInbox(ctx, merchant, tc.event); !errors.Is(err, tc.want) {
			t.Fatal(tc.event, err)
		}
	}
	if err := f.a.RunDeliveryJobs(ctx, "custom-payment", 10); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := f.a.DB.Raw(`SELECT count(*) FROM commerce_orders o JOIN commerce_receipts r ON r.verified_order_id=o.id
 WHERE o.id=? AND o.status='completed' AND r.original_amount='8.33' AND r.allocated_money=2.04`, id).Row().Scan(&count); err != nil || count != 1 {
		t.Fatal("expected one delivered order funded by the custom subtotal", count, err)
	}
}
