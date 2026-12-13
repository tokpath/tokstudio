package portal

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresLogoutRecoversAfterLostResponse(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	origin, err := url.Parse(f.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	stale := f.client.Jar.Cookies(origin)
	key := uuid.NewString()
	status, out, _ := f.call(t, "POST", "/v1/auth/logout", nil, key)
	mustOK(t, status, out)
	f.client.Jar.SetCookies(origin, stale)
	status, out, _ = f.call(t, "POST", "/v1/auth/logout", nil, key)
	mustOK(t, status, out)
	if out["status"] != "logged_out" || len(f.client.Jar.Cookies(origin)) != 0 {
		t.Fatal("logout replay did not clear the stale browser session", out)
	}
}

func TestPostgresOverviewSummaryDoesNotGrantFinancialReports(t *testing.T) {
	f := setupPortal(t)
	const email, password = "summary-reader@example.test", "summary-reader-password"
	hash, err := organization.HashPassword(password)
	if err != nil {
		t.Fatal(err)
	}
	reader := Staff{ID: uuid.NewString(), Email: email, PasswordHash: hash, DisplayName: "Summary reader", Status: "active", Version: 1}
	if err = f.a.DB.Create(&reader).Error; err != nil {
		t.Fatal(err)
	}
	operator := f.a.Installation.OperatorID
	invite, err := f.a.Organization.InviteStaff(t.Context(), nil, f.a.Installation.OwnerStaffID, operator, email, "readonly")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.a.Organization.AcceptStaffInvitation(t.Context(), nil, invite.Token, organization.VerifiedStaff{ID: reader.ID, Email: email, EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", email, password)
	path := "/v1/operators/" + operator
	status, page, _ := f.call(t, "GET", path+"/overview", nil, "")
	mustOK(t, status, page)
	items := page["items"].([]any)
	if len(items) != 2 {
		t.Fatal("summary included unexpected facts", page)
	}
	for _, item := range items {
		metric := item.(map[string]any)["id"]
		if metric != "active_customers" && metric != "listed_pools" {
			t.Fatal("summary included a financial metric", metric)
		}
	}
	for _, resource := range []string{"reports", "reports/financial", "exports"} {
		status, body, _ := f.call(t, "GET", path+"/"+resource, nil, "")
		if status != http.StatusForbidden {
			t.Fatal("summary granted another resource", resource, status, body)
		}
	}
	if err = f.a.Organization.SetMembership(t.Context(), nil, organization.SetMembershipInput{ActorStaffID: f.a.Installation.OwnerStaffID, OperatorID: operator, StaffID: reader.ID, Role: "finance", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", email, password)
	status, page, _ = f.call(t, "GET", path+"/overview", nil, "")
	mustOK(t, status, page)
	metrics := make(map[string]any)
	for _, item := range page["items"].([]any) {
		row := item.(map[string]any)
		metrics[row["id"].(string)] = row["values"].(map[string]any)["value"]
	}
	if metrics["supplied_atg"] != "0" || metrics["pending_order_work"] != nil || metrics["pending_refund_work"] != nil {
		t.Fatal("platform overview leaked retail metrics or omitted supply", metrics)
	}
}

func TestPostgresOperatorReviewDiscoverySelectsOnlyDueInvoices(t *testing.T) {
	f := setupPortal(t)
	operators := riskOperators(t, f)
	now := time.Now().UTC()
	for _, row := range []struct {
		operator string
		state    string
		at       time.Time
	}{
		{operators[organization.Platform], "requested", now.Add(-time.Hour)},
		{operators[organization.OEM], "issued", now},
		{operators[organization.Channel], "issued", now.Add(-time.Hour)},
	} {
		invoice := operations.Invoice{ID: uuid.NewString(), OperatorID: row.operator, CustomerID: uuid.NewString(),
			BusinessKey: uuid.NewString(), Fingerprint: "synthetic-fingerprint", AmountMoney: ledger.FromInt64(1),
			State: row.state, DetailsCiphertext: "synthetic-details", CreatedAt: now}
		if err := f.a.DB.Create(&invoice).Error; err != nil {
			t.Fatal(err)
		}
		if err := f.a.DB.Model(&operations.Invoice{}).Where("id=?", invoice.ID).Update("last_reviewed_at", row.at).Error; err != nil {
			t.Fatal(err)
		}
	}
	due, err := f.a.Operations.DueOperatorReviewsPage(t.Context(), "", 10)
	if err != nil || len(due) != 1 || due[0].OperatorID != operators[organization.Channel] || !due[0].Invoice || due[0].Restriction {
		t.Fatal("due invoices did not select the exact workspace", due, err)
	}
}
