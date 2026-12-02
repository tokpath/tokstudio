package portal

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

func windowedProcurement(t *testing.T, s stockFixture, age time.Duration) cooperation.PurchaseOrder {
	t.Helper()
	status, response := s.buy(t, 100)
	mustOK(t, status, response)
	id := response["id"].(string)
	if age > 0 {
		if err := s.f.a.DB.Exec(`UPDATE cooperation_purchase_orders SET (created_at,expires_at)=(
 SELECT at,at+interval '20 minutes' FROM (SELECT clock_timestamp()-(? * interval '1 second') AS at) clock)
 WHERE id=?`, age.Seconds(), id).Error; err != nil {
			t.Fatal(err)
		}
	}
	return readWindowedProcurement(t, s, id)
}

func readWindowedProcurement(t *testing.T, s stockFixture, id string) (order cooperation.PurchaseOrder) {
	t.Helper()
	if err := s.f.a.DB.Where("id=?", id).Take(&order).Error; err != nil {
		t.Fatal(err)
	}
	return order
}

func assertPurchaseCommitment(t *testing.T, s stockFixture, orderID, status string) {
	t.Helper()
	var hold cooperation.SalesCommitment
	if err := s.f.a.DB.Where("order_id=?", orderID).Take(&hold).Error; err != nil || hold.Status != status {
		t.Fatal("procurement commitment", hold.Status, err)
	}
}

func TestPostgresProcurementPaymentWindowClosesOnlyDueOrders(t *testing.T) {
	s := stockSetup(t)
	a, ctx := s.f.a, t.Context()
	merchant, otherMerchant := uuid.NewString(), uuid.NewString()
	for _, method := range []string{merchant, otherMerchant} {
		if err := a.DB.Exec(`INSERT INTO payments_merchants (id,operator_id,driver,definition,credentials_ciphertext,enabled,version)
 VALUES (?,?,'kvoucher','{}','fixture',true,1)`, method, s.oem).Error; err != nil {
			t.Fatal(err)
		}
	}
	intent := func(orderID, method, state string, observed bool) {
		t.Helper()
		if err := a.DB.Exec(`INSERT INTO payments_intents (merchant_id,order_id,operator_id,fingerprint,state,order_ciphertext,provider_id,created_at,updated_at,kvoucher_payment_observed)
 VALUES (?,?,?,'fixture',?,'fixture','fixture-payment',clock_timestamp(),clock_timestamp(),?)`, method, orderID, s.oem, state, observed).Error; err != nil {
			t.Fatal(err)
		}
	}
	wholeWindow := windowedProcurement(t, s, 21*time.Minute)
	status, result, _ := s.f.call(t, "POST", "/v1/operators/"+s.channel+"/procurement/"+wholeWindow.ID+"/checkout", map[string]string{"merchant_id": merchant}, uuid.NewString())
	problem, _ := result["error"].(map[string]any)
	if status != http.StatusConflict || problem["code"] != "order_expired" {
		t.Fatal("old order allowed a new checkout", status, result)
	}
	terminal := windowedProcurement(t, s, 0)
	intent(terminal.ID, merchant, "closed", false)
	competing := windowedProcurement(t, s, 0)
	intent(competing.ID, merchant, "closed", false)
	intent(competing.ID, otherMerchant, "outcome_unknown", false)
	withObservedFunds := windowedProcurement(t, s, 0)
	intent(withObservedFunds.ID, merchant, "closed", true)
	withClaim := windowedProcurement(t, s, 0)
	intent(withClaim.ID, merchant, "closed", false)
	if err := a.DB.Exec(`INSERT INTO payments_webhook_inbox (merchant_id,event_id,body_digest,hint,state,received_at)
 VALUES (?,?, 'fixture',jsonb_build_object('order_id',?::text,'kind','receipt'),'received',clock_timestamp())`, merchant, uuid.NewString(), withClaim.ID).Error; err != nil {
		t.Fatal(err)
	}
	unknown := windowedProcurement(t, s, 61*time.Minute)
	intent(unknown.ID, merchant, "outcome_unknown", false)

	ready, err := a.hasExpiredProcurementWork(ctx)
	if err != nil || !ready {
		t.Fatal("expiry discovery missed due work", ready, err)
	}
	candidates, err := a.procurementExpiryCandidates(ctx, 50)
	if err != nil || len(candidates) != 2 || !slices.Contains(candidates, terminal.ID) || !slices.Contains(candidates, unknown.ID) {
		t.Fatal("unexpected purchase expiry candidates", candidates, err)
	}
	if err = a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return a.closeProcurementAfterPaymentEndTx(ctx, tx, s.oem, terminal.ID)
	}); err != nil {
		t.Fatal(err)
	}
	if err = a.expireProcurementOrder(ctx, unknown.ID); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{terminal.ID: "provider_closed", unknown.ID: "reservation_expired"} {
		order := readWindowedProcurement(t, s, id)
		if order.Status != "closed" || order.ClosureReason != want || order.ClosureEvidence == "" || order.ClosedAt == nil {
			t.Fatal("missing closure evidence", order)
		}
		assertPurchaseCommitment(t, s, id, "released")
		if err = a.expireProcurementOrder(ctx, id); err != nil {
			t.Fatal("closing an already-closed order must be safe", err)
		}
	}
	for _, order := range []cooperation.PurchaseOrder{wholeWindow, competing, withObservedFunds, withClaim} {
		if stored := readWindowedProcurement(t, s, order.ID); stored.Status != "awaiting_payment" {
			t.Fatal("closed an order before the reservation ended despite a possible payment", stored)
		}
		assertPurchaseCommitment(t, s, order.ID, "active")
	}
}

