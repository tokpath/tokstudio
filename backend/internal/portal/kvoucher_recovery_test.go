package portal

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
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
	deadline := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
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
	if err := f.a.DB.Table("commerce_orders").Where("id=?", id).Update("expires_at", deadline).Error; err != nil {
		t.Fatal(err)
	}
	acceptKVoucherTestWebhook(t, f, merchant, id, "order.rejected")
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
	if err := f.a.DB.Table("commerce_orders").Where("id=?", id).Take(&order).Error; err != nil || order.Status != "completed" {
		t.Fatal("timely payment did not recover its original order", order.Status, err)
	}
	wallet, err := f.a.Ledger.FindAccount(t.Context(), nil, operator, order.CustomerID, "customer:money")
	if err != nil || wallet.Balance.Cmp(ledger.FromInt64(2)) != 0 {
		t.Fatal("duplicate late callbacks changed the credited balance", wallet.Balance, err)
	}
	var facts, resolutions int64
	if err = f.a.DB.Table("payments_verified_facts").Where("order_id=? AND kind='receipt'", id).Count(&facts).Error; err != nil || facts != 1 {
		t.Fatal("late notifications did not preserve one original receipt", facts, err)
	}
	if err = f.a.DB.Table("payments_kvoucher_review_resolutions").Where("order_id=? AND outcome='unpaid'", id).Count(&resolutions).Error; err != nil || resolutions != 1 {
		t.Fatal("late verification erased the earlier review evidence", resolutions, err)
	}
}
