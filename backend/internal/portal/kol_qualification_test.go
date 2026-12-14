package portal

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresKOLGrantRequiresStaffMarketingPermissionAndCustomerOwnership(t *testing.T) {
	f := setupPortal(t)
	f.installTestStorefront(t)
	if err := f.a.DB.Exec("UPDATE organization_operator_statuses SET registration=true,activity=true WHERE operator_id=?", f.a.Retail.OperatorID).Error; err != nil {
		t.Fatal(err)
	}
	const email = "kol-grant@example.test"
	f.registered(t, email)
	f.login(t, "customer", email, "customer-password-test")
	status, me, _ := f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, me)
	customer := me["customer"].(map[string]any)["id"].(string)

	ctx := t.Context()
	op, actor := f.a.Retail.OperatorID, f.a.Installation.OwnerStaffID
	base := "/v1/operators/" + op
	commandPath := "/marketing/customers/" + customer + "/kol-qualification"
	contextPath := base + "/customer-context/" + customer + "?section=commissions"
	const reason = "Approved creator partnership"
	input := map[string]string{"evidence": reason}
	if status, out, _ := f.call(t, "POST", base+commandPath, input, ""); status != http.StatusForbidden {
		t.Fatalf("customer reached staff grant command: %d %v", status, out)
	}
	if status, out, _ := f.call(t, "POST", "/v1/me"+commandPath, input, ""); status != http.StatusNotFound {
		t.Fatalf("customer grant command exists: %d %v", status, out)
	}

	channel, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: actor, ParentOperatorID: op, Kind: organization.Channel, Name: "Other promotion operator"})
	if err != nil {
		t.Fatal(err)
	}
	invitation, err := f.a.Organization.InviteStaff(ctx, nil, actor, channel.Operator.ID, "owner@example.test", "owner")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Organization.AcceptStaffInvitation(ctx, nil, invitation.Token, organization.VerifiedStaff{ID: actor, Email: invitation.Email, EmailVerified: true}); err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	if status, out, _ := f.call(t, "POST", "/v1/operators/"+channel.Operator.ID+commandPath, input, ""); status != http.StatusForbidden {
		t.Fatalf("cross-operator grant accepted with membership in both operators: %d %v", status, out)
	}
	if _, err := f.a.Incentives.SetFunctionState(ctx, nil, actor, op, customer, "suspended", "Test promotion review", true); err != nil {
		t.Fatal(err)
	}

	// The same staff session sees its current permissions on every request.
	var membership string
	if err := f.a.DB.Table("organization_staff_memberships").Select("id").Where("staff_id=? AND operator_id=?", actor, op).Scan(&membership).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Exec("UPDATE organization_staff_memberships SET role='custom' WHERE id=?", membership).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Exec("INSERT INTO organization_staff_grants(membership_id,action) VALUES (?,?)", membership, "customers.read").Error; err != nil {
		t.Fatal(err)
	}
	status, out, _ := f.call(t, "GET", contextPath, nil, "")
	mustOK(t, status, out)
	if len(out["sections"].([]any)) != 0 {
		t.Fatal("customer read permission exposed promotion controls", out)
	}
	if status, out, _ := f.call(t, "POST", base+commandPath, input, ""); status != http.StatusForbidden {
		t.Fatalf("customer reader could grant qualification: %d %v", status, out)
	}
	if err := f.a.DB.Exec("INSERT INTO organization_staff_grants(membership_id,action) VALUES (?,?)", membership, "marketing.manage").Error; err != nil {
		t.Fatal(err)
	}

	readPromotion := func() map[string]any {
		t.Helper()
		status, out, _ := f.call(t, "GET", contextPath, nil, "")
		mustOK(t, status, out)
		sections := out["sections"].([]any)
		if len(sections) != 1 || sections[0].(map[string]any)["title"] != "推广收益" {
			t.Fatal("missing customer promotion section", sections)
		}
		return sections[0].(map[string]any)
	}
	findGrant := func(page map[string]any) map[string]any {
		t.Helper()
		for _, item := range page["operations"].([]any) {
			if action := item.(map[string]any); action["name"] == "grant_kol" {
				return action
			}
		}
		return nil
	}
	grant := findGrant(readPromotion()["page"].(map[string]any))
	if grant == nil || grant["path"] != "/api"+base+commandPath || grant["permission"] != "marketing.manage" || grant["confirmation"] == "" {
		t.Fatal("customer promotion did not offer the exact staff grant", grant)
	}
	fields := grant["fields"].([]any)
	if len(fields) != 1 || fields[0].(map[string]any)["name"] != "evidence" || fields[0].(map[string]any)["required"] != true {
		t.Fatal("grant reason must be a required field", fields)
	}
	for _, bad := range []map[string]string{
		{}, {"evidence": " \t "}, {"evidence": reason, "effective_at": "2026-01-01T00:00:00Z"}, {"evidence": reason, "actor_id": uuid.NewString()},
	} {
		if status, out, _ := f.call(t, "POST", base+commandPath, bad, ""); status != http.StatusBadRequest {
			t.Fatalf("invalid grant body accepted: %d %v", status, out)
		}
	}

	// Grant events use the database clock, which can differ from the test host.
	dbNow := func() time.Time {
		t.Helper()
		var at time.Time
		if err := f.a.DB.Raw("SELECT clock_timestamp()").Row().Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	started, key := dbNow(), uuid.NewString()
	status, out, _ = f.call(t, "POST", base+commandPath, input, key)
	mustOK(t, status, out)
	if out["id"] != customer || out["status"] != "qualified" {
		t.Fatal("unexpected grant result", out)
	}
	ended := dbNow()
	status, out, _ = f.call(t, "POST", base+commandPath, input, key)
	mustOK(t, status, out)
	if status, out, _ := f.call(t, "POST", base+commandPath, map[string]string{"evidence": "Different reason"}, key); status != http.StatusConflict {
		t.Fatalf("same idempotency key accepted a different grant: %d %v", status, out)
	}
	status, out, _ = f.call(t, "POST", base+commandPath, map[string]string{"evidence": "Later duplicate"}, "")
	mustOK(t, status, out)
	section := readPromotion()
	if findGrant(section["page"].(map[string]any)) != nil {
		t.Fatal("qualified customer still offers a grant", section)
	}
	grantedAt, err := time.Parse(time.RFC3339Nano, section["manual_kol_granted_at"].(string))
	if err != nil || grantedAt.Before(started) || grantedAt.After(ended) {
		t.Fatalf("qualification effective time was outside the first grant: %v %v", grantedAt, err)
	}

	var events []incentives.Event
	if err := f.a.DB.Table("incentives_events").Where("kind=? AND operator_id=? AND aggregate_id=?", "qualification.manually_granted", op, customer).Find(&events).Error; err != nil || len(events) != 1 {
		t.Fatalf("expected exactly one grant audit event, got %d (%v)", len(events), err)
	}
	var audit struct {
		ActorID    string    `json:"actor_id"`
		Evidence   string    `json:"evidence"`
		AcquiredAt time.Time `json:"acquired_at"`
	}
	if err := json.Unmarshal(events[0].Payload, &audit); err != nil || audit.ActorID != actor || audit.Evidence != reason || !audit.AcquiredAt.Equal(grantedAt) {
		t.Fatalf("invalid manual grant audit: %+v (%v)", audit, err)
	}

	f.login(t, "customer", email, "customer-password-test")
	status, referrals, _ := f.call(t, "GET", "/v1/me/referrals", nil, "")
	mustOK(t, status, referrals)
	if referrals["qualified"] != true || referrals["function_status"] != "suspended" || referrals["paid_atg"] != "0" {
		t.Fatal("customer did not receive qualification with the existing promotion suspension", referrals)
	}
	if _, leaked := referrals["evidence"]; leaked {
		t.Fatal("grant evidence exposed to the customer", referrals)
	}
}

