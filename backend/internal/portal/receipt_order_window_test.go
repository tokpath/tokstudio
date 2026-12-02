package portal

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
		late                            bool
	}{
		{name: "first verified after reservation", age: 61 * time.Minute, paid: time.Minute, late: true},
		{name: "paid after checkout", age: 30 * time.Minute, paid: 29 * time.Minute, late: true},
		{name: "timely original funds", age: time.Minute, paid: 30 * time.Second},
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
			receipt, err := f.a.Commerce.RecordManualReceipt(ctx, nil, owner, commerce.VerifiedReceipt{VerifiedOrderID: &order.ID,
				OperatorID: op, ProviderReceiptID: uuid.NewString(), GrossMoney: ledger.FromInt64(20), Currency: "USD", OriginalAmount: "20",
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
			if item["id"] != receipt.ID || values["verified_order_id"] != order.ID {
				t.Fatal("search omitted the original order", item)
			}
			actions := item["allowed_actions"].([]any)
			if scenario.late {
				if values["receipt_review_status"] != "late_payment_review" || len(actions) != 0 {
					t.Fatal("late receipt offered normal allocation", item)
				}
			} else if values["receipt_review_status"] != nil || len(actions) != 1 || actions[0] != "allocate" {
				t.Fatal("timely original receipt lost its allocation action", item)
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
