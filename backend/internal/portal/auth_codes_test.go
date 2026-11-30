package portal

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"github.com/tokpath/tokstudio/backend/internal/platform/mail"
)

func TestPostgresRegistrationCodeExpiresAndCanBeResent(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	const registerPath = "/v1/auth/registrations"
	const verifyPath = "/v1/auth/verify"
	input := map[string]string{"email": "code-registration@example.test", "password": "customer-password-test", "display_name": "Confirmed name"}
	issueKey := uuid.NewString()
	status, out, _ := f.call(t, "POST", registerPath, input, issueKey)
	mustOK(t, status, out)
	assertCodeSent(t, out)
	id := out["registration_id"].(string)
	status, out, _ = f.call(t, "POST", registerPath, input, issueKey)
	mustOK(t, status, out)
	if out["registration_id"] != id {
		t.Fatalf("idempotent registration returned another verification: %v", out)
	}
	status, out, headers := f.call(t, "POST", registerPath, input, "")
	assertVerificationError(t, status, out, http.StatusTooManyRequests, "verification_resend_not_ready")
	if headers.Get("Retry-After") == "" {
		t.Fatal("cooldown response lacks Retry-After")
	}
	resend := map[string]string{"registration_id": id}
	status, out, _ = f.call(t, "POST", registerPath+"/resend", resend, "")
	assertVerificationError(t, status, out, http.StatusTooManyRequests, "verification_resend_not_ready")
	old := f.queuedCodes(t, id)["registration"]
	bad := "00000000"
	guess := map[string]string{"registration_id": id, "code": bad}
	guessKey := uuid.NewString()
	for _, key := range []string{guessKey, guessKey, "", "", "", ""} {
		status, out, _ = f.call(t, "POST", verifyPath, guess, key)
		assertVerificationError(t, status, out, http.StatusBadRequest, "invalid_verification_code")
	}
	var verification emailVerification
	if err := f.a.DB.Take(&verification, "id=?", id).Error; err != nil || verification.FailedAttempts != 5 {
		t.Fatalf("wrong code attempts were not counted once per operation: %d %v", verification.FailedAttempts, err)
	}
	status, out, _ = f.call(t, "POST", verifyPath, map[string]string{"registration_id": id, "code": old}, "")
	assertVerificationError(t, status, out, http.StatusBadRequest, "invalid_verification_code")
	f.expireEmailVerification(t, id, "registration")
	status, out, _ = f.call(t, "POST", verifyPath, map[string]string{"registration_id": id, "code": old}, "")
	assertVerificationError(t, status, out, http.StatusBadRequest, "invalid_verification_code")

	// A refresh can begin a new registration as soon as the first code expires.
	status, out, _ = f.call(t, "POST", registerPath, input, "")
	mustOK(t, status, out)
	assertCodeSent(t, out)
	latestID := out["registration_id"].(string)
	if latestID == id {
		t.Fatal("new registration reused the previous form")
	}
	f.assertRegistrationPromise(t, id, "released")
	previousCode := f.queuedCodes(t, latestID)["registration"]
	f.expireEmailVerification(t, latestID, "registration")
	resend["registration_id"] = latestID
	type response struct {
		status int
		body   map[string]any
	}
	results := make(chan response, 2)
	for i := 0; i < 2; i++ {
		go func() {
			status, body, _ := f.call(t, "POST", registerPath+"/resend", resend, "")
			results <- response{status, body}
		}()
	}
	var renewed, throttled int
	for i := 0; i < 2; i++ {
		result := <-results
		if result.status == http.StatusOK {
			renewed++
			assertCodeSent(t, result.body)
			if result.body["registration_id"] != latestID {
				t.Fatal("resend changed the active registration ID", result.body)
			}
		} else {
			assertVerificationError(t, result.status, result.body, http.StatusTooManyRequests, "verification_resend_not_ready")
			throttled++
		}
	}
	if renewed != 1 || throttled != 1 {
		t.Fatalf("expected one resend and one cooldown: got %d and %d", renewed, throttled)
	}
	f.assertRegistrationPromise(t, latestID, "released")
	if err := f.a.RunMailJobs(context.Background(), "registration-code-test", 10); err != nil {
		t.Fatal(err)
	}
	if len(f.box.messages) != 1 {
		t.Fatalf("an expired queued message was delivered, or the newest code was not delivered: %d messages", len(f.box.messages))
	}
	code := mailVerificationCode(t, f.box.messages[0])
	if code == previousCode {
		t.Fatal("resend reused the old code")
	}
	status, out, _ = f.call(t, "POST", verifyPath, map[string]string{"registration_id": latestID, "code": previousCode}, "")
	assertVerificationError(t, status, out, http.StatusBadRequest, "invalid_verification_code")
	confirmKey := uuid.NewString()
	confirmation := map[string]string{"registration_id": latestID, "code": code}
	status, out, _ = f.call(t, "POST", verifyPath, confirmation, confirmKey)
	mustOK(t, status, out)
	if out["status"] != "verified" {
		t.Fatal(out)
	}
	status, out, _ = f.call(t, "POST", verifyPath, confirmation, confirmKey)
	mustOK(t, status, out)
	status, out, _ = f.call(t, "POST", verifyPath, confirmation, "")
	assertVerificationError(t, status, out, http.StatusBadRequest, "invalid_verification_code")
	status, out, _ = f.call(t, "POST", "/v1/auth/login", map[string]string{"email": input["email"], "password": input["password"]}, "")
	mustOK(t, status, out)
	if out["customer"].(map[string]any)["display_name"] != input["display_name"] || out["operator"].(map[string]any)["id"] != f.a.Installation.OperatorID {
		t.Fatal("registration lost the confirmed identity or operator", out)
	}
}

