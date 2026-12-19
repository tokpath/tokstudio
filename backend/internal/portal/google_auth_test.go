package portal

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func queryValue(t *testing.T, raw, name string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get(name)
}

func TestPostgresOfficialGoogleEnvIsAdoptedForItsRedirect(t *testing.T) {
	f := setupPortal(t)
	status, out, _ := f.call(t, "GET", "/v1/public/context", nil, "")
	mustOK(t, status, out)
	if out["google_sign_in"] != false {
		t.Fatal("exposed unconfigured Google sign-in", out["google_sign_in"])
	}
	redirect := f.server.URL + "/login/oauth/google"
	if err := f.a.Organization.AdoptOfficialGoogleEnv(context.Background(), f.a.Installation.BrandID, f.a.Config.AppKey, "official-env.apps.googleusercontent.com", "env-secret", redirect); err != nil {
		t.Fatal(err)
	}
	status, out, _ = f.call(t, "GET", "/v1/public/context", nil, "")
	mustOK(t, status, out)
	if out["google_sign_in"] != true {
		t.Fatal("official environment configuration was not offered", out["google_sign_in"])
	}
	if err := f.a.Organization.AdoptOfficialGoogleEnv(context.Background(), f.a.Installation.BrandID, f.a.Config.AppKey, "replacement.apps.googleusercontent.com", "other-secret", redirect); err != nil {
		t.Fatal(err)
	}
	view, err := f.a.Organization.GoogleConfig(context.Background(), nil, f.a.Installation.BrandID)
	if err != nil || view.ClientID != "official-env.apps.googleusercontent.com" || !view.Enabled {
		t.Fatal("restart replaced the adopted configuration", view, err)
	}
}

func TestPostgresGoogleSignInRegistersAndStaysInsideTheBrand(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	clientID := "brand-" + uuid.NewString() + ".apps.googleusercontent.com"
	status, out, _ := f.call(t, "POST", "/v1/operators/"+f.a.Installation.OperatorID+"/domains", map[string]any{"action": "google", "target_operator_id": f.a.Installation.OperatorID, "client_id": clientID, "client_secret": "secret-value", "enabled": true, "config_version": 0}, "")
	if status != 409 || out["error"].(map[string]any)["code"] != "google_not_verified" {
		t.Fatalf("untested google config enabled: %d %#v", status, out)
	}
	status, out, _ = f.call(t, "POST", "/v1/operators/"+f.a.Installation.OperatorID+"/domains", map[string]any{"action": "google", "target_operator_id": f.a.Installation.OperatorID, "client_id": clientID, "client_secret": "secret-value", "enabled": false, "config_version": 0}, "")
	mustOK(t, status, out)
	status, out, _ = f.call(t, "POST", "/v1/operators/"+f.a.Installation.OperatorID+"/domains", map[string]any{"action": "google_test", "target_operator_id": f.a.Installation.OperatorID}, "")
	mustOK(t, status, out)
	ticket := queryValue(t, out["access_url"].(string), "ticket")
	f.a.GoogleExchanger = func(_ context.Context, _ organization.GoogleCredential, code string) (organization.GoogleProfile, error) {
		if code == "test-code" {
			return organization.GoogleProfile{Subject: "google-subject-1", Email: "person@example.test", Name: "Google Person"}, nil
		}
		return organization.GoogleProfile{}, organization.ErrGoogleUnavailable
	}
	status, out, _ = f.call(t, "POST", "/v1/auth/google/test", map[string]any{"ticket": ticket}, "")
	mustOK(t, status, out)
	state := queryValue(t, out["url"].(string), "state")
	status, out, _ = f.call(t, "POST", "/v1/auth/google/finish", map[string]any{"code": "test-code", "state": state}, "")
	mustOK(t, status, out)
	if out["kind"] != "google_test" {
		t.Fatalf("test created a session: %#v", out)
	}
	status, out, _ = f.call(t, "POST", "/v1/operators/"+f.a.Installation.OperatorID+"/domains", map[string]any{"action": "google", "target_operator_id": f.a.Installation.OperatorID, "client_id": clientID, "enabled": true, "config_version": 1}, "")
	mustOK(t, status, out)
	status, out, _ = f.call(t, "GET", "/v1/public/context", nil, "")
	mustOK(t, status, out)
	if out["google_sign_in"] != true {
		t.Fatal("enabled google sign-in was hidden", out["google_sign_in"])
	}
	status, out, _ = f.call(t, "POST", "/v1/auth/google/start", map[string]any{}, "")
	mustOK(t, status, out)
	state = queryValue(t, out["url"].(string), "state")
	status, out, _ = f.call(t, "POST", "/v1/auth/google/finish", map[string]any{"code": "test-code", "state": state}, "")
	mustOK(t, status, out)
	if out["kind"] != "customer" || out["customer"].(map[string]any)["email"] != "person@example.test" {
		t.Fatalf("google registration: %#v", out)
	}
	first := out["customer"].(map[string]any)["id"].(string)
	status, out, _ = f.call(t, "POST", "/v1/auth/email/continue", map[string]any{"email": "person@example.test"}, "")
	mustOK(t, status, out)
	if out["kind"] != "password" || out["registration_id"] != nil {
		t.Fatal("an existing Google identity was offered registration", out)
	}
	status, out, _ = f.call(t, "POST", "/v1/auth/google/start", map[string]any{}, "")
	mustOK(t, status, out)
	state = queryValue(t, out["url"].(string), "state")
	status, out, _ = f.call(t, "POST", "/v1/auth/google/finish", map[string]any{"code": "test-code", "state": state}, "")
	mustOK(t, status, out)
	if out["customer"].(map[string]any)["id"] != first {
		t.Fatal("google login created a second customer", out)
	}
	f.registered(t, "password-owner@example.test")
	f.a.GoogleExchanger = func(_ context.Context, _ organization.GoogleCredential, code string) (organization.GoogleProfile, error) {
		return organization.GoogleProfile{Subject: "other-subject", Email: "password-owner@example.test", Name: "Taken"}, nil
	}
	status, out, _ = f.call(t, "POST", "/v1/auth/google/start", map[string]any{}, "")
	mustOK(t, status, out)
	state = queryValue(t, out["url"].(string), "state")
	status, out, _ = f.call(t, "POST", "/v1/auth/google/finish", map[string]any{"code": "taken", "state": state}, "")
	if status != 409 || out["error"].(map[string]any)["code"] != "google_email_exists" {
		t.Fatalf("password account was attached to Google: %d %#v", status, out)
	}
}

