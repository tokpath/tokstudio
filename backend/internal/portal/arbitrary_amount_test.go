package portal

import (
	"net/http"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresArbitraryAmountQuoteAndVoucherDelivery(t *testing.T) {
	f, merchant, feeRule, providerCalls := setupCheckoutApp(t, "paid")
	ctx := t.Context()
	operator, owner := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	arbitrary := func(operatorID string) commerce.Package {
		t.Helper()
		var rows []commerce.Package
		if err := f.a.DB.Table("commerce_packages").Where("operator_id=? AND arbitrary_amount", operatorID).Find(&rows).Error; err != nil || len(rows) != 1 {
			t.Fatalf("expected one arbitrary package, got %v (%v)", rows, err)
		}
		return rows[0]
	}
	if err := f.a.DB.Exec("SELECT commerce_ensure_arbitrary_amount_package(?)", operator).Error; err != nil {
		t.Fatal(err)
	}
	plan := arbitrary(operator)
	child, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: owner, ParentOperatorID: operator, Kind: organization.Channel, Name: "Child"})
	if err != nil {
		t.Fatal(err)
	}
	if plan.NewPurchaseEnabled || arbitrary(child.Operator.ID).NewPurchaseEnabled {
		t.Fatal("preinstalled package must require publication")
	}
	const quotePath = "/v1/me/orders/quotes"
	status, _, _ := f.call(t, "POST", quotePath, map[string]any{"plan_id": plan.ID, "amount_money": "2"}, uuid.NewString())
	if status != http.StatusConflict {
		t.Fatal("checkout accepted an unlisted package", status)
	}
	if _, err := f.a.Commerce.PublishPackage(ctx, nil, commerce.PublishPackageInput{ActorStaffID: owner, OperatorID: operator, PackageID: plan.ID, ExpectedVersion: 1, NewPurchaseEnabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Commerce.PublishPackage(ctx, nil, commerce.PublishPackageInput{ActorStaffID: owner, OperatorID: operator, Name: "Fixed offer", PriceMoney: ledger.FromInt64(3), Period: ledger.Month, NewPurchaseEnabled: true}); err != nil {
		t.Fatal(err)
	}
	status, catalog, _ := f.call(t, "GET", "/v1/me/plans/catalog", nil, "")
	mustOK(t, status, catalog)
	first := catalog["items"].([]any)[0].(map[string]any)
	if first["id"] != plan.ID || first["arbitrary_amount"] != true || first["price_money"] != nil || first["purchase_atg"] != nil || first["auto_renew_available"] != false {
		t.Fatal("variable-price package was not listed first without a fixed price", first)
	}
	status, offers, _ := f.call(t, "GET", "/v1/me/plans/"+plan.ID+"/offers", nil, "")
	mustOK(t, status, offers)
	if len(offers["items"].([]any)) != 0 {
		t.Fatal("arbitrary package has offers", offers)
	}
	for _, input := range []map[string]any{
		{"plan_id": plan.ID, "amount_money": "0"},
		{"plan_id": plan.ID, "amount_money": "0.001"},
		{"plan_id": plan.ID, "amount_money": "2", "operator_activity_id": uuid.NewString()},
		{"plan_id": plan.ID, "amount_money": "2", "kol_activity_id": uuid.NewString()},
	} {
		if status, _, _ := f.call(t, "POST", quotePath, input, uuid.NewString()); status != http.StatusBadRequest {
			t.Fatal("invalid quote was accepted", status)
		}
	}
	key := uuid.NewString()
	quoteInput := map[string]any{"plan_id": plan.ID, "amount_money": "2"}
	status, quote, _ := f.call(t, "POST", quotePath, quoteInput, key)
	mustOK(t, status, quote)
	if quote["purchase_atg"] != "2" || quote["plan_gift_atg"] != "0" || quote["validity"] != "unlimited" {
		t.Fatal("unexpected quote", quote)
	}
	if status, replay, _ := f.call(t, "POST", quotePath, quoteInput, key); status != http.StatusOK || replay["id"] != quote["id"] {
		t.Fatal("preview did not replay", status, replay)
	}
	if status, _, _ := f.call(t, "POST", quotePath, map[string]any{"plan_id": plan.ID, "amount_money": "4"}, key); status != http.StatusConflict {
		t.Fatal("same quote key accepted a different amount", status)
	}
	const ordersPath = "/v1/me/orders"
	orderInput := map[string]any{
		"quote_id": quote["id"], "terms_version": quote["terms_version"],
		"funding": map[string]any{"external_method_id": merchant, "fee_rule_id": feeRule},
	}
	orderInput["auto_renew"] = true
	if status, _, _ := f.call(t, "POST", ordersPath, orderInput, uuid.NewString()); status != http.StatusBadRequest {
		t.Fatal("arbitrary package allowed renewal", status)
	}
	delete(orderInput, "auto_renew")
	orderKey := uuid.NewString()
	status, result, _ := f.call(t, "POST", ordersPath, orderInput, orderKey)
	mustOK(t, status, result)
	if providerCalls.Load() != 1 || result["amount_money"] != "2" || result["purchase_atg"] != "2" {
		t.Fatal(result, providerCalls.Load())
	}
	orderID := result["id"].(string)
	intent, err := f.a.Payments.PaymentIntent(ctx, operator, merchant, orderID)
	if err != nil || intent.FeeQuote == nil || intent.FeeQuote.TotalMoney.String() != "2.04" {
		t.Fatal("collection fee not preserved", intent, err)
	}
	if err := f.a.Redis.Del(ctx, f.a.temporaryKey("order-quote", quote["id"].(string))).Err(); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := f.call(t, "POST", ordersPath, orderInput, uuid.NewString()); status != http.StatusNotFound {
		t.Fatal("expired quote accepted a new order", status)
	}
	if status, replay, _ := f.call(t, "POST", ordersPath, orderInput, orderKey); status != http.StatusOK || replay["id"] != orderID {
		t.Fatal("expected the original order after quote expiry", status, replay)
	}
	for range 2 {
		if _, err := f.a.Payments.Reconcile(ctx, operator, merchant, orderID); err != nil {
			t.Fatal(err)
		}
		if err := f.a.RunDeliveryJobs(ctx, "arbitrary-amount-test", 10); err != nil {
			t.Fatal(err)
		}
	}
	var order commerce.Order
	if err := f.a.DB.Table("commerce_orders").Take(&order, "id=?", orderID).Error; err != nil || order.Status != "completed" || order.Kind != "package" || len(order.CommissionSnapshot) == 0 {
		t.Fatal("package not completed or lacked commissions snapshot", order, err)
	}
	var grant ledger.Grant
	if err := f.a.DB.Where("order_id=?", orderID).Take(&grant).Error; err != nil || grant.PaidMoney.String() != "2" || grant.Total.String() != "2" || grant.ExpiresAt != nil {
		t.Fatal("grant differs from accepted principal", grant, err)
	}
	if count, err := f.a.Commerce.CountCompletedOrders(ctx, nil, order.CustomerID); err != nil || count != 1 {
		t.Fatal("the purchase did not count as a completed package order", count, err)
	}
	plan = arbitrary(operator)
	completed := make(chan error, 2)
	var wg sync.WaitGroup
	for _, amount := range []string{"6.12", "8.35"} {
		wg.Go(func() {
			principal := ledger.MustDecimal(amount)
			got, err := f.a.Commerce.CreateOrder(ctx, nil, commerce.CreateOrderInput{
				OperatorID: operator, CustomerID: order.CustomerID, ExpectedOwnershipVersion: order.OwnershipVersion,
				QuoteID: *plan.CurrentQuoteID, BusinessKey: uuid.NewString(), AmountMoney: &principal,
			})
			if err == nil && (got.DueMoney.Cmp(principal) != 0 || got.PaidATG.Cmp(principal) != 0) {
				t.Errorf("simultaneous order was changed: %v", got)
			}
			completed <- err
		})
	}
	wg.Wait()
	close(completed)
	for err := range completed {
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestPostgresArbitraryAmountUnavailableVoucherQuoteLeavesOrderSwitchable(t *testing.T) {
	f, merchant, feeRule, providerCalls := setupCheckoutApp(t, "quote-failure")
	ctx := t.Context()
	operator, owner := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	var plan commerce.Package
	if err := f.a.DB.Table("commerce_packages").Take(&plan, "operator_id=? AND arbitrary_amount", operator).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Commerce.PublishPackage(ctx, nil, commerce.PublishPackageInput{
		ActorStaffID: owner, OperatorID: operator, PackageID: plan.ID, ExpectedVersion: 1, NewPurchaseEnabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	status, quote, _ := f.call(t, "POST", "/v1/me/orders/quotes", map[string]any{"plan_id": plan.ID, "amount_money": "2"}, uuid.NewString())
	mustOK(t, status, quote)
	orderInput := map[string]any{
		"quote_id": quote["id"], "terms_version": quote["terms_version"],
		"funding": map[string]any{"external_method_id": merchant, "fee_rule_id": feeRule},
	}
	key := uuid.NewString()
	status, result, _ := f.call(t, "POST", "/v1/me/orders", orderInput, key)
	mustOK(t, status, result)
	if result["id"] == nil || result["payment_state"] != "failed" || result["payment_action"] != nil ||
		result["method_change_allowed"] != true || result["cancel_allowed"] != true || providerCalls.Load() != 0 {
		t.Fatal("unquotable payment did not preserve the original unpaid order", result, providerCalls.Load())
	}
	if result["payment_notice"] != "当前付款方式暂不可用。请在原订单上选择其他付款方式。" {
		t.Fatal("unquotable payment did not explain how to continue", result)
	}
	status, replay, _ := f.call(t, "POST", "/v1/me/orders", orderInput, key)
	mustOK(t, status, replay)
	status, detail, _ := f.call(t, "GET", "/v1/me/orders/"+result["id"].(string), nil, "")
	mustOK(t, status, detail)
	for _, order := range []map[string]any{detail, replay} {
		if order["id"] != result["id"] || order["payment_notice"] != result["payment_notice"] ||
			order["payment_action"] != nil || order["method_change_allowed"] != true {
			t.Fatal("payment failure changed on reread", result, order)
		}
	}
	if providerCalls.Load() != 0 {
		t.Fatal("reading or replaying the order created a provider checkout", providerCalls.Load())
	}
}
