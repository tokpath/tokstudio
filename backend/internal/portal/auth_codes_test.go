package portal

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"github.com/tokpath/tokstudio/backend/internal/platform/mail"
)

func TestPostgresEmailEntryPreservesExistingAccountsWhenRegistrationIsClosed(t *testing.T) {
	f := setupPortal(t)
	const entry = "/v1/auth/email/continue"
	const login = "/v1/auth/login"
	const staff = "owner@example.test"
	const customer = "known-customer@example.test"
	const newcomer = "closed-registration@example.test"
	status, out, _ := f.call(t, "POST", entry, map[string]string{"email": newcomer}, "")
	assertVerificationError(t, status, out, http.StatusConflict, "business_restricted")
	f.openRegistration(t)
	f.registered(t, customer)
	operatorID := f.a.Installation.OperatorID
	business, err := f.a.Organization.GetBusinessStatus(t.Context(), nil, operatorID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Organization.SetBusinessStatus(t.Context(), nil, organization.SetBusinessStatusInput{
		ActorStaffID: f.a.Installation.OwnerStaffID, OperatorID: operatorID, Feature: organization.Registration,
		Enabled: false, ExpectedVersion: business.Version, EvidenceReference: "isolated email-entry regression test",
	}, f.a); err != nil {
		t.Fatal(err)
	}

	for _, account := range []struct{ email, password, kind string }{
		{staff, "owner-password-test", "staff"},
		{customer, "customer-password-test", "customer"},
	} {
		status, out, headers := f.call(t, "POST", entry, map[string]string{"email": strings.ToUpper(account.email), "invite_code": "BAD000"}, "")
		mustOK(t, status, out)
		if out["kind"] != "password" || out["registration_id"] != nil || out["message"] != nil || headers.Get("Set-Cookie") != "" {
			t.Fatal("existing identity did not proceed to password login", out)
		}
		status, out, _ = f.call(t, "POST", login, map[string]string{"email": account.email, "password": "wrong-password"}, "")
		assertVerificationError(t, status, out, http.StatusUnauthorized, "invalid_credentials")
		status, out, _ = f.call(t, "POST", login, map[string]string{"email": account.email, "password": account.password}, "")
		mustOK(t, status, out)
		if out["kind"] != account.kind {
			t.Fatal("existing identity entered the wrong workspace", out["kind"])
		}
	}

	status, out, _ = f.call(t, "POST", entry, map[string]string{"email": newcomer}, "")
	assertVerificationError(t, status, out, http.StatusConflict, "business_restricted")
	var pending int64
	if err := f.a.DB.Model(&emailVerification{}).Where("completed_at IS NULL").Count(&pending).Error; err != nil || pending != 0 {
		t.Fatal("an already registered email or a closed registration triggered verification", pending, err)
	}
}

func TestPostgresEmailEntryImmediatelySendsCodeAndCompletesFinalAttribution(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	const entry = "/v1/auth/email/continue"
	const resend = "/v1/auth/registrations/resend"
	const verify = "/v1/auth/verify"
	const inviter = "inviter@example.test"
	const newcomer = "new-entry@example.test"
	f.registered(t, inviter)
	ctx, brandID, operatorID := t.Context(), f.a.Installation.BrandID, f.a.Installation.OperatorID
	var inviteCode string
	if err := f.a.DB.Raw(`SELECT c.code FROM organization_invite_codes c
		JOIN organization_customer_identities i ON i.customer_id=c.customer_id
		WHERE i.brand_id=? AND i.email_normalized=? AND c.kind='user'`, brandID, inviter).Row().Scan(&inviteCode); err != nil {
		t.Fatal(err)
	}
	input := map[string]string{"email": " " + strings.ToUpper(newcomer) + " "}
	issueKey := uuid.NewString()
	status, out, _ := f.call(t, "POST", entry, input, issueKey)
	mustOK(t, status, out)
	assertCodeSent(t, out)
	if out["kind"] != "registration" || out["operator"].(map[string]any)["id"] != operatorID {
		t.Fatal("new email did not receive a registration challenge", out)
	}
	id := out["registration_id"].(string)
	status, out, _ = f.call(t, "POST", entry, input, issueKey)
	mustOK(t, status, out)
	if out["registration_id"] != id {
		t.Fatal("replaying the email step produced a different challenge")
	}
	status, out, headers := f.call(t, "POST", entry, input, "")
	assertVerificationError(t, status, out, http.StatusTooManyRequests, "verification_resend_not_ready")
	if headers.Get("Retry-After") == "" {
		t.Fatal("cooldown response lacks Retry-After")
	}
	var v emailVerification
	if err := f.a.DB.Take(&v, "id=?", id).Error; err != nil || v.Email != newcomer || v.IntentID != nil {
		t.Fatal("email entry prematurely prepared a registration intent", err)
	}
	if exists, err := f.a.Organization.RegistrationEmailInUse(ctx, nil, brandID, newcomer); err != nil || exists {
		t.Fatal("email entry prematurely created a customer", exists, err)
	}

	retry := map[string]string{"registration_id": id, "invite_code": inviteCode}
	status, out, _ = f.call(t, "POST", resend, retry, "")
	assertVerificationError(t, status, out, http.StatusTooManyRequests, "verification_resend_not_ready")
	old := f.queuedCodes(t, id)["registration"]
	f.expireEmailVerification(t, id, "registration")
	status, out, _ = f.call(t, "POST", resend, retry, "")
	mustOK(t, status, out)
	assertCodeSent(t, out)
	if out["registration_id"] != id {
		t.Fatal("resend changed the registration reference")
	}
	if err := f.a.RunMailJobs(ctx, "unified-email-test", 10); err != nil {
		t.Fatal(err)
	}
	if len(f.box.messages) != 2 || f.box.messages[1].To != newcomer {
		t.Fatal("registration did not deliver exactly one current code to the new email")
	}
	code := mailVerificationCode(t, f.box.messages[1])
	confirmation := map[string]string{
		"registration_id": id, "code": old, "display_name": "Final customer",
		"password": "new-password-test", "invite_code": inviteCode, "operator_id": operatorID,
	}
	status, out, _ = f.call(t, "POST", verify, confirmation, "")
	assertVerificationError(t, status, out, http.StatusBadRequest, "invalid_verification_code")
	confirmation["code"] = code
	confirmation["operator_id"] = uuid.NewString()
	status, out, _ = f.call(t, "POST", verify, confirmation, "")
	assertVerificationError(t, status, out, http.StatusConflict, "version_conflict")
	confirmation["operator_id"] = operatorID
	if err := f.a.DB.Exec("UPDATE organization_operator_statuses SET registration=false WHERE operator_id=?", operatorID).Error; err != nil {
		t.Fatal(err)
	}
	status, out, _ = f.call(t, "POST", verify, confirmation, "")
	assertVerificationError(t, status, out, http.StatusConflict, "business_restricted")
	if err := f.a.DB.Exec("UPDATE organization_operator_statuses SET registration=true WHERE operator_id=?", operatorID).Error; err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	status, out, _ = f.call(t, "POST", verify, confirmation, key)
	mustOK(t, status, out)
	customerID := out["id"]
	status, out, _ = f.call(t, "POST", verify, confirmation, key)
	mustOK(t, status, out)
	if out["id"] != customerID || out["status"] != "verified" {
		t.Fatal("replay did not preserve the verified account", out)
	}
	status, out, _ = f.call(t, "POST", verify, confirmation, "")
	assertVerificationError(t, status, out, http.StatusBadRequest, "invalid_verification_code")
	status, out, _ = f.call(t, "POST", "/v1/auth/login", map[string]string{"email": newcomer, "password": confirmation["password"]}, "")
	mustOK(t, status, out)
	if out["customer"].(map[string]any)["id"] != customerID || out["customer"].(map[string]any)["display_name"] != confirmation["display_name"] {
		t.Fatal("completed customer could not log in with the confirmed credentials")
	}
	var referredBy string
	if err := f.a.DB.Raw(`SELECT i.email_normalized FROM organization_referral_edges e
		JOIN organization_customer_identities i ON i.customer_id=e.inviter_id AND i.is_current
		WHERE e.invitee_id=?`, customerID).Row().Scan(&referredBy); err != nil || referredBy != inviter {
		t.Fatal("confirmation did not bind the final invitation", err)
	}
	ownership, err := f.a.Organization.CurrentOwnership(ctx, nil, customerID.(string))
	if err != nil || ownership.OperatorID != operatorID {
		t.Fatal("customer did not receive the confirmed operator", err)
	}
	f.assertRegistrationPromise(t, ownership.EvidenceReference, "delivered")
	if _, err := f.a.Organization.ResolveRegistrationIntent(ctx, nil, brandID, inviteCode); err != nil {
		t.Fatal("registration consumed the inviter's reusable code", err)
	}
}

func TestRedisAuthenticationRateLimitsExpire(t *testing.T) {
	url := os.Getenv("TOKENHUB_TEST_REDIS_URL")
	if url == "" {
		t.Skip("TOKENHUB_TEST_REDIS_URL required for admission rate limits")
	}
	options, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	client := redis.NewClient(options)
	t.Cleanup(func() { client.Close() })
	a := Application{Redis: client, Installation: Installation{BrandID: uuid.NewString()}, Config: Config{AppKey: strings.Repeat("k", 32)}}
	ctx := t.Context()
	for i := 0; i < 5; i++ {
		if err = a.limitAuth(ctx, []string{"ip", "customer"}, 20, 5); err != nil {
			t.Fatal(err)
		}
	}
	if err = a.limitAuth(ctx, []string{"ip", "customer"}, 20, 5); !errors.Is(err, errVerificationRate) {
		t.Fatal("recipient exceeded its send cap", err)
	}
	for i := 0; i < 15; i++ {
		if err = a.limitAuth(ctx, []string{"ip", uuid.NewString()}, 20, 5); err != nil {
			t.Fatal("rejected email charged the shared IP budget", err)
		}
	}
	if err = a.limitAuth(ctx, []string{"ip", "other"}, 20, 5); !errors.Is(err, errVerificationRate) {
		t.Fatal("IP exceeded its send cap", err)
	}
	key := a.temporaryKey("auth-rate", a.temporaryFingerprint("auth-rate", "ip"))
	if ttl, err := client.PTTL(ctx, key).Result(); err != nil || ttl <= 0 || ttl > authRateWindow {
		t.Fatal("authentication rate window is unbounded", ttl, err)
	}
}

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
	status, out, _ = f.call(t, "POST", verifyPath, guess, guessKey)
	assertVerificationError(t, status, out, http.StatusBadRequest, "invalid_verification_code")
	status, out, _ = f.call(t, "POST", verifyPath, map[string]string{"registration_id": id, "code": "00000001"}, guessKey)
	assertVerificationError(t, status, out, http.StatusConflict, "version_conflict")
	for _, key := range []string{guessKey, guessKey, "", "", "", ""} {
		status, out, _ = f.call(t, "POST", verifyPath, guess, key)
		assertVerificationError(t, status, out, http.StatusBadRequest, "invalid_verification_code")
	}
	var verification emailVerification
	if err := f.a.DB.Take(&verification, "id=?", id).Error; err != nil {
		t.Fatal(err)
	}
	if count, err := f.a.Redis.HGet(t.Context(), f.a.verificationCacheKey(verification), "attempts").Int(); err != nil || count != 5 {
		t.Fatalf("wrong code attempts were not counted once per operation: %d %v", count, err)
	}
	var guesses int64
	if err := f.a.DB.Model(&commandRow{}).Where("scope LIKE 'verify:%'").Count(&guesses).Error; err != nil || guesses != 0 {
		t.Fatal("invalid verification wrote a durable receipt", guesses, err)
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
	var completedVerification emailVerification
	if err := f.a.DB.Take(&completedVerification, "id=?", latestID).Error; err != nil {
		t.Fatal(err)
	}
	if exists, err := f.a.Redis.HExists(t.Context(), f.a.verificationCacheKey(completedVerification), "registration").Result(); err != nil || exists {
		t.Fatal("committed registration left an active code", exists, err)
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

type failedVerificationMail struct{}

func (failedVerificationMail) Send(context.Context, mail.Message) error {
	return errors.New("test SMTP unavailable")
}

func TestPostgresVerificationMailFailureRetriesOriginalPayload(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	ctx := t.Context()
	issue := map[string]string{"email": "smtp-retry@example.test", "password": "customer-password-test", "display_name": "SMTP retry"}
	const path = "/v1/auth/registrations"
	issueKey := uuid.NewString()
	status, issued, _ := f.call(t, "POST", path, issue, issueKey)
	mustOK(t, status, issued)
	id := issued["registration_id"].(string)
	code := f.queuedCodes(t, id)["registration"]
	f.a.Mail.SetSender(failedVerificationMail{})
	if err := f.a.RunMailJobs(ctx, "smtp-offline", 1); err != nil {
		t.Fatal(err)
	}
	status, replay, _ := f.call(t, "POST", path, issue, issueKey)
	mustOK(t, status, replay)
	if replay["registration_id"] != id || f.queuedCodes(t, id)["registration"] != code {
		t.Fatal("retry changed the committed mail or OTP")
	}
	if err := f.a.DB.Exec(`UPDATE durable_jobs SET available_at=clock_timestamp()
		WHERE queue='portal-mail' AND payload->>'verification_id'=?`, id).Error; err != nil {
		t.Fatal(err)
	}
	f.a.Mail.SetSender(f.box)
	if err := f.a.RunMailJobs(ctx, "smtp-recovered", 1); err != nil {
		t.Fatal(err)
	}
	if len(f.box.messages) != 1 || mailVerificationCode(t, f.box.messages[0]) != code {
		t.Fatal("recovered SMTP did not deliver the original code")
	}
	status, out, _ := f.call(t, "POST", "/v1/auth/verify", map[string]string{"registration_id": id, "code": code}, "")
	mustOK(t, status, out)
}

func TestPostgresVerificationMailReportsExpiredBeforeSend(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	issue := map[string]string{"email": "smtp-expired@example.test", "password": "customer-password-test", "display_name": "Expired mail"}
	status, issued, _ := f.call(t, "POST", "/v1/auth/registrations", issue, "")
	mustOK(t, status, issued)
	if err := f.a.DB.Exec(`UPDATE durable_jobs SET payload=jsonb_set(payload,'{expires_at}',to_jsonb(clock_timestamp()-interval '1 second'))
		WHERE queue='portal-mail' AND payload->>'verification_id'=?`, issued["registration_id"]).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.a.RunMailJobs(t.Context(), "smtp-expired", 1); err != nil {
		t.Fatal(err)
	}
	if len(f.box.messages) != 0 {
		t.Fatal("an expired code reached SMTP")
	}
	families, err := f.a.Metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "tokenhub_verification_mail_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "outcome" && label.GetValue() == "expired_unsent" && metric.GetCounter().GetValue() == 1 {
					return
				}
			}
		}
	}
	t.Fatal("expired verification mail was absent from worker metrics")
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
	reset := map[string]string{"id": id, "code": customerCode, "password": customerPassword}
	resetKey := uuid.NewString()
	for i := 0; i < 2; i++ {
		status, out, _ := f.call(t, "POST", resetPath+"/complete", reset, resetKey)
		mustOK(t, status, out)
	}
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
	for _, address := range []string{email, changed} {
		status, out, _ = f.call(t, "POST", "/v1/auth/email/continue", map[string]string{"email": address}, "")
		mustOK(t, status, out)
		if out["kind"] != "password" || out["registration_id"] != nil {
			t.Fatal("an address reserved for the existing identity was offered registration", out)
		}
	}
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
	var rows []struct{ Kind, MessageID string }
	err := f.a.DB.Raw(`SELECT j.payload->>'code_kind' AS kind,j.payload->>'message_id' AS message_id
		FROM durable_jobs j JOIN portal_email_verifications v ON v.id::text=j.payload->>'verification_id'
		AND v.generation_id::text=j.payload->>'generation_id'
		WHERE v.id=? AND j.queue='portal-mail' AND j.status='pending'`, id).Scan(&rows).Error
	if err != nil {
		t.Fatal(err)
	}
	codes := make(map[string]string, len(rows))
	for _, row := range rows {
		var sealed string
		key := f.a.temporaryKey("otp-mail", row.MessageID)
		found, err := f.a.readTemporary(t.Context(), key, &sealed)
		if err != nil || !found {
			t.Fatal("queued counterparty mail missing from temporary storage", err)
		}
		if ttl, err := f.a.Redis.PTTL(t.Context(), key).Result(); err != nil || ttl <= 0 || ttl > verificationCodeLifetime {
			t.Fatal("queued mail has no bounded lifetime", ttl, err)
		}
		var durable int64
		if err := f.a.DB.Model(&queuedMessage{}).Where("id=?", row.MessageID).Count(&durable).Error; err != nil || durable != 0 {
			t.Fatal("verification mail was written to PostgreSQL", durable, err)
		}
		plain, err := crypto.Open(f.a.Config.AppKey, sealed)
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