func TestPostgresGoogleStorefrontRegistrationRewards(t *testing.T) {
	f := setupPortal(t)
	f.installTestStorefront(t)
	a, ctx := f.a, t.Context()
	op := a.Retail.OperatorID
	post := func(path string, input any) map[string]any {
		t.Helper()
		status, out, _ := f.call(t, "POST", path, input, "")
		mustOK(t, status, out)
		return out
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	post("/v1/operators/"+a.Installation.OperatorID+"/atg/supplies", map[string]any{
		"received_at": time.Now().UTC(), "buyer_id": op, "reference": "google-stock",
		"currency": "USD", "amount": "1.5", "quantity": "150",
	})
	post("/v1/operators/"+op+"/atg/policy", map[string]any{"invitee_atg": "50", "inviter_atg": "50"})
	if err := a.DB.Exec("UPDATE organization_operator_statuses SET registration=true WHERE operator_id=?", op).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.Organization.AdoptOfficialGoogleEnv(ctx, a.Retail.BrandID, a.Config.AppKey, "store.apps.googleusercontent.com", "test-only", f.server.URL+"/login/oauth/google"); err != nil {
		t.Fatal(err)
	}
	a.GoogleExchanger = func(_ context.Context, _ organization.GoogleCredential, code string) (organization.GoogleProfile, error) {
		return organization.GoogleProfile{Subject: code, Email: code + "@example.test", Name: code}, nil
	}
	callback := func(subject, invite string) map[string]string {
		t.Helper()
		start := post("/v1/auth/google/start", map[string]string{"invite_code": invite})
		return map[string]string{"state": queryValue(t, start["url"].(string), "state"), "code": subject}
	}
	const finish = "/v1/auth/google/finish"
	login := func(subject, invite string) string {
		t.Helper()
		out := post(finish, callback(subject, invite))
		status, session, _ := f.call(t, "GET", "/v1/auth/me", nil, "")
		mustOK(t, status, session)
		id := out["customer"].(map[string]any)["id"].(string)
		if session["kind"] != "customer" || session["customer"].(map[string]any)["id"] != id || session["operator"].(map[string]any)["id"] != op {
			t.Fatal("Google session did not match the registered storefront customer")
		}
		return id
	}
	checkBalance := func(id, want string) {
		t.Helper()
		balance, err := a.Ledger.CustomerAssetSummary(ctx, nil, op, id, time.Now().UTC())
		if err != nil || balance.AvailableATG.String() != want || !balance.HeldATG.IsZero() {
			t.Fatalf("want %s available, got %+v, %v", want, balance, err)
		}
	}

	direct := login("direct", "")
	checkBalance(direct, "50")
	var invite string
	if err := a.DB.Raw("SELECT code FROM organization_invite_codes WHERE customer_id=? AND enabled", direct).Row().Scan(&invite); err != nil {
		t.Fatal(err)
	}
	referred := login("referred", invite)
	// Stock is now exhausted. An existing customer can still sign in.
	if login("referred", invite) != referred || login("direct", "") != direct {
		t.Fatal("Google sign-in did not reuse the original customer")
	}
	checkBalance(direct, "100")
	checkBalance(referred, "50")
	stock, err := a.ATG.Stock(ctx, nil, op)
	if err != nil || !stock.Balance.IsZero() || !stock.Held.IsZero() {
		t.Fatalf("registration rewards did not settle once: %+v, %v", stock, err)
	}
	status, out, _ := f.call(t, "POST", finish, callback("unfunded", ""), "")
	if status != 409 || out["error"].(map[string]any)["code"] != "insufficient_sales_capacity" {
		t.Fatalf("unfunded registration: %d %v", status, out["error"])
	}
	var count int64
	if err := a.DB.Table("organization_customer_identities").Where("brand_id=? AND google_subject IS NOT NULL", a.Retail.BrandID).Count(&count).Error; err != nil || count != 2 {
		t.Fatalf("unexpected Google identities: %d, %v", count, err)
	}
}