func TestPostgresProcurementExpiryRacesWithOriginalAndLateReceipts(t *testing.T) {
	s := stockSetup(t)
	a, ctx, actor := s.f.a, t.Context(), s.f.a.Installation.OwnerStaffID
	record := func(t *testing.T, order cooperation.PurchaseOrder, paidAt, verifiedAt, readyAt time.Time, money int64, original bool) commerce.Receipt {
		t.Helper()
		var linked *string
		if original {
			linked = &order.ID
		}
		gross := ledger.FromInt64(money)
		receipt, err := a.Commerce.RecordReceipt(ctx, nil, commerce.VerifiedReceipt{OperatorID: s.oem, Provider: "manual", ProviderReceiptID: uuid.NewString(), GrossMoney: gross, Currency: "USD", OriginalAmount: gross.String(), FeeStatus: "pending", ValuationEvidence: "verified fixture", VerificationEvidence: "historical receipt fixture", VerifiedBy: "staff:" + actor, PaidAt: &paidAt, ObservedAt: verifiedAt, FirstVerifiedAt: verifiedAt, VerifiedOrderID: linked})
		if err != nil {
			t.Fatal(err)
		}
		if !readyAt.IsZero() {
			if err = a.DB.Table("commerce_receipts").Where("id=?", receipt.ID).Update("allocation_ready_at", readyAt).Error; err != nil {
				t.Fatal(err)
			}
		}
		return receipt
	}
	for _, tc := range []struct {
		name       string
		paidAfter  time.Duration
		firstAfter time.Duration
		readyAfter time.Duration
		amount     int64
		original   bool
		want       string
	}{
		{"verified original", 19 * time.Minute, 25 * time.Minute, 25 * time.Minute, 100, true, "completed"},
		{"verified but insufficient", 19 * time.Minute, 25 * time.Minute, 25 * time.Minute, 50, true, "closed"},
		{"paid after the checkout deadline", 21 * time.Minute, 25 * time.Minute, 25 * time.Minute, 100, true, "closed"},
		{"verified at the hard deadline", 19 * time.Minute, time.Hour, time.Hour, 100, true, "closed"},
		{"amount became clear after the hard deadline", 19 * time.Minute, 59 * time.Minute, 61 * time.Minute, 100, true, "closed"},
		{"previously unassigned receipt", 19 * time.Minute, 25 * time.Minute, 0, 100, false, "closed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			order := windowedProcurement(t, s, 61*time.Minute)
			var readyAt time.Time
			if tc.readyAfter > 0 {
				readyAt = order.CreatedAt.Add(tc.readyAfter)
			}
			receipt := record(t, order, order.CreatedAt.Add(tc.paidAfter), order.CreatedAt.Add(tc.firstAfter), readyAt, tc.amount, tc.original)
			errorsFound := make(chan error, 2)
			go func() { errorsFound <- a.expireProcurementOrder(ctx, order.ID) }()
			go func() { errorsFound <- a.deliverProcurementReceipt(ctx, s.oem, order.ID, receipt.ID) }()
			for range 2 {
				if err := <-errorsFound; err != nil {
					t.Fatal(err)
				}
			}
			stored := readWindowedProcurement(t, s, order.ID)
			if stored.Status != tc.want {
				t.Fatal(stored.Status, tc.want)
			}
			var allocations, lots int64
			if err := a.DB.Model(&cooperation.PurchaseAllocation{}).Where("order_id=?", order.ID).Count(&allocations).Error; err != nil {
				t.Fatal(err)
			}
			if err := a.DB.Model(&cooperation.ProcurementLot{}).Where("order_id=?", order.ID).Count(&lots).Error; err != nil {
				t.Fatal(err)
			}
			if tc.want == "completed" {
				if allocations != 1 || lots != 1 {
					t.Fatal("recovery did not deliver exactly once", allocations, lots)
				}
				assertPurchaseCommitment(t, s, order.ID, "fulfilled")
				return
			}
			storedReceipt, err := a.Commerce.GetReceipt(ctx, nil, s.oem, receipt.ID)
			if err != nil || allocations != 0 || lots != 0 || !stored.AllocatedMoney.IsZero() || !storedReceipt.AllocatedMoney.IsZero() {
				t.Fatal("expired procurement reallocated verified funds or lost the receipt", allocations, lots, stored, storedReceipt, err)
			}
			if tc.original {
				if _, err = a.Cooperation.PurchaseFromReceipt(ctx, nil, a.Commerce, actor, s.oem, s.quote.ID, receipt.ID, "new-purchase"); !errors.Is(err, commerce.ErrReceiptRestricted) {
					t.Fatal("late receipt lost its immutable original order", err)
				}
			}
			assertPurchaseCommitment(t, s, order.ID, "released")
		})
	}
}

