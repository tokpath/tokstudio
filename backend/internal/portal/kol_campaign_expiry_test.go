package portal

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
)

func TestPostgresExpiredKOLCheckoutCanRepurchaseAndKeepsTimelyReceipt(t *testing.T) {
	var paid, expired atomic.Bool
	var verifiedAtMicros atomic.Int64
	f, merchant, rule, calls := setupCheckoutWithLookup(t, "success", &paid, func() (string, time.Time) {
		if timestamp := verifiedAtMicros.Load(); timestamp != 0 {
			return "pins_loaded", time.UnixMicro(timestamp)
		}
		if expired.Load() {
			return "expired", time.Time{}
		}
		return "", time.Time{}
	})
	ctx := t.Context()
	op, owner := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	status, me, _ := f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, me)
	kol := me["customer"].(map[string]any)["id"].(string)
	if _, err := f.a.Incentives.GrantQualification(ctx, nil, owner, op, kol, "KOL campaign regression fixture"); err != nil {
		t.Fatal(err)
	}
	business, err := f.a.Organization.GetBusinessStatus(ctx, nil, op)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Organization.SetBusinessStatus(ctx, nil, organization.SetBusinessStatusInput{ActorStaffID: owner, OperatorID: op, Feature: organization.Activity, Enabled: true, ExpectedVersion: business.Version, EvidenceReference: "KOL campaign regression fixture"}, f.a); err != nil {
		t.Fatal(err)
	}
	price := ledger.FromInt64(2)
	plan, err := f.a.Commerce.PublishPackage(ctx, nil, commerce.PublishPackageInput{ActorStaffID: owner, OperatorID: op, Name: "KOL checkout test", PriceMoney: price, PaidATG: price, Period: ledger.Month, Timezone: "UTC", NewPurchaseEnabled: true, TermsReference: "test"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	campaign, err := f.a.Incentives.PublishKOLCampaign(ctx, nil, kol, incentives.CampaignInput{OperatorID: op, PackageID: plan.PackageID, Eligibility: "any", Enabled: true, StartsAt: now.Add(-2 * time.Hour), EndsAt: now.Add(time.Hour), ConcessionRate: ledger.MustDecimal("0.05"), PerCustomerLimit: 1})
	if err != nil {
		t.Fatal(err)
	}
	const buyerEmail = "kol-checkout-buyer@example.test"
	const buyerPassword = "customer-password-test"
	invite, err := f.a.Organization.CustomerInvite(ctx, nil, kol)
	if err != nil {
		t.Fatal(err)
	}
	status, registration, _ := f.call(t, "POST", "/v1/auth/registrations", map[string]string{"email": buyerEmail, "password": buyerPassword, "display_name": "KOL buyer", "invite_code": invite}, "")
	mustOK(t, status, registration)
	if err := f.a.RunMailJobs(ctx, "kol-checkout-registration", 1); err != nil {
		t.Fatal(err)
	}
	f.box.mu.Lock()
	message := f.box.messages[len(f.box.messages)-1]
	f.box.mu.Unlock()
	status, verified, _ := f.call(t, "POST", "/v1/auth/verify", map[string]string{"registration_id": registration["registration_id"].(string), "code": mailVerificationCode(t, message)}, "")
	mustOK(t, status, verified)
	f.login(t, "customer", buyerEmail, buyerPassword)
	status, me, _ = f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, me)
	buyer := me["customer"].(map[string]any)["id"].(string)

	assertOffer := func(want bool) {
		t.Helper()
		status, offers, _ := f.call(t, "GET", "/v1/me/plans/"+plan.PackageID+"/offers", nil, "")
		mustOK(t, status, offers)
		rows := offers["items"].([]any)
		if (want && (len(rows) != 1 || rows[0].(map[string]any)["id"] != campaign.CampaignID)) || (!want && len(rows) != 0) {
			t.Fatalf("KOL activity offer visible=%t: %v", want, rows)
		}
	}
	quoteInput := map[string]string{"plan_id": plan.PackageID, "kol_activity_id": campaign.CampaignID}
	purchaseInput := func(funding map[string]string) map[string]any {
		t.Helper()
		status, quote, _ := f.call(t, "POST", "/v1/me/orders/quotes", quoteInput, "")
		mustOK(t, status, quote)
		if quote["kol_gift_atg"] != "0.1" {
			t.Fatal("KOL benefit missing from quote", quote)
		}
		return map[string]any{"quote_id": quote["id"], "terms_version": quote["terms_version"], "funding": funding}
	}
	assertOffer(true)
	firstInput := purchaseInput(map[string]string{"external_method_id": merchant, "fee_rule_id": rule})
	status, first, _ := f.call(t, "POST", "/v1/me/orders", firstInput, "")
	mustOK(t, status, first)
	if first["status"] != "pending" || first["payment_action"] == nil || calls.Load() != 1 {
		t.Fatal("original KVoucher checkout was not created", first, calls.Load())
	}
	original := first["id"].(string)
	assertOffer(false)

	deadline := now.Truncate(time.Microsecond).Add(-time.Hour)
	ageKVoucherCheckout(t, f, original, merchant, deadline)
	if err := f.a.DB.Exec("UPDATE commerce_orders SET expires_at=? WHERE id=?", deadline, original).Error; err != nil {
		t.Fatal(err)
	}
	expired.Store(true)
	if count, err := f.a.reconcileOpenKVoucher(ctx, 10); err != nil || count != 1 {
		t.Fatal("original channel expiry was not checked", count, err)
	}
	var terminal string
	if err := f.a.DB.Raw("SELECT kvoucher_terminal_status FROM payments_intents WHERE order_id=? AND merchant_id=?", original, merchant).Row().Scan(&terminal); err != nil || terminal != "expired" {
		t.Fatal("original channel did not record expiry", terminal, err)
	}
	if err := f.a.expireUnpaidOrders(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if order, err := f.a.Commerce.GetOrder(ctx, nil, buyer, original); err != nil || order.Status != "pending" {
		t.Fatal("channel expiry closed the reconcilable order", order.Status, err)
	}
	if receipt, err := payments.HasOrderReceipt(ctx, f.a.DB, op, original); err != nil || receipt {
		t.Fatal("original unpaid order has a receipt", receipt, err)
	}
	assertOffer(true)

	fundKOLCheckoutRetry(t, f, buyer, price)
	retryInput := purchaseInput(map[string]string{"money_balance": price.String()})
	retryKey := uuid.NewString()
	status, retry, _ := f.call(t, "POST", "/v1/me/orders", retryInput, retryKey)
	mustOK(t, status, retry)
	replacement := retry["id"].(string)
	if replacement == original || retry["status"] != "completed" {
		t.Fatal("the replacement did not use the released activity place", retry)
	}
	status, replay, _ := f.call(t, "POST", "/v1/me/orders", retryInput, retryKey)
	mustOK(t, status, replay)
	if replay["id"] != replacement || replay["status"] != "completed" {
		t.Fatal("replayed checkout returned a different order", replay)
	}
	assertOffer(false)

	verifiedAt := deadline.Add(-5 * time.Minute)
	verifiedAtMicros.Store(verifiedAt.UnixMicro())
	for _, event := range []string{"order.pins_loaded", "order.completed"} {
		acceptKVoucherTestWebhook(t, f, merchant, original, event)
		if err := f.a.RunDeliveryJobs(ctx, "kol-original-receipt", 10); err != nil {
			t.Fatal(err)
		}
	}
	order, err := f.a.Commerce.GetOrder(ctx, nil, buyer, original)
	if err != nil || order.Status != "exception" || order.ExceptionReason != commerce.CampaignFulfillmentConflictReason || order.ExternalAllocatedMoney.Cmp(price) != 0 {
		t.Fatal("original payment should remain allocated for refund review", order, err)
	}
	status, originalDetail, _ := f.call(t, "GET", "/v1/me/orders/"+original, nil, "")
	mustOK(t, status, originalDetail)
	if originalDetail["status"] != "exception" || originalDetail["paid_money"] != price.String() || originalDetail["receipt_voucher_available"] != true || originalDetail["payment_action"] != nil {
		t.Fatal("the customer cannot see the paid original order", originalDetail)
	}
	var receiptIDs []string
	if err := f.a.DB.Table("payments_verified_facts").Where("merchant_id=? AND order_id=? AND kind='receipt'", merchant, original).Pluck("receipt_id", &receiptIDs).Error; err != nil || len(receiptIDs) != 1 {
		t.Fatal("expected one original payment after repeated callbacks", receiptIDs, err)
	}
	receiptID := receiptIDs[0]
	receipt, err := f.a.Commerce.GetReceipt(ctx, nil, op, receiptID)
	if err != nil || receipt.AllocatedMoney.String() != "2.04" || receipt.PaymentFeeMoney.String() != "0.04" || !receipt.ObservedAt.Equal(verifiedAt) || receipt.PaidAt != nil {
		t.Fatal("timely original receipt was lost or mutated", receipt, err)
	}
	var delivered []string
	if err := f.a.DB.Table("commerce_deliveries").Where("order_id IN ?", []string{original, replacement}).Pluck("order_id", &delivered).Error; err != nil || len(delivered) != 1 || delivered[0] != replacement {
		t.Fatal("expected exactly one delivery, for the replacement order", delivered, err)
	}
	grants, err := f.a.Ledger.CustomerGrants(ctx, nil, op, buyer)
	if err != nil || len(grants) != 1 || grants[0].OrderID != replacement || grants[0].Total.String() != "2.1" {
		t.Fatal("expected only the replacement's purchased and KOL credit", grants, err)
	}
	if err := f.a.DB.Transaction(func(tx *gorm.DB) error {
		usage, err := f.a.Ledger.SettleUnreservedCredits(ctx, tx, op, buyer, uuid.NewString(), grants[0].Total, time.Now().UTC())
		if err != nil {
			return err
		}
		for _, event := range usage.Events {
			if err := f.a.Incentives.ObserveGrantEvent(ctx, tx, grants[0], event); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var commissions []incentives.CommissionEntry
	if err := f.a.DB.Table("incentives_commission_entries").Where("order_id IN ?", []string{original, replacement}).Find(&commissions).Error; err != nil || len(commissions) != 1 || commissions[0].OrderID != replacement || commissions[0].BeneficiaryID != kol || commissions[0].AmountMoney.String() != "0.1" {
		t.Fatal("expected commission only from usage of the replacement", commissions, err)
	}

	f.login(t, "staff", "owner@example.test", "owner-password-test")
	refundPath := "/v1/operators/" + op + "/refunds"
	status, refund, _ := f.call(t, "POST", refundPath, map[string]string{"action": "package_exception", "customer_id": buyer, "order_id": original, "reason": "unable_to_fulfill"}, "")
	mustOK(t, status, refund)
	caseID := refund["id"].(string)
	status, approved, _ := f.call(t, "POST", refundPath+"/"+caseID+"/review", map[string]string{"decision": "approve"}, "")
	mustOK(t, status, approved)
	legs, err := f.a.Remediation.Legs(ctx, nil, op, caseID)
	if err != nil || len(legs) != 1 || legs[0].ReceiptID != receiptID || legs[0].AmountMoney.String() != "2.04" {
		t.Fatal("the original payment and its fee must be refundable from the original receipt", legs, err)
	}
}

func fundKOLCheckoutRetry(t *testing.T, f *testApp, customer string, amount ledger.Decimal) {
	t.Helper()
	ctx := t.Context()
	op, owner := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	topup, err := f.a.Commerce.CreateTopUpOrder(ctx, nil, commerce.CreateTopUpInput{OperatorID: op, CustomerID: customer, BusinessKey: uuid.NewString(), ExpectedOwnershipVersion: 1, AmountMoney: amount})
	if err != nil {
		t.Fatal(err)
	}
	paidAt := time.Now().UTC()
	receipt, err := f.a.Commerce.RecordManualReceipt(ctx, nil, owner, commerce.VerifiedReceipt{OperatorID: op, ProviderReceiptID: uuid.NewString(), GrossMoney: amount, Currency: "USD", OriginalAmount: amount.String(), FeeStatus: "pending", ValuationEvidence: "synthetic USD receipt", PaidAt: &paidAt})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Commerce.AllocateReceipt(ctx, nil, commerce.AllocateReceiptInput{OperatorID: op, ActorStaffID: owner, BusinessKey: uuid.NewString(), ReceiptID: receipt.ID, OrderID: topup.ID, AmountMoney: amount}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Commerce.Fulfill(ctx, nil, topup.ID, owner); err != nil {
		t.Fatal(err)
	}
}
