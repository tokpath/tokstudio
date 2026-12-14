package portal

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestSupplyProofAndStockTransfer(t *testing.T) {
	f := setupPortal(t)
	ops := riskOperators(t, f)
	platform, oem, channel := ops[organization.Platform], ops[organization.OEM], ops[organization.Channel]
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	if err := f.a.DB.Exec("UPDATE organization_operators SET lifecycle='active' WHERE id IN ?", []string{oem, channel}).Error; err != nil {
		t.Fatal(err)
	}
	path := func(id string) string { return "/v1/operators/" + id + "/atg/" }
	data := map[string]any{"buyer_id": oem, "amount": "25.55", "currency": "CNY", "quantity": "1000", "reference": "f-1", "received_at": time.Now().UTC()}
	post := func(payload []byte, key string) (int, map[string]any) {
		var b bytes.Buffer
		writer := multipart.NewWriter(&b)
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		if err = writer.WriteField("data", string(raw)); err != nil {
			t.Fatal(err)
		}
		part, err := writer.CreatePart(textproto.MIMEHeader{"Content-Disposition": {`form-data; name="file"; filename="proof.pdf"`}, "Content-Type": {"application/pdf"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = part.Write(payload); err != nil {
			t.Fatal(err)
		}
		if err = writer.Close(); err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest("POST", f.server.URL+path(platform)+"supplies", &b)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Origin", f.server.URL)
		req.Header.Set("X-CSRF-Token", f.csrf)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		req.Header.Set("Idempotency-Key", key)
		res, err := f.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out := map[string]any{}
		if err = json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, out
	}
	stock := func(op, n string) {
		t.Helper()
		st, err := f.a.ATG.Stock(t.Context(), nil, op)
		if err != nil || st.Balance.String() != n || st.Held.Sign() != 0 {
			t.Fatal(st, n, err)
		}
	}
	if status, _ := post([]byte("not a real PDF"), uuid.NewString()); status == 200 {
		t.Fatal("bad file accepted")
	}
	f.a.Operations.InvoiceStore = nil
	if status, _ := post(workspaceInvoicePDF(), uuid.NewString()); status == 200 {
		t.Fatal("unavailable storage accepted")
	}
	stock(oem, "0")
	files := &invoiceWorkspaceBlobs{data: map[string][]byte{}}
	f.a.Operations.InvoiceStore = files
	key := uuid.NewString()
	status, resp := post(workspaceInvoicePDF(), key)
	mustOK(t, status, resp)
	id := resp["id"].(string)
	for _, retry := range []string{key, uuid.NewString()} {
		status, resp = post(workspaceInvoicePDF(), retry)
		mustOK(t, status, resp)
		if resp["id"] != id {
			t.Fatal("duplicate supply")
		}
	}
	if len(files.data) != 1 {
		t.Fatal("duplicate attachment")
	}
	data["amount"] = "25.56"
	if status, _ = post(workspaceInvoicePDF(), uuid.NewString()); status != 409 {
		t.Fatal("conflicting receipt", status)
	}
	stock(oem, "1000")
	for _, op := range []string{platform, oem} {
		resp, err := f.client.Get(f.server.URL + path(op) + "supplies/" + id + "/proof")
		if err != nil {
			t.Fatal(err)
		}
		buf, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if op == platform && (resp.StatusCode != 200 || !bytes.Equal(buf, workspaceInvoicePDF())) || op == oem && (resp.StatusCode == 200 || bytes.Contains(buf, []byte("PDF-"))) {
			t.Fatal("attachment scope", resp.StatusCode)
		}
	}
	status, resp, _ = f.call(t, "GET", path(oem)+"incoming", nil, "")
	mustOK(t, status, resp)
	row := resp["items"].([]any)[0].(map[string]any)
	if row["proof_name"] != nil || row["stock_before"] != "0" || row["stock_after"] != "1000" {
		t.Fatal(row)
	}
	status, resp, _ = f.call(t, "POST", path(oem)+"supplies", map[string]any{"buyer_id": channel, "amount": "1900", "currency": "JPY", "quantity": "300", "reference": "f-2", "received_at": time.Now().UTC()}, "")
	mustOK(t, status, resp)
	sale := resp["id"].(string)
	stock(oem, "700")
	stock(channel, "300")
	status, _, _ = f.call(t, "POST", path(platform)+"reverse", map[string]string{"id": id, "reason": "cannot reverse issued balance"}, "")
	if status < 400 {
		t.Fatal("reversed sold inventory")
	}
	stock(oem, "700")
	status, resp, _ = f.call(t, "POST", path(oem)+"reverse", map[string]string{"id": sale, "reason": "typo"}, "")
	mustOK(t, status, resp)
	stock(oem, "1000")
	stock(channel, "0")
	status, resp, _ = f.call(t, "GET", path(oem)+"supplies?supply_id="+sale, nil, "")
	mustOK(t, status, resp)
	row = resp["items"].([]any)[0].(map[string]any)
	if row["supplier_before"] != "1000" || row["supplier_after"] != "700" || row["supplier_reversal_before"] != "700" || row["supplier_reversal_after"] != "1000" {
		t.Fatal("missing seller history", row)
	}
	if row["reversal_before"] != "300" || row["reversal_after"] != "0" || row["reversal_reason"] != "typo" || row["reversed_by"] == nil {
		t.Fatal(row)
	}
	t.Log("CNY 25.55 = negotiated 1000 ATG, JPY 1900 for 300 ATG, 700 / 300, reversed to 1000 / 0; encrypted receipt restricted")
}

func TestCheckoutProgressScope(t *testing.T) {
	f, _, orders := pooledInvoiceFixture(t)
	order := orders[0]
	query := "?order_id=" + order.ID + "&payment_status=paid&delivery_status=delivered"
	get := func(path string) map[string]any {
		status, out, _ := f.call(t, "GET", path+"/atg/orders"+query, nil, "")
		mustOK(t, status, out)
		rows := out["items"].([]any)
		if len(rows) != 1 {
			t.Fatalf("order missing %v", rows)
		}
		return rows[0].(map[string]any)
	}
	customer := get("/v1/me")
	if customer["delivery_status"] != "delivered" || customer["paid_at"] == nil || customer["receipts"] != nil || customer["commission_atg"] != nil {
		t.Fatal(customer)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	staff := get("/v1/operators/" + order.OperatorID)
	if staff["receipts"] == nil || len(staff["receipts"].([]any)) != 1 {
		t.Fatal(staff)
	}
}

// Exercise the scanner with real memberships. A depleted seller must be
// warned exactly once even when two workers both observe the same transition.
func TestStockAlertsAndLastChannelTransfer(t *testing.T) {
	f := setupPortal(t)
	ctx := t.Context()
	a := f.a
	ops := riskOperators(t, f)
	seller, channel, actor := ops[organization.OEM], ops[organization.Channel], a.Installation.OwnerStaffID
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(a.DB.Exec("UPDATE organization_operators SET lifecycle='active' WHERE id IN ?", []string{seller, channel}).Error)
	var owner Staff
	must(a.DB.Take(&owner, "id=?", actor).Error)
	wanted := map[string]bool{actor: true}
	for _, row := range []struct{ role, status, membership string }{
		{"finance", "active", "active"}, {"operations", "active", "active"},
		{"finance", "disabled", "active"}, {"operations", "active", "suspended"},
		{"support", "active", "active"},
	} {
		person := Staff{ID: uuid.NewString(), Email: uuid.NewString() + "@example.test", DisplayName: "Test", PasswordHash: owner.PasswordHash, Status: row.status, Version: 1, EmailVerified: true}
		must(a.DB.Create(&person).Error)
		must(a.DB.Exec("INSERT INTO organization_staff_memberships(id,operator_id,staff_id,role,status) VALUES (gen_random_uuid(),?,?,?,?)", seller, person.ID, row.role, row.membership).Error)
		if row.status == "active" && row.membership == "active" && row.role != "support" {
			wanted[person.ID] = true
		}
	}
	input := atg.SupplyInput{BuyerID: seller, Currency: "USD", Quantity: ledger.MustDecimal("1000"), Amount: ledger.MustDecimal("8"), Reference: "parent-wire"}
	_, err := a.ATG.Supply(ctx, nil, ops[organization.Platform], actor, input)
	must(err)
	must(a.stockAlerts(ctx))
	input.BuyerID = channel
	type transfer struct {
		record atg.Supply
		err    error
	}
	done := make(chan transfer, 2)
	start := make(chan struct{})
	for _, ref := range []string{"A", "B"} {
		in := input
		in.Reference = ref
		go func() { <-start; st, e := a.ATG.Supply(ctx, nil, seller, actor, in); done <- transfer{st, e} }()
	}
	close(start)
	var sale atg.Supply
	failed := 0
	for range 2 {
		r := <-done
		if errors.Is(r.err, atg.ErrStock) {
			failed++
			continue
		}
		must(r.err)
		sale = r.record
	}
	if failed != 1 || sale.ID == "" {
		t.Fatal("last supply should be issued once", failed)
	}
	input.Reference = sale.Reference
	retry, err := a.ATG.Supply(ctx, nil, seller, actor, input)
	must(err)
	if retry.ID != sale.ID {
		t.Fatal("repeated transfer")
	}
	check := func(left, right, outflow string) {
		t.Helper()
		at := sale.CreatedAt.UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
		stocks, err := a.ATG.Stocks(ctx, nil, []string{seller, channel}, at)
		must(err)
		if len(stocks) != 2 {
			t.Fatal("missing stock")
		}
		for _, s := range stocks {
			if s.OperatorID == seller && (s.Available.String() != left || s.Outflow.String() != outflow) ||
				s.OperatorID == channel && (s.Available.String() != right || s.Outflow.String() != "0") {
				t.Fatal("incorrect transfer or outflow", s)
			}
		}
	}
	check("0", "1000", "1000")
	scans := make(chan error, 2)
	for range 2 {
		go func() { scans <- a.stockAlerts(ctx) }()
	}
	for range 2 {
		must(<-scans)
	}
	must(a.stockAlerts(ctx))
	var people []string
	must(a.DB.Table("operations_notifications").Where("operator_id=? AND reference='atg:inventory'", seller).Pluck("recipient_id", &people).Error)
	for _, id := range people {
		if !wanted[id] {
			t.Fatal("unexpected or duplicate recipient")
		}
		delete(wanted, id)
	}
	if len(wanted) != 0 {
		t.Fatal("missing notice", len(wanted))
	}
	_, err = a.ATG.ReverseSupply(ctx, nil, seller, actor, sale.ID, "mistaken transfer")
	must(err)
	check("1000", "0", "0")
	t.Log("1 of 2 transfers executed, owner + finance + operations notified once, reversing restored both stocks and net outflow")
}