func TestPostgresPasswordResetCodesKeepCustomerAndStaffSeparate(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	f.registered(t, "owner@example.test")
	f.box.messages = nil
	const resetPath = "/v1/auth/password-resets"
	known := map[string]string{"email": "owner@example.test"}
	unknown := map[string]string{"email": "no-account@example.test"}
	status, out, _ := f.call(t, "POST", resetPath, known, "")
	mustOK(t, status, out)
	assertCodeSent(t, out)
	id := out["id"].(string)
	status, out, _ = f.call(t, "POST", resetPath, known, "")
	mustOK(t, status, out)
	if out["id"] != id || out["status"] != "accepted" {
		t.Fatal("duplicate reset request changed its active verification", out)
	}
	status, out, _ = f.call(t, "POST", resetPath, unknown, "")
	mustOK(t, status, out)
	assertCodeSent(t, out)
	unknownID := out["id"].(string)
	if len(out) != 5 || out["status"] != "accepted" || id == unknownID {
		t.Fatal("unknown mailbox response disclosed account existence", out)
	}
	for _, resetID := range []string{id, unknownID} {
		status, out, _ = f.call(t, "POST", resetPath+"/resend", map[string]string{"id": resetID}, "")
		assertVerificationError(t, status, out, http.StatusTooManyRequests, "verification_resend_not_ready")
	}
	oldCodes := f.queuedCodes(t, id)
	if len(oldCodes) != 2 || len(f.queuedCodes(t, unknownID)) != 0 {
		t.Fatal("email queue differs from the available identities")
	}
	f.expireEmailVerification(t, id, "password_reset")
	f.expireEmailVerification(t, unknownID, "password_reset")
	for _, resetID := range []string{id, unknownID} {
		status, out, _ = f.call(t, "POST", resetPath+"/resend", map[string]string{"id": resetID}, "")
		mustOK(t, status, out)
		assertCodeSent(t, out)
		if out["id"] != resetID || len(out) != 5 || out["status"] != "accepted" {
			t.Fatal("resend changed the reset acknowledgement", out)
		}
	}
	const customerPassword = "new-customer-password"
	const staffPassword = "new-staff-password"
	complete := func(resetID, code, password string) (int, map[string]any) {
		t.Helper()
		status, body, _ := f.call(t, "POST", resetPath+"/complete", map[string]string{"id": resetID, "code": code, "password": password}, "")
		return status, body
	}
	for _, code := range oldCodes {
		status, out = complete(id, code, customerPassword)
		assertVerificationError(t, status, out, http.StatusBadRequest, "invalid_verification_code")
	}
	if err := f.a.RunMailJobs(context.Background(), "password-code-test", 10); err != nil {
		t.Fatal(err)
	}
	if len(f.box.messages) != 2 {
		t.Fatalf("expected only the two newly issued codes, got %d messages", len(f.box.messages))
	}
	var customerCode, staffCode string
	for _, message := range f.box.messages {
		if message.Subject == "重置经营人员密码" {
			staffCode = mailVerificationCode(t, message)
		} else if message.Subject == "重置客户登录密码" {
			customerCode = mailVerificationCode(t, message)
		}
	}
	if customerCode == "" || staffCode == "" || customerCode == staffCode {
		t.Fatal("customer and staff did not get independently labeled codes")
	}
	status, out = complete(unknownID, customerCode, customerPassword)
	assertVerificationError(t, status, out, http.StatusBadRequest, "invalid_verification_code")
	status, out = complete(id, customerCode, customerPassword)
	mustOK(t, status, out)
	f.login(t, "customer", known["email"], customerPassword)
	f.login(t, "staff", known["email"], "owner-password-test")
	status, out = complete(id, staffCode, staffPassword)
	mustOK(t, status, out)
	f.login(t, "staff", known["email"], staffPassword)
	f.login(t, "customer", known["email"], customerPassword)
	for _, code := range []string{customerCode, staffCode} {
		status, out = complete(id, code, "unused-password-test")
		assertVerificationError(t, status, out, http.StatusBadRequest, "invalid_verification_code")
	}
}

