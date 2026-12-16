package portal

import (
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresOperationsPeopleAndBusiness(t *testing.T) {
	f, p, a := opsRetail(t)
	ctx := t.Context()
	m := p.ok(t, "operator.create", gin.H{"kind": "channel", "name": "M"})["buyer_id"].(string)
	c := a.ok(t, "operator.create", gin.H{"kind": "channel", "name": "C"})["buyer_id"].(string)
	b := p.ok(t, "operator.create", gin.H{"kind": "oem", "name": "B", "brand_name": "B brand"})["buyer_id"].(string)
	a.call(t, "operator.create", gin.H{"kind": "oem", "name": "invalid", "brand_name": "wrong"}, 400)
	a.call(t, "operator.get", gin.H{"buyer_id": m}, 404)
	p.call(t, "operator.get", gin.H{"buyer_id": c}, 404)
	if opsFind(t, p.ok(t, "operator.list", nil), "id", b)["can_invite_owner"] != true || opsFind(t, a.ok(t, "operator.list", nil), "id", c)["brand_id"] != f.a.Retail.BrandID {
		t.Fatal("invalid subjects")
	}
	invite := gin.H{"buyer_id": m, "email": "leader@example.test", "delivery_mode": "email"}
	a.call(t, "operator.inviteOwner", invite, 403)
	key := uuid.NewString()
	p.call(t, "operator.inviteOwner", invite, 200, key)
	p.call(t, "operator.inviteOwner", invite, 200, key)
	opsCheck(t, f.a.RunMailJobs(ctx, "ops-test", 10))
	var token string
	for _, msg := range f.box.messages {
		if msg.To == invite["email"] {
			for _, line := range strings.Split(msg.Text, "\n") {
				if strings.HasPrefix(line, "http") {
					if token != "" {
						t.Fatal("duplicate mail")
					}
					token = queryValue(t, line, "token")
				}
			}
		}
	}
	if token == "" {
		t.Fatal("missing invite")
	}
	invite["delivery_mode"] = "manual"
	hand := p.ok(t, "operator.inviteOwner", invite)
	if hand["status"] != "account_created" || hand["access_url"] != nil || hand["initial_password"] != nil {
		t.Fatal("unsafe delivery")
	}
	path := "/v1/operators/" + p.space + "/operator-activity/" + hand["operation_id"].(string) + "/delivery"
	status, delivery, _ := f.call(t, "POST", path, gin.H{}, "")
	if status != 200 || delivery["initial_password"] == nil {
		t.Fatal("missing delivery", status)
	}
	status, _, _ = f.call(t, "POST", path, gin.H{}, "")
	if status != 404 {
		t.Fatal("delivery repeated", status)
	}
	status, _, _ = f.call(t, "POST", "/v1/auth/staff-invitations/accept", gin.H{"token": token, "password": "new-owner-password-test"}, "")
	if status != 400 {
		t.Fatal("superseded link", status)
	}
	p.call(t, "operator.inviteOwner", invite, 403)
	if p.ok(t, "operator.get", gin.H{"buyer_id": m})["operator"].(map[string]any)["owner_status"] != "active" {
		t.Fatal("missing owner")
	}
	var n int64
	opsCheck(t, f.a.DB.Table("portal_operation_keys").Where("operator_id IN ?", []string{b, m, c}).Count(&n).Error)
	if n != 0 {
		t.Fatal("new key in child")
	}
	a.ok(t, "staff.invite", gin.H{"email": "clerk@example.test", "role": "readonly", "delivery_mode": "manual"})
	a.ok(t, "staff.invite", gin.H{"email": "staff@example.test", "role": "support", "delivery_mode": "email"})
	a.call(t, "staff.invite", gin.H{"email": "owner2@example.test", "role": "owner", "delivery_mode": "manual"}, 400)
	staff := a.ok(t, "staff.list", nil)
	clerk := opsFind(t, staff, "email", "clerk@example.test")
	params := gin.H{"membership_id": clerk["id"], "role": "support", "status": "active", "grants": []string{"staff.read"}, "expected_version": 1}
	p.call(t, "staff.setMembership", params, 404)
	opsCheck(t, f.a.Organization.SetMembership(ctx, nil, organization.SetMembershipInput{ActorStaffID: f.a.Installation.OwnerStaffID, OperatorID: a.space, StaffID: clerk["staff_id"].(string), Role: "finance", Status: "active"}))
	a.call(t, "staff.setMembership", params, 409)
	params["expected_version"] = 2
	a.previewAndApply(t, "staff.setMembership", params)
	changed := opsFind(t, a.ok(t, "staff.list", nil), "id", clerk["id"])
	if changed["role"] != "support" || len(changed["grants"].([]any)) != 1 || changed["version"] != float64(3) {
		t.Fatal("failed to change")
	}
	params["membership_id"] = opsFind(t, staff, "role", "owner")["id"]
	a.call(t, "staff.setMembership", params, 403)
	params["grants"] = []string{"staff.manage"}
	a.call(t, "staff.setMembership", params, 400)
	v := a.ok(t, "business.get", nil)
	change := gin.H{"feature": "activity", "enabled": false, "expected_version": v["version"]}
	p.call(t, "business.set", change, 403)
	a.previewAndApply(t, "business.set", change)
	a.call(t, "business.set", change, 409)
	after := a.ok(t, "business.get", nil)["business"].(map[string]any)
	if after["activity"] != false || after["new_purchase"] != true {
		t.Fatal("feature scope")
	}
}
