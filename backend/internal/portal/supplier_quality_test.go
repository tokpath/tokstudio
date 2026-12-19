package portal

import "testing"

func TestPostgresSupplierQualityScope(t *testing.T) {
	f := setupPortal(t)
	f.installTestStorefront(t)
	get := func(op, period string, want int) {
		t.Helper()
		code, body, _ := f.call(t, "GET", "/v1/operators/"+op+"/reports/supplier-quality"+period, nil, "")
		if code != want {
			t.Fatalf("got %d, want %d: %v", code, want, body)
		}
		if code == 200 {
			rows, ok := body["rows"].([]any)
			if !ok || len(rows) > 0 || body["from"] == nil || body["to"] == nil {
				t.Fatalf("unexpected empty period: %v", body)
			}
		}
	}
	op := f.a.Installation.OperatorID
	get(op, "", 401)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	get(op, "", 200)
	get(op, "?period=1y", 400)
	get(f.a.Retail.OperatorID, "", 403)
	if e := f.a.DB.Exec("UPDATE organization_staff_memberships SET role='custom' WHERE staff_id=? AND operator_id=?", f.a.Installation.OwnerStaffID, op).Error; e != nil {
		t.Fatal(e)
	}
	get(op, "", 403)
}