func TestPostgresEmailChangeStillUsesVerifiedLink(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	const email = "account-before-change@example.test"
	const changed = "account-after-change@example.test"
	const password = "customer-password-test"
	f.registered(t, email)
	f.login(t, "customer", email, password)
	status, out, _ := f.call(t, "POST", "/v1/me/account/email-changes", map[string]string{"new_email": changed, "current_password": "wrong-password"}, "")
	assertVerificationError(t, status, out, http.StatusUnauthorized, "invalid_credentials")
	status, out, _ = f.call(t, "POST", "/v1/me/account/email-changes", map[string]string{"new_email": changed, "current_password": password}, "")
	mustOK(t, status, out)
	if err := f.a.RunMailJobs(context.Background(), "email-change-test", 1); err != nil {
		t.Fatal(err)
	}
	message := f.box.messages[len(f.box.messages)-1]
	if message.To != changed {
		t.Fatalf("email change was sent to %q", message.To)
	}
	var token string
	for _, line := range strings.Split(message.Text, "\n") {
		if strings.Contains(line, "/verify-email?token=") {
			token = queryValue(t, line, "token")
		}
	}
	if token == "" {
		t.Fatal("email change lost its proof link")
	}
	key := uuid.NewString()
	for i := 0; i < 2; i++ {
		status, out, _ = f.call(t, "POST", "/v1/auth/verify", map[string]string{"token": token}, key)
		mustOK(t, status, out)
		if out["status"] != "email_changed" {
			t.Fatal(out)
		}
	}
	f.login(t, "customer", changed, password)
}

func assertCodeSent(t *testing.T, body map[string]any) {
	t.Helper()
	if body["message"] != verificationSentMessage {
		t.Fatalf("unexpected code delivery acknowledgement: %v", body)
	}
	expires, err := time.Parse(time.RFC3339Nano, body["expires_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	now, err := time.Parse(time.RFC3339Nano, body["server_time"].(string))
	if ttl := expires.Sub(now); err != nil || ttl < 4*time.Minute || ttl > 5*time.Minute {
		t.Fatalf("unexpected verification window %v: %v", ttl, err)
	}
}

func assertVerificationError(t *testing.T, status int, body map[string]any, expectedStatus int, code string) {
	t.Helper()
	failure, _ := body["error"].(map[string]any)
	if status != expectedStatus || failure["code"] != code {
		t.Fatalf("expected %d %s, got %d %v", expectedStatus, code, status, body)
	}
}

func (f *testApp) queuedCodes(t *testing.T, id string) map[string]string {
	t.Helper()
	var rows []struct{ Kind, Ciphertext string }
	err := f.a.DB.Raw(`SELECT c.kind,m.ciphertext FROM portal_email_verification_codes c
	 JOIN portal_messages m ON m.subject_id=c.id WHERE c.verification_id=? AND m.status='pending'`, id).Scan(&rows).Error
	if err != nil {
		t.Fatal(err)
	}
	codes := make(map[string]string, len(rows))
	for _, row := range rows {
		plain, err := crypto.Open(f.a.Config.AppKey, row.Ciphertext)
		if err != nil {
			t.Fatal(err)
		}
		var message mail.Message
		if err = json.Unmarshal([]byte(plain), &message); err != nil {
			t.Fatal(err)
		}
		codes[row.Kind] = mailVerificationCode(t, message)
	}
	return codes
}

func (f *testApp) expireEmailVerification(t *testing.T, id, kind string) {
	t.Helper()
	expires := time.Now().UTC().Add(-time.Second)
	if err := f.a.DB.Model(&emailVerification{}).Where("id=?", id).Update("expires_at", expires).Error; err != nil {
		t.Fatal(err)
	}
	if kind == "registration" {
		if err := f.a.DB.Table("organization_registration_intents").Where("id=?", id).Update("expires_at", expires).Error; err != nil {
			t.Fatal(err)
		}
		if err := f.a.DB.Table("incentives_registration_promises").Where("intent_id=?", id).Update("expires_at", expires).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func (f *testApp) assertRegistrationPromise(t *testing.T, intentID, status string) {
	t.Helper()
	var actual string
	if err := f.a.DB.Raw("SELECT status FROM incentives_registration_promises WHERE intent_id=?", intentID).Row().Scan(&actual); err != nil || actual != status {
		t.Fatalf("registration promise status: got %q %v, want %q", actual, err, status)
	}
}
