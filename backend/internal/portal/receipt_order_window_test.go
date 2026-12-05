package portal

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
)

func TestPostgresOperatorReceiptsFindsLatePaymentByOriginalOrder(t *testing.T) {
	f := setupPortal(t)
	ctx, op, owner := t.Context(), f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	f.openRegistration(t)
	const email = "late-receipts@example.test"
	f.registered(t, email)
	f.login(t, "customer", email, "customer-password-test")
	status, me, _ := f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, me)
	customer := me["customer"].(map[string]any)["id"].(string)
	if err := f.a.DB.Exec("UPDATE organization_operator_statuses SET new_purchase=true WHERE operator_id=?", op).Error; err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	for _, scenario := range []struct {
		name                            string
		age, paid, firstVerified, ready time.Duration
		late, underpaid                 bool
	}{
		{name: "first verified after reservation", age: 61 * time.Minute, paid: time.Minute, late: true},
		{name: "paid after checkout", age: 30 * time.Minute, paid: 29 * time.Minute, late: true},
		{name: "timely original funds", age: time.Minute, paid: 30 * time.Second},
		{name: "timely but insufficient principal after payer fee", age: time.Minute, paid: 30 * time.Second, underpaid: true},
		{name: "first evidence before cutoff and complete evidence after cutoff", age: 61 * time.Minute, paid: time.Minute, firstVerified: 59 * time.Minute, ready: 61 * time.Minute, late: true},
		{name: "incomplete evidence after cutoff", age: 61 * time.Minute, paid: time.Minute, firstVerified: 59 * time.Minute, late: true},
		{name: "complete evidence before cutoff and processing after cutoff", age: 61 * time.Minute, paid: time.Minute, firstVerified: 58 * time.Minute, ready: 59 * time.Minute},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			order, err := f.a.Commerce.CreateTopUpOrder(ctx, nil, commerce.CreateTopUpInput{CustomerID: customer, OperatorID: op, ExpectedOwnershipVersion: 1, BusinessKey: uuid.NewString(), AmountMoney: ledger.FromInt64(20)})
			if err != nil {
				t.Fatal(err)
			}
			created := time.Now().UTC().Add(-scenario.age)
			if err = f.a.DB.Exec("UPDATE commerce_orders SET created_at=?,expires_at=? WHERE id=?", created, created.Add(commerce.UnpaidPaymentWindow), order.ID).Error; err != nil {
				t.Fatal(err)
			}
			paid := created.Add(scenario.paid)
			paymentFee := ledger.Zero()
			if scenario.underpaid {
				paymentFee = ledger.FromInt64(1)
			}
			receipt, err := f.a.Commerce.RecordManualReceipt(ctx, nil, owner, commerce.VerifiedReceipt{VerifiedOrderID: &order.ID,
				OperatorID: op, ProviderReceiptID: uuid.NewString(), GrossMoney: ledger.FromInt64(20), PaymentFeeMoney: paymentFee, Currency: "USD", OriginalAmount: "20",
				FeeStatus: "pending", VerificationEvidence: "isolated bank receipt", ValuationEvidence: "USD", PaidAt: &paid})
			if err != nil {
				t.Fatal(err)
			}
			if scenario.firstVerified != 0 {
				var ready *time.Time
				if scenario.ready != 0 {
					stamp := created.Add(scenario.ready)
					ready = &stamp
				}
				if err = f.a.DB.Exec("UPDATE commerce_receipts SET first_verified_at=?,allocation_ready_at=? WHERE id=?", created.Add(scenario.firstVerified), ready, receipt.ID).Error; err != nil {
					t.Fatal(err)
				}
				var orderStatus string
				if err = f.a.DB.Raw("SELECT status FROM commerce_orders WHERE id=?", order.ID).Scan(&orderStatus).Error; err != nil || orderStatus != "pending" {
					t.Fatal("original order must still await the closure worker", orderStatus, err)
				}
			}
			status, page, _ := f.call(t, "GET", "/v1/operators/"+op+"/payments?q="+order.ID, nil, "")
			mustOK(t, status, page)
			items := page["items"].([]any)
			if len(items) != 1 {
				t.Fatalf("original order search returned %d receipts", len(items))
			}
			item := items[0].(map[string]any)
			values := item["values"].(map[string]any)
			if item["id"] != receipt.ID || values["verified_order_id"] != order.ID || values["original_order_id"] != order.ID {
				t.Fatal("search omitted the original order", item)
			}
			canAllocate := slices.Contains(item["allowed_actions"].([]any), "allocate")
			if scenario.late {
				if item["status"] != "late_payment_review" || values["receipt_review_status"] != "late_payment_review" || canAllocate {
					t.Fatal("late receipt offered normal allocation", item)
				}
			} else if item["status"] != "unallocated" || values["receipt_review_status"] != nil || canAllocate != !scenario.underpaid {
				t.Fatal("timely original receipt offered the wrong allocation action", item)
			}
			status, filtered, _ := f.call(t, "GET", "/v1/operators/"+op+"/payments?q="+order.ID+"&status="+item["status"].(string), nil, "")
			mustOK(t, status, filtered)
			if len(filtered["items"].([]any)) != 1 {
				t.Fatal("status filter did not recognize this receipt", filtered)
			}
		})
	}
}

