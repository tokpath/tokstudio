package portal

import (
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresManualReceiptFeeIsOptionalDetailActionAndScoped(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	op, owner := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	base := "/v1/operators/" + op + "/payments"
	paid := time.Now().UTC()
	status, response, _ := f.call(t, "POST", base, map[string]any{
		"provider_receipt_id": "manual-fee-scope", "gross_money": "10", "currency": "USD", "paid_at": paid,
	}, "")
	mustOK(t, status, response)
	id := response["id"].(string)
	online, err := f.a.Commerce.RecordReceipt(t.Context(), nil, commerce.VerifiedReceipt{
		OperatorID: op, Provider: "stripe:" + uuid.NewString(), ProviderReceiptID: "gateway-fee-scope",
		Currency: "USD", OriginalAmount: "10", GrossMoney: ledger.FromInt64(10), FeeStatus: "pending",
		RecipientReference: "gateway", PayerReference: "verified payer", PaidAt: &paid,
		ValuationEvidence: "same currency", VerificationEvidence: "verified payment", VerifiedBy: "adapter:stripe",
	})
	if err != nil {
		t.Fatal(err)
	}
	read := func() (map[string]any, map[string]map[string]any) {
		t.Helper()
		status, page, _ := f.call(t, "GET", base, nil, "")
		mustOK(t, status, page)
		rows := map[string]map[string]any{}
		for _, item := range page["items"].([]any) {
			row := item.(map[string]any)
			rows[row["id"].(string)] = row
		}
		return page, rows
	}
	page, rows := read()
	actionFound := false
	for _, raw := range page["row_operations"].([]any) {
		action := raw.(map[string]any)
		if action["name"] == confirmReceiptFeeAction {
			actionFound = action["permission"] == "payments.manage" && action["detail_only"] == true &&
				action["path"] == "/api"+base+"/{id}/"+confirmReceiptFeeAction
		}
	}
	if !actionFound || !slices.Contains(rows[id]["allowed_actions"].([]any), any(confirmReceiptFeeAction)) ||
		rows[id]["values"].(map[string]any)["original_fee_amount"] != nil ||
		slices.Contains(rows[online.ID]["allowed_actions"].([]any), any(confirmReceiptFeeAction)) {
		t.Fatal("fee action leaked outside the detail of the unconfirmed offline receipt", page)
	}
	path := base + "/" + id + "/" + confirmReceiptFeeAction
	for _, input := range []map[string]any{
		{"evidence": "bank statement"}, {"original_fee_amount": nil, "evidence": "bank statement"},
		{"original_fee_amount": "-1", "evidence": "bank statement"}, {"original_fee_amount": "11", "evidence": "bank statement"},
		{"original_fee_amount": "0"}, {"original_fee_amount": "0", "evidence": " \t "},
	} {
		status, out, _ := f.call(t, "POST", path, input, "")
		if status != 400 {
			t.Fatal("invalid or omitted fee evidence accepted", input, status, out)
		}
	}
	input := map[string]any{"original_fee_amount": "0", "evidence": "bank statement confirms free transfer"}
	key := uuid.NewString()
	for _, key := range []string{key, key, uuid.NewString()} {
		status, out, _ := f.call(t, "POST", path, input, key)
		mustOK(t, status, out)
		if out["id"] != id || out["status"] != "confirmed" {
			t.Fatal(out)
		}
	}
	status, changedReplay, _ := f.call(t, "POST", path, map[string]any{"original_fee_amount": "1", "evidence": input["evidence"]}, key)
	if status != 409 {
		t.Fatal("changed fee request replay was accepted", status, changedReplay)
	}
	status, out, _ := f.call(t, "POST", base+"/"+online.ID+"/"+confirmReceiptFeeAction, input, "")
	if status != 409 {
		t.Fatal("online fee was changeable by staff", status, out)
	}
	child, err := f.a.Organization.CreateOperator(t.Context(), nil, organization.CreateOperatorInput{
		ActorStaffID: owner, ParentOperatorID: op, Kind: organization.Channel, Name: "Separate receipt operator", LegalName: "Separate legal entity",
	})
	if err != nil {
		t.Fatal(err)
	}
	otherPath := "/v1/operators/" + child.Operator.ID + "/payments/" + id + "/" + confirmReceiptFeeAction
	status, out, _ = f.call(t, "POST", otherPath, input, "")
	if status != 403 {
		t.Fatal("payment permission was inherited across operators", status, out)
	}
	invitation, err := f.a.Organization.InviteFirstOwner(t.Context(), nil, owner, child.Operator.ID, "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Organization.AcceptStaffInvitation(t.Context(), nil, invitation.Token,
		organization.VerifiedStaff{ID: owner, Email: "owner@example.test", EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	status, out, _ = f.call(t, "POST", otherPath, input, "")
	if status != 404 {
		t.Fatal("payment permission on another operator allowed receipt access", status, out)
	}
	_, rows = read()
	row := rows[id]
	v := row["values"].(map[string]any)
	if v["original_fee_amount"] != "0" || v["received_amount"] != "10" || v["receipt_fee_evidence"] != input["evidence"] ||
		v["receipt_fee_verified_by"] != owner || v["receipt_fee_verified_at"] == nil ||
		slices.Contains(row["allowed_actions"].([]any), any(confirmReceiptFeeAction)) {
		t.Fatal("explicit zero and immutable fee proof missing from detail", row)
	}
	var feeJournals int64
	if err := f.a.DB.Table("ledger_journals").Where("source_id=? AND kind='merchant_fee'", id).Count(&feeJournals).Error; err != nil || feeJournals != 0 {
		t.Fatal("zero fee made a ledger posting", feeJournals, err)
	}
}
