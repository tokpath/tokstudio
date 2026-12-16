package portal

import (
	"bytes"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestPostgresOperationsChannelCustomersAndKeys(t *testing.T) {
	f, p := setupOperations(t)
	direct := createPartnerChannel(t, f)
	c := f.issueOps(t, direct)
	p.call(t, "partnerKey.list", nil, 403)
	if c.ok(t, "customer.invitation", nil)["invite_code"] == "" {
		t.Fatal("channel invite missing")
	}
	issue := gin.H{"name": "customer integration"}
	cmd := uuid.NewString()
	managed := c.call(t, "partnerKey.create", issue, 200, cmd)
	secret := managed["secret"].(string)
	id := managed["key"].(map[string]any)["id"]
	if c.call(t, "partnerKey.create", issue, 200, cmd)["secret"] != nil {
		t.Fatal("replay disclosed secret")
	}
	items := c.ok(t, "partnerKey.list", nil)
	if bytes.Contains(opJSON(items), []byte(secret)) || opsFind(t, items, "id", id)["status"] != "active" {
		t.Fatal("partner credentials")
	}
	other := c
	other.token = secret
	other.call(t, "system.info", nil, 401)
	args := gin.H{"external_user_id": "test-nomail"}
	account := partnerTestCall(t, f, secret, "customer.create", uuid.NewString(), args, 200)["customer"].(map[string]any)
	cust := gin.H{"customer_id": account["customer_id"]}
	if r := opsFind(t, c.ok(t, "customer.list", args), "customer_id", cust["customer_id"]); r["email"] != nil {
		t.Fatal(r)
	}
	contact := gin.H{"email": "contact@test.example", "external_user_id": "test-mail"}
	alt := partnerTestCall(t, f, secret, "customer.create", uuid.NewString(), contact, 200)["customer"].(map[string]any)
	opsFind(t, c.ok(t, "customer.list", gin.H{"email": contact["email"]}), "customer_id", alt["customer_id"])
	if detail := c.ok(t, "customer.get", cust)["customer"].(map[string]any); detail["external_user_id"] != args["external_user_id"] {
		t.Fatal(detail)
	}
	scoped := f.issueOps(t, direct, "customer.get")
	for _, s := range []string{"assets", "requests", "payouts", "invoices", "promotion", "orders"} {
		scoped.call(t, "customer.get", gin.H{"customer_id": cust["customer_id"], "section": s}, 403)
	}
	foreign := f.issueOps(t, createPartnerChannel(t, f))
	foreign.call(t, "customer.get", cust, 404)
	ref := gin.H{"key_id": id}
	cmd = uuid.NewString()
	rotated := c.call(t, "partnerKey.rotate", ref, 200, cmd)["secret"].(string)
	if rotated == secret || c.call(t, "partnerKey.rotate", ref, 200, cmd)["secret"] != nil {
		t.Fatal("wrong rotation")
	}
	partnerTestCall(t, f, secret, "customer.get", "", cust, 401)
	partnerTestCall(t, f, rotated, "customer.get", "", cust, 200)
	c.previewAndApply(t, "partnerKey.revoke", ref)
	if row := opsFind(t, c.ok(t, "partnerKey.list", nil), "id", id); row["status"] != "revoked" {
		t.Fatal(row)
	}
	partnerTestCall(t, f, rotated, "customer.get", "", cust, 401)
	var leaks int64
	opsCheck(t, f.a.DB.Table("portal_operator_activity").Where("operator_id=? AND (receipt::text LIKE ? OR receipt::text LIKE ?)", direct, "%"+secret+"%", "%"+rotated+"%").Count(&leaks).Error)
	if leaks != 0 {
		t.Fatal("credential in operation receipt")
	}
}
