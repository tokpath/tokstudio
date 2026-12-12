package portal

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	platformcrypto "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
)

func TestPostgresKVoucherIntentWakesListenerAfterCommit(t *testing.T) {
	f := setupPortal(t)
	ctx, cancel := context.WithCancel(t.Context())
	wake := make(chan struct{}, 1)
	done := make(chan error, 1)
	go func() { done <- f.a.listenKVoucherChecks(ctx, wake) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	select {
	case <-wake:
	case <-time.After(5 * time.Second):
		t.Fatal("listener did not subscribe")
	}
	if wait, err := f.a.nextKVoucherCheck(ctx); err != nil || wait != kvoucherFallbackInterval {
		t.Fatal("empty queue did not use sparse fallback", wait, err)
	}
	op, owner := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	merchant, err := f.a.Payments.SaveMerchant(ctx, owner, payments.Merchant{ID: uuid.NewString(), OperatorID: op, Driver: "kvoucher", Enabled: true, Credentials: map[string]string{"kvoucher_api_key": "key", "kvoucher_api_secret": "secret", "currency": "USD"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	tx := f.a.DB.Begin()
	defer tx.Rollback()
	if err = tx.Exec(`INSERT INTO payments_intents(merchant_id,order_id,operator_id,fingerprint,state,order_ciphertext,provider_id,created_at,updated_at)
 VALUES(?,?,?,'fixture','created','sealed','42',now(),now())`, merchant.ID, uuid.NewString(), op).Error; err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
		t.Fatal("lookup was woken before the intent committed")
	case <-time.After(50 * time.Millisecond):
	}
	if err = tx.Commit().Error; err != nil {
		t.Fatal(err)
	}
	select {
	case <-wake:
	case <-time.After(5 * time.Second):
		t.Fatal("committed intent did not wake the worker")
	}
}

func TestKVoucherWaitingErrorsDoNotStopTheBatch(t *testing.T) {
	if !paymentStillWaiting(payments.ErrNotFinal) || !paymentStillWaiting(payments.ErrUnpaid) || !paymentStillWaiting(payments.ErrProvider) || !paymentStillWaiting(payments.ErrAwaitingSettlement) || paymentStillWaiting(errors.New("database down")) {
		t.Fatal("only an unfinished channel read should be skipped")
	}
}

func TestPostgresOpenKVoucherChecksSkipFreshClosedAndManualOrders(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	f.registered(t, "kvoucher-lookup@example.test")
	var customerID string
	if err := f.a.DB.Raw("SELECT customer_id FROM organization_customer_identities WHERE email_normalized=? AND is_current", "kvoucher-lookup@example.test").Scan(&customerID).Error; err != nil || customerID == "" {
		t.Fatal(err, customerID)
	}
	op, owner := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	kvoucher, err := f.a.Payments.SaveMerchant(t.Context(), owner, payments.Merchant{ID: uuid.NewString(), OperatorID: op, Driver: "kvoucher", Enabled: true, Credentials: map[string]string{"kvoucher_api_key": "key", "kvoucher_api_secret": "secret", "currency": "USD"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	manual, err := f.a.Payments.SaveMerchant(t.Context(), owner, payments.Merchant{ID: uuid.NewString(), OperatorID: op, Driver: "manual", Enabled: true, Credentials: map[string]string{"currency": "USD", "recipient_reference": "TEST-ONLY", "instructions": "synthetic transfer"}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	zero := ledger.MustDecimal("0")
	create := func(key string, status string, expires time.Time) string {
		t.Helper()
		id := uuid.NewString()
		order := commerce.Order{ID: id, OperatorID: op, OriginalOperatorID: op, OriginalOwnershipVersion: 1, BrandID: f.a.Installation.BrandID, CustomerID: customerID, OwnershipVersion: 1, BusinessKey: key, Fingerprint: key, Kind: "package", DueMoney: ledger.MustDecimal("80"), PaidATG: ledger.MustDecimal("80"), PackageGiftATG: ledger.MustDecimal("20"), MerchantGiftATG: zero, KOLGiftATG: zero, InternalMoney: zero, CommissionMoney: zero, ExternalAllocatedMoney: zero, InternalStatus: "none", CoverageStatus: "none", Status: status, Period: ledger.Month, Timezone: "UTC", ExpiresAt: expires, CreatedAt: expires.Add(-commerce.UnpaidPaymentWindow)}
		if err := f.a.DB.Table("commerce_orders").Create(&order).Error; err != nil {
			t.Fatal(err)
		}
		return id
	}
	intent := func(merchant, orderID string, updated time.Time) {
		t.Helper()
		if err := f.a.DB.Table("payments_intents").Create(map[string]any{"merchant_id": merchant, "order_id": orderID, "operator_id": op, "fingerprint": orderID, "state": "created", "order_ciphertext": "sealed", "provider_id": "42", "created_at": updated, "updated_at": updated}).Error; err != nil {
			t.Fatal(err)
		}
	}
	ready := create("kvoucher-ready", "pending", now.Add(commerce.UnpaidPaymentWindow-time.Minute))
	fresh := create("kvoucher-fresh", "pending", now.Add(commerce.UnpaidPaymentWindow))
	closed := create("kvoucher-closed", "closed", now.Add(commerce.UnpaidPaymentWindow-time.Minute))
	expired := create("kvoucher-expired", "pending", now.Add(-time.Minute))
	pastHold := create("kvoucher-past-hold", "pending", now.Add(-41*time.Minute))
	bank := create("manual-bank", "pending", now.Add(commerce.UnpaidPaymentWindow-time.Minute))
	for _, orderID := range []string{closed, expired, pastHold} {
		if err := f.a.DB.Create(&checkoutRow{OrderID: orderID, CustomerID: customerID, MerchantID: &manual.ID, CreatedAt: now}).Error; err != nil {
			t.Fatal(err)
		}
	}
	intent(kvoucher.ID, ready, now.Add(-time.Minute))
	intent(kvoucher.ID, fresh, now)
	intent(kvoucher.ID, closed, now.Add(-time.Minute))
	intent(kvoucher.ID, expired, now.Add(-time.Minute))
	intent(kvoucher.ID, pastHold, now.Add(-time.Minute))
	intent(manual.ID, bank, now.Add(-time.Minute))
	rows, err := f.a.openKVoucherChecks(t.Context(), 10)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, row := range rows {
		found[row.OrderID] = true
	}
	if len(rows) != 2 || !found[ready] || !found[expired] {
		t.Fatalf("%+v", rows)
	}
	if claimed, err := f.a.openKVoucherChecks(t.Context(), 10); err != nil || len(claimed) != 0 {
		t.Fatalf("a second worker took an in-flight lookup: %+v %v", claimed, err)
	}
	if err := f.a.DB.Exec(`UPDATE payments_intents SET kvoucher_next_check_at=clock_timestamp()-interval '1 second'
 WHERE merchant_id=? AND order_id=?`, kvoucher.ID, ready).Error; err != nil {
		t.Fatal(err)
	}
	if resumed, err := f.a.openKVoucherChecks(t.Context(), 10); err != nil || len(resumed) != 1 || resumed[0].OrderID != ready {
		t.Fatalf("a replacement worker could not reclaim the original intent: %+v %v", resumed, err)
	}
	seen := map[string]bool{}
	for i := 0; i < 11; i++ {
		id := create("unresolved-in-window-"+uuid.NewString(), "pending", now.Add(-time.Minute))
		intent(kvoucher.ID, id, now.Add(-2*time.Minute))
		old := create("old-unresolved-"+uuid.NewString(), "pending", now.Add(-2*time.Hour))
		intent(kvoucher.ID, old, now.Add(-2*time.Hour))
	}
	for i := 0; i < 4; i++ {
		batch, err := f.a.openKVoucherChecks(t.Context(), 3)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range batch {
			if seen[row.OrderID] {
				t.Fatal("a waiting payment starved newer payments")
			}
			seen[row.OrderID] = true
		}
	}
	if len(seen) != 11 || seen[pastHold] || seen[closed] {
		t.Fatal("the active window did not drain in bounded batches", seen)
	}

}

func ageKVoucherCheckout(t *testing.T, f *testApp, id, merchant string, expires time.Time) {
	t.Helper()
	var cipher string
	if err := f.a.DB.Raw(`SELECT order_ciphertext FROM payments_intents WHERE merchant_id=? AND order_id=?`, merchant, id).Row().Scan(&cipher); err != nil {
		t.Fatal(err)
	}
	key := f.a.Payments.EncryptionKey
	plain, err := platformcrypto.Open(key, cipher)
	if err != nil {
		t.Fatal(err)
	}
	var order payments.Order
	if err = json.Unmarshal([]byte(plain), &order); err != nil {
		t.Fatal(err)
	}
	order.ExpiresAt, order.AcceptedAt = expires, expires.Add(-commerce.UnpaidPaymentWindow)
	if order.PaymentQuote != nil {
		order.PaymentQuote.ExpiresAt, order.PaymentQuote.QuotedAt = expires, order.AcceptedAt
	}
	raw, err := json.Marshal(order)
	if err != nil {
		t.Fatal(err)
	}
	cipher, err = platformcrypto.Seal(key, string(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Exec(`UPDATE payments_intents SET order_ciphertext=?,updated_at=clock_timestamp()-interval '1 minute',kvoucher_next_check_at=NULL
 WHERE merchant_id=? AND order_id=?`, cipher, merchant, id).Error; err != nil {
		t.Fatal(err)
	}
}

func TestPostgresKVoucherBackoffRespectsTheOriginalDeadline(t *testing.T) {
	var paid, unavailable atomic.Bool
	f, merchant, rule, _ := setupCheckoutWithLookup(t, "success", &paid, func() (string, time.Time) {
		if unavailable.Load() {
			return "provider-unavailable", time.Time{}
		}
		return "", time.Time{}
	})
	status, order, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, uuid.NewString())
	mustOK(t, status, order)
	id := order["id"].(string)
	for _, scenario := range []struct {
		untilExpiry, interval time.Duration
		unavailable           bool
	}{
		{5 * time.Minute, 15 * time.Second, false},
		{5 * time.Minute, time.Minute, true},
		{-5 * time.Minute, time.Minute, false},
		{-39*time.Minute - 30*time.Second, 30 * time.Second, true},
	} {
		unavailable.Store(scenario.unavailable)
		expires := time.Now().UTC().Add(scenario.untilExpiry)
		if err := f.a.DB.Exec("UPDATE commerce_orders SET created_at=?,expires_at=? WHERE id=?", expires.Add(-commerce.UnpaidPaymentWindow), expires, id).Error; err != nil {
			t.Fatal(err)
		}
		ageKVoucherCheckout(t, f, id, merchant, expires)
		if checked, err := f.a.reconcileOpenKVoucher(t.Context(), 10); checked != 1 || err != nil {
			t.Fatal(scenario, checked, err)
		}
		var seconds float64
		if err := f.a.DB.Raw(`SELECT EXTRACT(EPOCH FROM kvoucher_next_check_at-statement_timestamp()) FROM payments_intents WHERE merchant_id=? AND order_id=?`, merchant, id).Row().Scan(&seconds); err != nil {
			t.Fatal(err)
		}
		if seconds < scenario.interval.Seconds()-2 || seconds > scenario.interval.Seconds() {
			t.Fatalf("deadline offset %s scheduled in %f seconds, want %s", scenario.untilExpiry, seconds, scenario.interval)
		}
		if checked, err := f.a.reconcileOpenKVoucher(t.Context(), 10); checked != 0 || err != nil {
			t.Fatal("another worker ignored the durable poll deadline", checked, err)
		}
	}
	expires := time.Now().UTC().Add(-41 * time.Minute)
	if err := f.a.DB.Exec("UPDATE commerce_orders SET created_at=?,expires_at=? WHERE id=?", expires.Add(-commerce.UnpaidPaymentWindow), expires, id).Error; err != nil {
		t.Fatal(err)
	}
	ageKVoucherCheckout(t, f, id, merchant, expires)
	if checked, err := f.a.reconcileOpenKVoucher(t.Context(), 10); checked != 0 || err != nil {
		t.Fatal("upstream outage extended the original reservation window", checked, err)
	}
	if wait, err := f.a.nextKVoucherCheck(t.Context()); err != nil || wait != kvoucherFallbackInterval {
		t.Fatal("the expired order kept a recurring check", wait, err)
	}
}

func TestPostgresKVoucherWebhookRejectionDiagnostics(t *testing.T) {
	f, merchant, rule, _ := setupCheckoutApp(t, "success")
	status, out, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, "")
	mustOK(t, status, out)
	op := f.a.Installation.OperatorID
	m, err := f.a.Payments.Merchant(t.Context(), op, merchant)
	if err != nil || m.Credentials["webhook_secret"] == "" {
		t.Fatal("missing merchant", err)
	}
	key := sha256.Sum256([]byte(m.Credentials["webhook_secret"]))
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	for _, tc := range []struct{ reason, ref string }{
		{"signature", out["id"].(string)}, {"payload", ""}, {"order_not_found", uuid.NewString()}, {"conflict", out["id"].(string)},
	} {
		logs.Reset()
		body := fmt.Sprintf(`{"event_id":"private-event","event":"order.payment_verified","data":{"id":999,"metadata":{"order_ref":%q}}}`, tc.ref)
		mac := hmac.New(sha256.New, []byte(hex.EncodeToString(key[:])))
		mac.Write([]byte(body))
		if tc.reason == "signature" {
			body += "\n"
		}
		req, err := http.NewRequestWithContext(t.Context(), "POST", f.server.URL+"/v1/payments/webhooks/kvoucher/"+op, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-KVoucher-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		res, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		requestID := res.Header.Get("X-Request-ID")
		if res.StatusCode != http.StatusBadRequest || requestID == "" || !strings.Contains(logs.String(), "request_id="+requestID+" reason="+tc.reason) {
			t.Fatal("unexpected rejection", tc.reason, res.StatusCode, logs.String())
		}
		for _, private := range []string{"private-event", "sha256=", m.Credentials["webhook_secret"]} {
			if strings.Contains(logs.String(), private) {
				t.Fatal("sensitive webhook data logged")
			}
		}
	}
	var count int64
	if err := f.a.DB.Table("payments_webhook_inbox").Where("merchant_id=?", merchant).Count(&count).Error; err != nil || count != 0 {
		t.Fatal("rejected event entered payment inbox", count, err)
	}
}

func queueKVoucherTestWebhook(t *testing.T, f *testApp, merchant, orderID, event string) string {
	t.Helper()
	eventID := uuid.NewString()
	body := fmt.Sprintf(`{"event_id":%q,"event":%q,"data":{"id":51,"metadata":{"order_ref":%q}}}`, eventID, event, orderID)
	sendKVoucherWebhook(t, f, merchant, body, http.StatusOK)
	return eventID
}

func sendKVoucherWebhook(t *testing.T, f *testApp, merchant, body string, want int) {
	t.Helper()
	op := f.a.Installation.OperatorID
	m, err := f.a.Payments.Merchant(t.Context(), op, merchant)
	if err != nil || m.Credentials["webhook_secret"] == "" {
		t.Fatal("fixture has no webhook secret", err)
	}
	secret := sha256.Sum256([]byte(m.Credentials["webhook_secret"]))
	mac := hmac.New(sha256.New, []byte(hex.EncodeToString(secret[:])))
	_, _ = mac.Write([]byte(body))
	req, err := http.NewRequestWithContext(t.Context(), "POST", f.server.URL+"/v1/payments/webhooks/kvoucher/"+op, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-KVoucher-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("callback returned %d, want %d", resp.StatusCode, want)
	}
}

func acceptKVoucherTestWebhook(t *testing.T, f *testApp, merchant, orderID, event string) {
	t.Helper()
	eventID := queueKVoucherTestWebhook(t, f, merchant, orderID, event)
	if _, err := f.a.Payments.ProcessInbox(t.Context(), merchant, eventID); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresKVoucherTimelyEvidenceRestartsOriginalDelivery(t *testing.T) {
	var paid atomic.Bool
	var verifiedAtMicros atomic.Int64
	f, merchant, rule, _ := setupCheckoutWithLookup(t, "success", &paid, func() (string, time.Time) {
		if timestamp := verifiedAtMicros.Load(); timestamp != 0 {
			return "pins_loaded", time.UnixMicro(timestamp).In(time.FixedZone("provider +08", 8*60*60))
		}
		return "", time.Time{}
	})
	status, order, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, uuid.NewString())
	mustOK(t, status, order)
	id := order["id"].(string)
	f.useSinglePaymentConnection(t)
	deadline := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
	ageKVoucherCheckout(t, f, id, merchant, deadline)
	if err := f.a.DB.Exec("UPDATE commerce_orders SET expires_at=?,created_at=? WHERE id=?", deadline, deadline.Add(-commerce.UnpaidPaymentWindow), id).Error; err != nil {
		t.Fatal(err)
	}
	ctx, op := t.Context(), f.a.Installation.OperatorID
	paid.Store(true)
	if count, err := f.a.reconcileOpenKVoucher(ctx, 10); count != 1 || err != nil {
		t.Fatal("an unresolved old checkout was not verified", count, err)
	}
	var receiptID string
	if err := f.a.DB.Raw("SELECT receipt_id FROM payments_verified_facts WHERE merchant_id=? AND order_id=?", merchant, id).Row().Scan(&receiptID); err != nil || receiptID == "" {
		t.Fatal("actual funds did not become a receipt", receiptID, err)
	}
	if err := f.a.RunDeliveryJobs(ctx, "kvoucher-unverified-timing", 10); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.a.Commerce.GetReceipt(ctx, nil, op, receiptID)
	if err != nil || !receipt.AllocatedMoney.IsZero() || receipt.PaidAt != nil || !receipt.ObservedAt.After(deadline) {
		t.Fatal("recorded funds were allocated without timely evidence", receipt, err)
	}
	var job jobs.Job
	if err = f.a.DB.Take(&job, "queue='portal-delivery' AND business_key=?", receiptID+":"+id).Error; err != nil || job.Attempts != 1 {
		t.Fatal("initial delivery attempt was not tracked", job, err)
	}
	if err = f.a.DB.Exec(`UPDATE durable_jobs SET status='dead',attempts=max_attempts,exhausted_at=clock_timestamp() WHERE id=?`, job.ID).Error; err != nil {
		t.Fatal(err)
	}
	verifiedAt := deadline.Add(-5 * time.Minute)
	verifiedAtMicros.Store(verifiedAt.UnixMicro())
	if err = f.a.DB.Exec("UPDATE payments_merchants SET enabled=false WHERE id=?", merchant).Error; err != nil {
		t.Fatal(err)
	}
	acceptKVoucherTestWebhook(t, f, merchant, id, "order.pins_loaded")
	if err = f.a.DB.Take(&job, "id=?", job.ID).Error; err != nil || job.Status != "pending" || job.Attempts != 20 || job.MaxAttempts <= job.Attempts || job.ExhaustedAt != nil {
		t.Fatal("timely payment evidence did not revive the original job", job, err)
	}
	receipt, err = f.a.Commerce.GetReceipt(ctx, nil, op, receiptID)
	if err != nil || !receipt.ObservedAt.Equal(verifiedAt) || receipt.PaidAt != nil {
		t.Fatal("verification bound was lost or used as the actual payment time", receipt, err)
	}
	if err = f.a.RunDeliveryJobs(ctx, "kvoucher-confirmed-timing", 10); err != nil {
		t.Fatal(err)
	}
	var delivered commerce.Order
	if err = f.a.DB.Table("commerce_orders").Take(&delivered, "id=?", id).Error; err != nil || delivered.Status != "completed" {
		t.Fatal("the timely original payment was not delivered", delivered.Status, err)
	}
	acceptKVoucherTestWebhook(t, f, merchant, id, "order.completed")
	if err = f.a.DB.Take(&job, "id=?", job.ID).Error; err != nil || job.Status != "completed" || job.Attempts != 21 {
		t.Fatal("a repeated callback revived completed delivery", job, err)
	}
}

func TestPostgresKVoucherTerminalReviewFindsRetailAndProcurementOriginals(t *testing.T) {
	var paid, terminal, rejected atomic.Bool
	var verifiedAt atomic.Int64
	terminal.Store(true)
	f, merchant, rule, _ := setupCheckoutWithLookup(t, "success", &paid, func() (string, time.Time) {
		if rejected.Load() {
			return "rejected", time.Time{}
		}
		if paid.Load() {
			return "pins_loaded", time.UnixMicro(verifiedAt.Load()).UTC()
		}
		if terminal.Load() {
			return "refunded", time.Time{}
		}
		return "", time.Time{}
	})
	status, order, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, uuid.NewString())
	mustOK(t, status, order)
	id := order["id"].(string)
	deadline := time.Now().UTC().Add(-5 * time.Minute)
	ageKVoucherCheckout(t, f, id, merchant, deadline)
	if err := f.a.DB.Exec("UPDATE commerce_orders SET created_at=?,expires_at=? WHERE id=?", deadline.Add(-commerce.UnpaidPaymentWindow), deadline, id).Error; err != nil {
		t.Fatal(err)
	}
	ctx, op, owner := t.Context(), f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	if count, err := f.a.reconcileOpenKVoucher(ctx, 10); count != 1 || err != nil {
		t.Fatal(count, err)
	}
	if err := f.a.expireUnpaidOrders(ctx, 10); err != nil {
		t.Fatal(err)
	}
	var pending string
	if err := f.a.DB.Raw("SELECT status FROM commerce_orders WHERE id=?", id).Row().Scan(&pending); err != nil || pending != "pending" {
		t.Fatal("refund status became proof of no collection", pending, err)
	}
	if err := f.a.DB.Exec(`UPDATE payments_intents SET kvoucher_next_check_at=clock_timestamp()-interval '5 minutes' WHERE order_id=?`, id).Error; err != nil {
		t.Fatal(err)
	}
	if count, err := f.a.reconcileOpenKVoucher(ctx, 10); count != 0 || err != nil {
		t.Fatal("terminal attempt was still scheduled", count, err)
	}
	child, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: owner, ParentOperatorID: op, Kind: organization.Channel, Name: "KVoucher review buyer"})
	if err != nil {
		t.Fatal(err)
	}
	invite, err := f.a.Organization.InviteStaff(ctx, nil, owner, child.Operator.ID, "owner@example.test", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.a.Organization.AcceptStaffInvitation(ctx, nil, invite.Token, organization.VerifiedStaff{ID: owner, Email: "owner@example.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	quote, err := f.a.Cooperation.PublishPurchaseQuote(ctx, nil, owner, cooperation.PurchaseQuote{SupplierID: op, BuyerID: child.Operator.ID, GiftTiers: []cooperation.PurchaseGiftTier{{}}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	purchase, err := f.a.Cooperation.CreatePurchaseOrder(ctx, nil, owner, child.Operator.ID, quote.ID, uuid.NewString(), ledger.FromInt64(2))
	if err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	status, result, _ := f.call(t, "POST", "/v1/operators/"+child.Operator.ID+"/procurement/"+purchase.ID+"/checkout", map[string]any{"merchant_id": merchant, "fee_rule_id": rule}, uuid.NewString())
	mustOK(t, status, result)
	terminal.Store(false)
	purchaseDeadline := time.Now().UTC().Add(-5 * time.Minute)
	purchaseCreatedAt := purchaseDeadline.Add(-commerce.UnpaidPaymentWindow)
	if err = f.a.DB.Exec("UPDATE cooperation_purchase_orders SET created_at=?,expires_at=? WHERE id=?", purchaseCreatedAt, purchaseDeadline, purchase.ID).Error; err != nil {
		t.Fatal(err)
	}
	ageKVoucherCheckout(t, f, purchase.ID, merchant, purchaseDeadline)
	if count, err := f.a.reconcileOpenKVoucher(ctx, 10); count != 1 || err != nil {
		t.Fatal("expired procurement checkout was not found", count, err)
	}
	var nextWait float64
	if err := f.a.DB.Raw(`SELECT EXTRACT(EPOCH FROM kvoucher_next_check_at-statement_timestamp()) FROM payments_intents WHERE merchant_id=? AND order_id=?`, merchant, purchase.ID).Row().Scan(&nextWait); err != nil || nextWait < 58 || nextWait > 60 {
		t.Fatal("procurement did not use the expired original payment window", nextWait, err)
	}
	terminal.Store(true)
	acceptKVoucherTestWebhook(t, f, merchant, purchase.ID, "order.refunded")
	if err = f.a.DB.Exec(`INSERT INTO payments_intents(merchant_id,order_id,operator_id,fingerprint,state,order_ciphertext,provider_id,
 created_at,updated_at,kvoucher_terminal_status,kvoucher_terminal_checked_at)
 SELECT ?,gen_random_uuid()::text,?,'fixture','created','sealed',n::text,now(),now(),'rejected',now()-interval '1 day'
 FROM generate_series(100,149) n`, merchant, op).Error; err != nil {
		t.Fatal(err)
	}
	base := "/v1/operators/" + op
	status, page, _ := f.call(t, "GET", base+"/payments?view=kvoucher-review", nil, "")
	mustOK(t, status, page)
	rows := page["items"].([]any)
	if len(rows) != 50 || page["next_cursor"] == nil {
		t.Fatal("terminal review is not bounded", len(rows), page["next_cursor"])
	}
	for n, original := range []string{purchase.ID, id} {
		row := rows[n].(map[string]any)
		entry := row["values"].(map[string]any)
		link := "/manage/" + op + "/orders?record=" + original
		actions := row["allowed_actions"].([]any)
		if entry["order_id"] != original || entry["manage_url"] != link || entry["provider_id"] != "51" || len(actions) != 1 || actions[0] != "confirm_kvoucher_refund" {
			t.Fatal("review could not locate the affected original order", entry)
		}
		status, context, _ := f.call(t, "GET", base+"/order-context/"+original, nil, "")
		mustOK(t, status, context)
		if context["subject"].(map[string]any)["id"] != original {
			t.Fatal("the original order link could not reach the scoped workspace", context)
		}
	}
	status, next, _ := f.call(t, "GET", base+"/payments?view=kvoucher-review&cursor="+page["next_cursor"].(string), nil, "")
	mustOK(t, status, next)
	if len(next["items"].([]any)) != 2 {
		t.Fatal("terminal review pagination duplicated or skipped rows", next)
	}
	status, other, _ := f.call(t, "GET", "/v1/operators/"+child.Operator.ID+"/payments?view=kvoucher-review&q="+purchase.ID, nil, "")
	mustOK(t, status, other)
	if len(other["items"].([]any)) != 0 {
		t.Fatal("the buyer could see the supplier's financial review", other)
	}
	verifiedAt.Store(purchaseDeadline.Add(-time.Minute).UnixMicro())
	paid.Store(true)
	acceptKVoucherTestWebhook(t, f, merchant, purchase.ID, "order.pins_loaded")
	status, resolved, _ := f.call(t, "GET", base+"/payments?view=kvoucher-review&q="+purchase.ID, nil, "")
	mustOK(t, status, resolved)
	if list := resolved["items"].([]any); len(list) != 1 || list[0].(map[string]any)["values"].(map[string]any)["channel_status"] != "已退款" {
		t.Fatal("receipt verification lost the channel refund under review", resolved)
	}
	var receiptID string
	if err = f.a.DB.Raw("SELECT receipt_id FROM payments_verified_facts WHERE merchant_id=? AND order_id=?", merchant, purchase.ID).Row().Scan(&receiptID); err != nil || receiptID == "" {
		t.Fatal("the original receipt was not retained", receiptID, err)
	}
	if err = f.a.RunDeliveryJobs(ctx, "kvoucher-refund-review", 10); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.a.Commerce.GetReceipt(ctx, nil, op, receiptID)
	if err != nil || !receipt.AllocatedMoney.IsZero() {
		t.Fatal("the receipt under refund review funded the purchase", receipt, err)
	}
	unpaid, err := f.a.Cooperation.CreatePurchaseOrder(ctx, nil, owner, child.Operator.ID, quote.ID, uuid.NewString(), ledger.FromInt64(2))
	if err != nil {
		t.Fatal(err)
	}
	status, result, _ = f.call(t, "POST", "/v1/operators/"+child.Operator.ID+"/procurement/"+unpaid.ID+"/checkout", map[string]any{"merchant_id": merchant, "fee_rule_id": rule}, uuid.NewString())
	mustOK(t, status, result)
	rejected.Store(true)
	acceptKVoucherTestWebhook(t, f, merchant, unpaid.ID, "order.rejected")
	var purchaseStatus, commitmentStatus string
	if err = f.a.DB.Raw(`SELECT o.status,c.status FROM cooperation_purchase_orders o JOIN cooperation_sales_commitments c
 ON c.order_id=o.id WHERE o.id=?`, unpaid.ID).Row().Scan(&purchaseStatus, &commitmentStatus); err != nil || purchaseStatus != "closed" || commitmentStatus != "released" {
		t.Fatal("the confirmed rejection kept its procurement reservation", purchaseStatus, commitmentStatus, err)
	}
	action := "/payments/" + unpaid.ID + ":" + merchant + "/confirm_kvoucher_unpaid"
	proof := map[string]string{"reference": "provider-cancelled-without-collection", "evidence": "checked the original provider order and its settlement"}
	status, _, _ = f.call(t, "POST", "/v1/operators/"+child.Operator.ID+action, proof, uuid.NewString())
	if status != http.StatusNotFound {
		t.Fatal("buyer acted on supplier's payment review", status)
	}
	status, result, _ = f.call(t, "POST", base+action, proof, uuid.NewString())
	mustOK(t, status, result)
	if err = f.a.DB.Raw(`SELECT o.status,c.status FROM cooperation_purchase_orders o JOIN cooperation_sales_commitments c
 ON c.order_id=o.id WHERE o.id=?`, unpaid.ID).Row().Scan(&purchaseStatus, &commitmentStatus); err != nil || purchaseStatus != "closed" || commitmentStatus != "released" {
		t.Fatal("independently verified unpaid purchase kept its commitment", purchaseStatus, commitmentStatus, err)
	}
}

func TestPostgresConcurrentKVoucherCallbackReusesBackgroundVerification(t *testing.T) {
	var paid atomic.Bool
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()
	f, merchant, rule, _ := setupCheckoutWithLookup(t, "success", &paid, func() (string, time.Time) {
		if calls.Add(1) == 1 {
			close(started)
			<-release
		}
		return "pins_loaded", time.Time{}
	})
	status, order, _ := f.call(t, "POST", "/v1/me/topups", map[string]any{"amount_money": "2", "external_method_id": merchant, "fee_rule_id": rule}, uuid.NewString())
	mustOK(t, status, order)
	id := order["id"].(string)
	ageKVoucherCheckout(t, f, id, merchant, time.Now().UTC().Add(5*time.Minute))
	eventID := queueKVoucherTestWebhook(t, f, merchant, id, "order.pins_loaded")
	ctx, op := t.Context(), f.a.Installation.OperatorID
	result := make(chan error, 1)
	go func() {
		_, err := f.a.reconcileOpenKVoucher(ctx, 10)
		result <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("background provider lookup did not start")
	}
	if _, err := f.a.Payments.ProcessInbox(ctx, merchant, eventID); !errors.Is(err, payments.ErrNotFinal) {
		t.Fatal("callback did not defer to in-flight verification", err)
	}
	if _, err := f.a.Payments.Reconcile(ctx, op, merchant, id); !errors.Is(err, payments.ErrNotFinal) {
		t.Fatal("manual verification did not defer to in-flight verification", err)
	}
	unblock()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Payments.ProcessInbox(ctx, merchant, eventID); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatal("another verifier queried a payment with an existing verified receipt", calls.Load())
	}
}
