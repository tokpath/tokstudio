package portal

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func createPartnerChannel(t *testing.T, f *testApp) string {
	t.Helper()
	p := f.a.Installation
	site, e := f.a.Organization.CreateOperator(t.Context(), nil, organization.CreateOperatorInput{ActorStaffID: p.OwnerStaffID, ParentOperatorID: p.OperatorID, Kind: organization.Channel, Name: "Integration"})
	if e != nil {
		t.Fatal(e)
	}
	if e = f.a.DB.Exec("UPDATE organization_operators SET lifecycle='active' WHERE id=?", site.Operator.ID).Error; e != nil {
		t.Fatal(e)
	}
	if e = f.a.DB.Exec("INSERT INTO organization_staff_memberships(id,operator_id,staff_id,role) VALUES(gen_random_uuid(),?,?,'owner')", site.Operator.ID, p.OwnerStaffID).Error; e != nil {
		t.Fatal(e)
	}
	return site.Operator.ID
}
func managerKeyForPartnerTest(t *testing.T, f *testApp, channel string) string {
	t.Helper()
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	status, result, _ := f.call(t, "POST", "/v1/operators/"+channel+"/partner-keys", map[string]any{"action": "create", "name": "Integration"}, "")
	if status != 200 {
		t.Fatalf("issue management key: HTTP %d, error=%v", status, result["error"])
	}
	return result["secret"].(string)
}

func partnerTestCall(t *testing.T, f *testApp, secret, method, id string, args any, want int) map[string]any {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"method": method, "params": args})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), "POST", f.server.URL+"/partner/v1", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("Content-Type", "application/json")
	if id != "" {
		req.Header.Set("Idempotency-Key", id)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err = json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != want || body["request_id"] != resp.Header.Get("X-Request-ID") {
		t.Fatalf("%s returned HTTP %d, want %d, error=%v", method, resp.StatusCode, want, body["error"])
	}
	if want == 200 {
		return body["result"].(map[string]any)
	}
	return body["error"].(map[string]any)
}

func TestPostgresPartnerBatchContactsAndCustomerReferences(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	f.registered(t, "existing-login@example.test")
	channel := createPartnerChannel(t, f)
	admin := managerKeyForPartnerTest(t, f, channel)
	if err := f.a.DB.Exec("UPDATE organization_operator_statuses SET registration=false,new_purchase=false WHERE operator_id=?", channel).Error; err != nil {
		t.Fatal(err)
	}
	const contact = "api-contact@example.test"
	params := map[string]any{"items": []json.RawMessage{
		json.RawMessage(`{"external_user_id":"ext-contacts","display_name":"Integration Customer","email":"api-contact@example.test"}`),
		json.RawMessage(`{"external_user_id":"mail-conflict","email":"existing-login@example.test"}`),
		json.RawMessage(`{"external_user_id":"a","external_user_id":"b"}`),
		json.RawMessage(`{"External_User_Id":"case-alias"}`),
	}}
	id := uuid.NewString()
	response := partnerTestCall(t, f, admin, "customer.batchCreate", id, params, 200)
	items := response["items"].([]any)
	customer := items[0].(map[string]any)["result"].(map[string]any)["customer"].(map[string]any)
	if customer["email"] != contact || customer["email_verified"] != false || customer["external_user_id"] != "ext-contacts" {
		t.Fatal("managed customer did not preserve the unverified contact")
	}
	for i, code := range []string{"conflict", "invalid_params", "invalid_params"} {
		if got := items[i+1].(map[string]any)["error"].(map[string]any)["code"]; got != code {
			t.Fatalf("batch item %d returned %v", i+1, got)
		}
	}
	replayed := partnerTestCall(t, f, admin, "customer.batchCreate", id, params, 200)
	want, _ := json.Marshal(response)
	got, _ := json.Marshal(replayed)
	if !bytes.Equal(want, got) {
		t.Fatal("batch retry did not return the original outcomes")
	}
	var identities int64
	if err := f.a.DB.Table("organization_customer_identities").Where("customer_id=? OR email_normalized=?", customer["customer_id"], contact).Count(&identities).Error; err != nil || identities != 0 {
		t.Fatalf("unverified contact became an identity: %d, %v", identities, err)
	}
	for _, search := range []string{contact, "ext-contacts", "Integration Customer", customer["customer_id"].(string)} {
		rows, _, err := f.a.customerDirectory(t.Context(), f.a.Installation.OwnerStaffID, channel, search, "", "", 10, false)
		if err != nil || len(rows) != 1 || rows[0].ID != customer["customer_id"] || rows[0].ExternalUserID != "ext-contacts" || rows[0].EmailVerified {
			t.Fatalf("customer search failed for %s: %v", search, err)
		}
		choices, _, err := f.a.customerDirectory(t.Context(), f.a.Installation.OwnerStaffID, channel, search, "", "", 10, true)
		if err != nil || len(choices) != 1 || choices[0].ID != customer["customer_id"] {
			t.Fatalf("customer selector failed for %s: %v", search, err)
		}
	}
	anon := partnerTestCall(t, f, admin, "customer.create", uuid.NewString(), map[string]any{"external_user_id": "no-mail-25", "display_name": "Two"}, 200)["customer"].(map[string]any)
	status, page, _ := f.call(t, "GET", "/v1/operators/"+channel+"/customers?q=no-mail-25", nil, "")
	mustOK(t, status, page)
	matches := page["items"].([]any)
	if len(matches) != 1 || matches[0].(map[string]any)["id"] != anon["customer_id"] {
		t.Fatal("missing customer without email", page)
	}
	foreign := createPartnerChannel(t, f)
	rows, _, err := f.a.customerDirectory(t.Context(), f.a.Installation.OwnerStaffID, foreign, "no-mail-25", "", "", 10, true)
	if err != nil || len(rows) != 0 {
		t.Fatal("matched a different operator's binding", err, rows)
	}
}

