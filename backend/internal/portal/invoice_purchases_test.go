package portal

import (
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg"
)

func pooledInvoiceFixture(t *testing.T) (*testApp, string, []atg.Order) {
	t.Helper()
	f := setupPortal(t)
	app, ctx := f.a, t.Context()
	if err := InstallRetail(ctx, app.DB, app.Installation); err != nil {
		t.Fatal(err)
	}
	if err := app.DB.Table("atg_cutover").Take(&app.Retail).Error; err != nil {
		t.Fatal(err)
	}
	op := app.Retail.OperatorID
	if err := app.DB.Exec("UPDATE organization_operator_statuses SET registration=true,new_purchase=true,activity=true WHERE operator_id=?", op).Error; err != nil {
		t.Fatal(err)
	}
	invoiceProcurementOrder(t, f, app.Installation.OperatorID, op, 200)
	if _, err := app.ATG.SaveSettings(ctx, nil, op, app.Installation.OwnerStaffID, atg.Settings{Currencies: []string{"USD"}, Instructions: "Pay the OEM"}); err != nil {
		t.Fatal(err)
	}
	f.registered(t, "pooled-invoice@example.test")
	f.login(t, "customer", "pooled-invoice@example.test", "customer-password-test")
	status, q, _ := f.call(t, "POST", "/v1/me/atg/quote", map[string]string{"quantity": "1000", "currency": "USD"}, "")
	mustOK(t, status, q)
	status, o, _ := f.call(t, "POST", "/v1/me/atg/orders", map[string]any{"token": q["token"]}, uuid.NewString())
	mustOK(t, status, o)
	var order atg.Order
	if e := app.DB.First(&order, "id=?", o["id"]).Error; e != nil {
		t.Fatal(e)
	}
	if _, e := app.ATG.Receive(ctx, nil, op, app.Installation.OwnerStaffID, atg.Receipt{OrderID: order.ID, Reference: "buy", Amount: order.Amount, Currency: order.Currency}); e != nil {
		t.Fatal(e)
	}
	return f, order.CustomerID, []atg.Order{order}
}
func errorMessage(out map[string]any) string {
	body, _ := out["error"].(map[string]any)
	message, _ := body["message"].(string)
	return message
}