// Use a legacy platform customer so neither a missing record nor another
// operator's ownership can accidentally satisfy a denial assertion.
func TestPlatformRejectsLegacyRetailAndOEMPartnerControls(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	f.registered(t, "former-buyer@example.test")
	f.login(t, "customer", "former-buyer@example.test", "customer-password-test")
	status, me, _ := f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, me)
	customer := me["customer"].(map[string]any)["id"].(string)
	ops := riskOperators(t, f)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + ops[organization.Platform]
	status, pages, _ := f.call(t, "GET", base+"/customer-context/"+customer+"?section=commissions", nil, "")
	mustOK(t, status, pages)
	if len(pages["sections"].([]any)) != 0 {
		t.Fatal("platform can issue promotion commands")
	}
	for _, path := range []string{"/marketing/customers/" + customer + "/kol-qualification", "/atg/function", "/atg/settings", "/atg/policy", "/atg/gifts", "/atg/trial-price", "/atg/receive"} {
		status, _, _ := f.call(t, "POST", base+path, map[string]any{"evidence": "manual"}, "")
		if status != http.StatusForbidden {
			t.Fatalf("platform retail path %s returned %d", path, status)
		}
	}
	for kind, id := range ops {
		for _, method := range []string{"GET", "POST"} {
			var data any
			if method == "POST" {
				data = map[string]any{"action": "create", "name": "Integration"}
			}
			status, _, _ := f.call(t, method, "/v1/operators/"+id+"/partner-keys", data, "")
			if status != http.StatusForbidden {
				t.Fatalf("partner credential settings reachable on %s, %s returned %d", kind, method, status)
			}
		}
	}
}