func TestPostgresPartnerKeySnapshotAndManagementCredentialRotation(t *testing.T) {
	f := setupPortal(t)
	channel := createPartnerChannel(t, f)
	admin := managerKeyForPartnerTest(t, f, channel)
	customer := partnerTestCall(t, f, admin, "customer.create", uuid.NewString(), map[string]any{"external_user_id": "keys"}, 200)["customer"].(map[string]any)
	selector := map[string]any{"customer_id": customer["customer_id"]}
	create := map[string]any{"customer_id": customer["customer_id"], "name": "Legacy", "secret": "thk_" + strings.Repeat("1", 48)}
	out := partnerTestCall(t, f, admin, "key.create", uuid.NewString(), create, 200)
	key := out["key"].(map[string]any)
	if out["secret"] != nil || key["prefix"] != nil {
		t.Fatal("import exposed the secret or an obsolete prefix")
	}
	if got := partnerTestCall(t, f, admin, "key.create", uuid.NewString(), create, 409)["code"]; got != "key_conflict" {
		t.Fatalf("duplicate secret returned %v", got)
	}
	change := map[string]any{"customer_id": customer["customer_id"], "key_id": key["id"]}
	disable := uuid.NewString()
	partnerTestCall(t, f, admin, "key.disable", disable, change, 200)
	partnerTestCall(t, f, admin, "key.enable", uuid.NewString(), change, 200)
	rotID := uuid.NewString()
	newKey := partnerTestCall(t, f, admin, "key.rotate", rotID, change, 200)
	secret := newKey["secret"].(string)
	if secret == create["secret"] {
		t.Fatal("rotation retained imported secret")
	}
	if same := partnerTestCall(t, f, admin, "key.rotate", rotID, change, 200); same["secret"] != nil {
		t.Fatal("rotation replay revealed its secret")
	}
	old := partnerTestCall(t, f, admin, "key.disable", disable, change, 200)["key"].(map[string]any)
	if old["status"] != "disabled" || old["version"] != float64(2) {
		t.Fatal("late retry did not return the original state")
	}
	items := partnerTestCall(t, f, admin, "key.list", "", selector, 200)["items"].([]any)
	now := items[0].(map[string]any)
	if now["status"] != "active" || now["secret"] != secret || now["version"] != float64(4) || now["prefix"] != nil {
		t.Fatal("late retry changed the current state or secret")
	}
	if got := partnerTestCall(t, f, admin, "key.enable", disable, change, 409)["code"]; got != "idempotency_conflict" {
		t.Fatalf("cross-method replay returned %v", got)
	}
	var credential partnerCredential
	if err := f.a.DB.Take(&credential, "operator_id=?", channel).Error; err != nil {
		t.Fatal(err)
	}
	settings := "/v1/operators/" + channel + "/partner-keys"
	status, rotated, _ := f.call(t, "POST", settings, map[string]any{"action": "rotate", "key_id": credential.ID}, "")
	if status != 200 {
		t.Fatalf("rotate management credential: HTTP %d", status)
	}
	newAdmin := rotated["secret"].(string)
	partnerTestCall(t, f, admin, "customer.get", "", selector, 401)
	partnerTestCall(t, f, newAdmin, "customer.get", "", selector, 200)
	status, _, _ = f.call(t, "POST", settings, map[string]any{"action": "revoke", "key_id": credential.ID}, "")
	if status != 200 {
		t.Fatalf("revoke management credential: HTTP %d", status)
	}
	partnerTestCall(t, f, newAdmin, "customer.get", "", selector, 401)
}

func TestPartnerDecoderRejectsAmbiguousFields(t *testing.T) {
	for _, value := range []string{
		`{"Method":"key.create","params":{}}`,
		`{"method":"key.create","method":"key.list","params":{}}`,
	} {
		if err := decodePartnerParams([]byte(value), new(partnerEnvelope)); err == nil {
			t.Fatalf("ambiguous envelope was accepted")
		}
	}
	for _, value := range []string{
		`{"customer_id":"id","name":"key","Budget":{"period":"lifetime"}}`,
		`{"customer_id":"id","name":"key","budget":{"period":"month","period":"lifetime"}}`,
	} {
		if err := decodePartnerParams([]byte(value), new(partnerKeyCreateInput)); err == nil {
			t.Fatalf("ambiguous Key input was accepted")
		}
	}
}
