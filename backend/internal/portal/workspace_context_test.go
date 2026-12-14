package portal

import (
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
)

func TestPostgresStaffEditorPreservesCurrentCustomPermissions(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	op, actor := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	var membership string
	if err := f.a.DB.Table("organization_staff_memberships").Select("id").Where("staff_id=? AND operator_id=?", actor, op).Scan(&membership).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Exec("UPDATE organization_staff_memberships SET role='custom' WHERE id=?", membership).Error; err != nil {
		t.Fatal(err)
	}
	for _, grant := range []string{"staff.read", "customers.read"} {
		if err := f.a.DB.Exec("INSERT INTO organization_staff_grants(membership_id,action) VALUES (?,?)", membership, grant).Error; err != nil {
			t.Fatal(err)
		}
	}
	status, page, _ := f.call(t, "GET", "/v1/operators/"+op+"/staff", nil, "")
	mustOK(t, status, page)
	items := page["items"].([]any)
	if len(items) != 1 {
		t.Fatal("unexpected membership projection", items)
	}
	row := items[0].(map[string]any)["values"].(map[string]any)
	if row["role"] != "custom" || row["grants"] != "customers.read,staff.read" {
		t.Fatal("opening the editor must preserve existing custom grants", row)
	}
}

func TestPostgresOrdinaryCreditIsAvailableAcrossCustomerAndOperatorViews(t *testing.T) {
	f := setupPortal(t)
	ctx := t.Context()
	op, actor := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	f.openRegistration(t)
	f.registered(t, "assets@audit.test")
	f.login(t, "customer", "assets@audit.test", "customer-password-test")
	status, session, _ := f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, session)
	customer := session["customer"].(map[string]any)["id"].(string)
	_, err := f.a.Ledger.IssueCredit(ctx, nil, ledger.CreditInput{OperatorID: op, CustomerID: customer, ActorID: actor, BusinessKey: "audit-credit", Reason: "ordinary wallet", SourceID: uuid.NewString(), Kind: "manual_gift", Amount: ledger.MustDecimal("20")})
	if err != nil {
		t.Fatal(err)
	}
	account, err := f.a.Ledger.FindAccount(ctx, nil, op, customer, ledger.OrdinaryATGAccountPurpose)
	if err != nil {
		t.Fatal(err)
	}
	status, credits, _ := f.call(t, "GET", "/v1/me/credits", nil, "")
	mustOK(t, status, credits)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + op
	status, workbench, _ := f.call(t, "GET", base+"/customer-context/"+customer+"?section=assets", nil, "")
	mustOK(t, status, workbench)
	status, accounts, _ := f.call(t, "GET", base+"/ledger?view=accounts", nil, "")
	mustOK(t, status, accounts)
	var staffWorkbench, staffLedger any
	for _, section := range workbench["sections"].([]any) {
		page := section.(map[string]any)["page"].(map[string]any)
		if section.(map[string]any)["resource"] != "assets" {
			continue
		}
		for _, raw := range page["items"].([]any) {
			row := raw.(map[string]any)
			if row["id"] == account.ID {
				staffWorkbench = row["values"].(map[string]any)["available"]
			}
		}
	}
	for _, raw := range accounts["items"].([]any) {
		row := raw.(map[string]any)
		if row["id"] == account.ID {
			staffLedger = row["values"].(map[string]any)["display"].(map[string]any)["available"]
		}
	}
	if customerAvailable := credits["customer_atg"].(map[string]any)["available"]; customerAvailable != "20" || staffWorkbench != "20" || staffLedger != "20" {
		t.Fatalf("ordinary credit availability: customer=%v customer context=%v operator ledger=%v", customerAvailable, staffWorkbench, staffLedger)
	}
}