func TestPostgresClosedSupplyOrderContextRecordsOnlyOriginalReceipt(t *testing.T) {
	s := stockSetup(t)
	a, ctx := s.f.a, t.Context()
	base := "/v1/operators/" + s.oem
	if err := a.DB.Exec("UPDATE organization_staff_memberships SET role='finance' WHERE staff_id=? AND operator_id=?", a.Installation.OwnerStaffID, s.oem).Error; err != nil {
		t.Fatal(err)
	}
	for _, reason := range []string{"reservation_expired", "provider_closed"} {
		t.Run(reason, func(t *testing.T) {
			var order cooperation.PurchaseOrder
			if reason == "reservation_expired" {
				order = windowedProcurement(t, s, 61*time.Minute)
				if err := a.expireProcurementOrder(ctx, order.ID); err != nil {
					t.Fatal(err)
				}
			} else {
				order = windowedProcurement(t, s, 0)
				status, detail, _ := s.f.call(t, "GET", base+"/order-context/"+order.ID, nil, "")
				mustOK(t, status, detail)
				page := detail["sections"].([]any)[0].(map[string]any)["page"].(map[string]any)
				operations := page["operations"].([]any)
				if len(operations) != 2 || operations[1].(map[string]any)["name"] != "allocate_existing" {
					t.Fatal("open supply order lost its normal receipt matching", page)
				}
				if err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
					return a.Cooperation.ClosePurchaseForPaymentWindow(ctx, tx, s.oem, order.ID, commerce.PaymentClosureProof{
						VerifiedUnpaid: true, PaymentTerminal: true, EvidenceReference: "isolated provider-confirmed closure",
					})
				}); err != nil {
					t.Fatal(err)
				}
			}
			path := base + "/order-context/" + order.ID
			status, detail, _ := s.f.call(t, "GET", path, nil, "")
			mustOK(t, status, detail)
			page := detail["sections"].([]any)[0].(map[string]any)["page"].(map[string]any)
			operations := page["operations"].([]any)
			if len(operations) != 1 || detail["subject_operations"] != nil {
				t.Fatal("closed supply order offered normal matching or delivery", detail)
			}
			action := operations[0].(map[string]any)
			fixedOrder := action["fields"].([]any)[0].(map[string]any)
			if action["name"] != "receipt" || action["path"] != "/api"+base+"/payments" || action["permission"] != "payments.manage" || fixedOrder["name"] != "order_id" || fixedOrder["kind"] != "hidden" || fixedOrder["default_value"] != order.ID {
				t.Fatal("exception receipt did not target its original order", action)
			}

			input, key := receiptForSalesOrder(order.ID, "100"), uuid.NewString()
			status, response, _ := s.f.call(t, "POST", base+"/payments", input, key)
			mustOK(t, status, response)
			message, _ := response["message"].(string)
			if response["status"] != "recorded" || !strings.Contains(message, "按异常办理") {
				t.Fatal("closed original did not record the receipt as an exception", response)
			}
			receiptID := response["id"].(string)
			status, replay, _ := s.f.call(t, "POST", base+"/payments", input, key)
			mustOK(t, status, replay)
			if replay["id"] != receiptID {
				t.Fatal("exception receipt was recorded twice", response, replay)
			}
			status, _, _ = s.f.call(t, "POST", path+"/allocate", map[string]any{"receipt_id": receiptID}, uuid.NewString())
			if status != http.StatusConflict {
				t.Fatal("closed supply order accepted normal allocation", status)
			}
			receipt, err := a.Commerce.GetReceipt(ctx, nil, s.oem, receiptID)
			if err != nil || receipt.VerifiedOrderID == nil || *receipt.VerifiedOrderID != order.ID || !receipt.AllocatedMoney.IsZero() || receipt.GrossMoney.String() != "100" || receipt.VerificationEvidence == "" || receipt.PaidAt == nil {
				t.Fatal("late payment or its evidence was lost or allocated", receipt, err)
			}
			stored := readWindowedProcurement(t, s, order.ID)
			var lots int64
			if err = a.DB.Model(&cooperation.ProcurementLot{}).Where("order_id=?", order.ID).Count(&lots).Error; err != nil || lots != 0 || stored.Status != "closed" || stored.ClosureReason != reason || !stored.AllocatedMoney.IsZero() {
				t.Fatal("exception receipt changed the order or inventory", stored, lots, err)
			}
			assertPurchaseCommitment(t, s, order.ID, "released")
			status, detail, _ = s.f.call(t, "GET", path, nil, "")
			mustOK(t, status, detail)
			page = detail["sections"].([]any)[0].(map[string]any)["page"].(map[string]any)
			items := page["items"].([]any)
			if len(items) != 1 || items[0].(map[string]any)["id"] != receiptID {
				t.Fatal("original order did not show the recorded receipt", page)
			}
		})
	}
}