func TestLatePaymentErrorsReturnBusinessConflict(t *testing.T) {
	for _, test := range []struct {
		err  error
		code string
	}{
		{commerce.ErrReservationExpired, "payment_window_expired"},
		{commerce.ErrLatePayment, "payment_window_expired"},
		{commerce.ErrTimingUnverified, "payment_timing_unverified"},
	} {
		response := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(response)
		c.Request = httptest.NewRequest("POST", "/payments/receipt/allocate", nil)
		handleError(c, test.err)
		var body struct{ Error struct{ Code string } }
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusConflict || body.Error.Code != test.code {
			t.Fatalf("expected a business conflict for %v, got %d %s", test.err, response.Code, response.Body.String())
		}
	}
}

func TestPostgresClosedRetailOrderRecordsLateOfflinePaymentForReview(t *testing.T) {
	f := setupPortal(t)
	ctx, op := t.Context(), f.a.Installation.OperatorID
	f.openRegistration(t)
	const email = "closed-order-receipt@example.test"
	f.registered(t, email)
	f.login(t, "customer", email, "customer-password-test")
	status, me, _ := f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, me)
	customer := me["customer"].(map[string]any)["id"].(string)
	if err := f.a.DB.Exec("UPDATE organization_operator_statuses SET new_purchase=true WHERE operator_id=?", op).Error; err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	for _, scenario := range []struct {
		name  string
		age   time.Duration
		proof commerce.PaymentClosureProof
	}{
		{"reservation expired", 61 * time.Minute, commerce.PaymentClosureProof{ReservationExpired: true, EvidenceReference: "test: reservation expired"}},
		{"terminal payment failure", 2 * time.Minute, commerce.PaymentClosureProof{VerifiedUnpaid: true, PaymentTerminal: true, EvidenceReference: "test: provider rejected payment"}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			order, err := f.a.Commerce.CreateTopUpOrder(ctx, nil, commerce.CreateTopUpInput{CustomerID: customer, OperatorID: op, ExpectedOwnershipVersion: 1, AmountMoney: ledger.FromInt64(20), BusinessKey: uuid.NewString()})
			if err != nil {
				t.Fatal(err)
			}
			created := order.CreatedAt.Add(-scenario.age)
			if err = f.a.DB.Exec("UPDATE commerce_orders SET created_at=?, expires_at=? WHERE id=?", created, created.Add(commerce.UnpaidPaymentWindow), order.ID).Error; err != nil {
				t.Fatal(err)
			}
			if _, err = f.a.Commerce.CloseOrder(ctx, nil, customer, order.ID, scenario.proof); err != nil {
				t.Fatal(err)
			}
			base := "/v1/operators/" + op
			orderPath := base + "/order-context/" + order.ID
			paymentSection := func() map[string]any {
				t.Helper()
				status, workspace, _ := f.call(t, "GET", orderPath+"?section=payments", nil, "")
				mustOK(t, status, workspace)
				if actions, ok := workspace["subject_operations"].([]any); ok && len(actions) != 0 {
					t.Fatal("closed order still offered delivery", actions)
				}
				for _, item := range workspace["sections"].([]any) {
					section := item.(map[string]any)
					if section["resource"] == "payments" {
						return section["page"].(map[string]any)
					}
				}
				t.Fatal("closed order did not expose its receipts")
				return nil
			}
			actions := paymentSection()["operations"].([]any)
			if len(actions) != 1 {
				t.Fatal("unexpected actions for closed order", actions)
			}
			action := actions[0].(map[string]any)
			if action["name"] != "receipt" || action["path"] != "/api"+base+"/payments" || action["description"] != orderExceptionReceiptDescription {
				t.Fatal("closed order offered a normal payment action", action)
			}
			orderField := action["fields"].([]any)[0].(map[string]any)
			if orderField["name"] != "order_id" || orderField["kind"] != "hidden" || orderField["default_value"] != order.ID {
				t.Fatal("receipt form did not preserve the original order", orderField)
			}
			status, result, _ := f.call(t, "POST", base+"/payments", map[string]any{
				"order_id": orderField["default_value"], "currency": "USD", "settlement_amount": "20", "original_amount": "20",
				"paid_at": created.Add(time.Minute), "verification_evidence": "isolated evidence of actual late payment",
			}, "")
			mustOK(t, status, result)
			receiptID := result["id"].(string)
			if result["status"] != "recorded" || result["message"] != "已登记本单真实收款，请在收款记录按异常办理。" {
				t.Fatal("recording did not show the exception outcome", result)
			}
			receipt, err := f.a.Commerce.GetReceipt(ctx, nil, op, receiptID)
			if err != nil || receipt.VerifiedOrderID == nil || *receipt.VerifiedOrderID != order.ID || !receipt.AllocatedMoney.IsZero() {
				t.Fatal("late payment was not preserved against the original order", receipt, err)
			}
			items := paymentSection()["items"].([]any)
			if len(items) != 1 || items[0].(map[string]any)["id"] != receiptID {
				t.Fatal("the order context could not find the recorded evidence", items)
			}
			status, denied, _ := f.call(t, "POST", orderPath+"/allocate", map[string]string{"receipt_id": receiptID}, "")
			if status != http.StatusConflict || denied["error"].(map[string]any)["code"] != "payment_window_expired" {
				t.Fatal("closed order accepted normal allocation of the late receipt", status, denied)
			}
			closed, err := f.a.Commerce.GetOrder(ctx, nil, customer, order.ID)
			if err != nil || closed.Status != "closed" || !closed.ExternalAllocatedMoney.IsZero() {
				t.Fatal("recording restored the closed order", closed, err)
			}
		})
	}
}
