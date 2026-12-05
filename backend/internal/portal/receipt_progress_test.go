package portal

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/remediation"
)

func TestPostgresLateReceiptProgressTracksActualRefunds(t *testing.T) {
	s := stockSetup(t)
	a, ctx := s.f.a, t.Context()
	owner := a.Installation.OwnerStaffID
	order := windowedProcurement(t, s, 61*time.Minute)
	if err := a.expireProcurementOrder(ctx, order.ID); err != nil {
		t.Fatal(err)
	}
	base := "/v1/operators/" + s.oem
	status, result, _ := s.f.call(t, "POST", base+"/payments", receiptForSalesOrder(order.ID, "100"), uuid.NewString())
	mustOK(t, status, result)
	receiptID := result["id"].(string)

	assertProgress := func(wantStatus, refundedMoney string, refundPending bool) {
		t.Helper()
		status, page, _ := s.f.call(t, "GET", base+"/payments?q="+order.ID+"&status="+wantStatus, nil, "")
		mustOK(t, status, page)
		rows := page["items"].([]any)
		if len(rows) != 1 {
			t.Fatal("receipt missing from the expected status filter", wantStatus, rows)
		}
		row := rows[0].(map[string]any)
		v := row["values"].(map[string]any)
		if row["status"] != wantStatus || row["id"] != receiptID || v["original_order_id"] != order.ID ||
			v["refunded_money"] != refundedMoney || (v["refund_in_progress"] == true) != refundPending || v["fee_status"] != "pending" ||
			slices.Contains(row["allowed_actions"].([]any), "allocate") {
			t.Fatal("receipt progress does not match the actual refund and original order", row)
		}
		if wantStatus != "late_payment_review" && v["receipt_review_status"] != nil {
			t.Fatal("refund progress still advertised a late receipt review", row)
		}
	}
	requestRefund := func(amount int64) remediation.Case {
		t.Helper()
		c, err := a.Remediation.RequestUnallocatedRefund(ctx, owner, s.oem, receiptID, uuid.NewString(), "return late procurement payment", "verified original payment was never allocated", ledger.FromInt64(amount))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	payRefund := func(c remediation.Case) {
		t.Helper()
		if _, err := a.Remediation.ReviewRefund(ctx, owner, s.oem, c.ID, "approve", "approved refund to the original payer"); err != nil {
			t.Fatal(err)
		}
		legs, err := a.Remediation.Legs(ctx, nil, s.oem, c.ID)
		if err != nil || len(legs) != 1 {
			t.Fatal(legs, err)
		}
		if _, err = a.Remediation.RecordManualRefund(ctx, owner, s.oem, legs[0].ID, remediation.ExecutionProof{
			BusinessKey: uuid.NewString(), Reference: uuid.NewString(), Evidence: "verified refund to the original payer", Currency: "USD", FeeStatus: "pending", OccurredAt: time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	assertProgress("late_payment_review", "0", false)
	first := requestRefund(40)
	assertProgress("refund_in_progress", "0", true)
	if _, err := a.Remediation.ReviewRefund(ctx, owner, s.oem, first.ID, "reject", "cancelled request before sending funds"); err != nil {
		t.Fatal(err)
	}
	assertProgress("late_payment_review", "0", false)
	payRefund(requestRefund(40))
	assertProgress("partially_refunded", "40", false)
	last := requestRefund(60)
	assertProgress("partially_refunded", "40", true)
	payRefund(last)
	assertProgress("refunded", "100", false)

	status, detail, _ := s.f.call(t, "GET", base+"/order-context/"+order.ID+"?section=payments", nil, "")
	mustOK(t, status, detail)
	rows := detail["sections"].([]any)[0].(map[string]any)["page"].(map[string]any)["items"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["status"] != "refunded" {
		t.Fatal("the original order did not reflect the completed refund", rows)
	}
	status, usable, _ := s.f.call(t, "GET", base+"/references/receipts?whole=true&q="+receiptID, nil, "")
	mustOK(t, status, usable)
	if len(usable["items"].([]any)) != 0 {
		t.Fatal("a refunded receipt was selectable for a new allocation", usable)
	}
}

func TestPostgresReceiptDetailsShowVerifiedGatewayFeeInSettlementCurrency(t *testing.T) {
	f := setupPortal(t)
	ctx, op := t.Context(), f.a.Installation.OperatorID
	merchant := uuid.NewString()
	if err := f.a.DB.Exec(`INSERT INTO payments_merchants(id,operator_id,driver,definition,credentials_ciphertext,enabled,version)
 VALUES (?,?,'stripe','{}','fixture',true,1)`, merchant, op).Error; err != nil {
		t.Fatal(err)
	}
	now, net := time.Now().UTC(), ledger.MustDecimal("8.75")
	r, err := f.a.Commerce.RecordReceipt(ctx, nil, commerce.VerifiedReceipt{
		OperatorID: op, Provider: "stripe:" + merchant, ProviderReceiptID: "verified-gateway-receipt",
		GrossMoney: ledger.FromInt64(10), FeeStatus: "pending", Currency: "USD", OriginalAmount: "10",
		RecipientReference: "verified merchant", PayerReference: "verified payer", PaidAt: &now,
		ValuationEvidence: "USD payer receipt", VerificationEvidence: "verified provider settlement", VerifiedBy: "adapter:stripe",
		SettlementCurrency: "EUR", SettlementNetAmount: &net,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Exec(`INSERT INTO payments_verified_facts(id,merchant_id,operator_id,order_id,kind,fingerprint,fact,valuation,receipt_id,state,observed_at)
 VALUES (?,?,?,?,'receipt','fixture','{"merchant_fee":{"currency":"EUR","amount":"1.25"}}','null',?,'recorded',?)`,
		uuid.NewString(), merchant, op, uuid.NewString(), r.ID, now).Error; err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	status, page, _ := f.call(t, "GET", "/v1/operators/"+op+"/payments?q="+r.ID, nil, "")
	mustOK(t, status, page)
	rows := page["items"].([]any)
	if len(rows) != 1 {
		t.Fatal("gateway receipt not found", rows)
	}
	row := rows[0].(map[string]any)
	v := row["values"].(map[string]any)
	if row["status"] != "unallocated" || v["channel_fee_currency"] != "EUR" || v["channel_fee_amount"] != "1.25" ||
		v["fee_money"] != nil || v["original_fee_amount"] != nil || v["received_amount"] != "8.75" ||
		slices.Contains(row["allowed_actions"].([]any), confirmReceiptFeeAction) {
		t.Fatal("the known channel fee and receipt amount lost their original meanings", row)
	}
}
