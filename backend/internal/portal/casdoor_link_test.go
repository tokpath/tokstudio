package portal

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	pc "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

// Start at the browser-bound return ticket. TestPostgresCasdoorRoundTrip
// exercises the authorization code exchange that produces this ticket.
func (f *testApp) finishCustomerSSO(t *testing.T, subject string) string {
	t.Helper()
	return f.finishSSO(t, casdoorFlow{Subject: subject, Kind: "customer", InviteCode: "BAD001"})
}

func (f *testApp) finishSSO(t *testing.T, flow casdoorFlow) string {
	t.Helper()
	origin, err := url.Parse(f.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	state := uuid.NewString()
	f.client.Jar.SetCookies(origin, []*http.Cookie{{Name: "tokstudio_state", Value: state, Path: "/"}})
	flow.Origin, flow.Browser, flow.BrandID = f.server.URL, pc.HashToken(state), f.a.storefrontBrand()
	if flow.Kind == "staff" && f.a.internalHostname(origin.Hostname()) {
		flow.BrandID = f.a.Installation.BrandID
	}
	ticket, err := f.a.saveCasdoor(t.Context(), "return", flow, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	f.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := f.client.Get(f.server.URL + "/v1/auth/casdoor/finish?ticket=" + url.QueryEscape(ticket))
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	return res.Header.Get("Location")
}

func TestPostgresCasdoorLinkStorefront(t *testing.T) {
	f, key := customerKeyFixture(t)
	ctx, a := t.Context(), f.a
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	get := func(path string) map[string]any {
		t.Helper()
		status, out, _ := f.call(t, "GET", path, nil, "")
		mustOK(t, status, out)
		return out
	}
	original := get("/v1/auth/me")["customer"].(map[string]any)
	id := original["id"].(string)
	keyID := key["id"].(string)
	secretPath := "/v1/me/keys/" + keyID + "/secret"
	secret := get(secretPath)["secret"].(string)
	_, err := a.Ledger.IssueCredit(ctx, nil, ledger.CreditInput{OperatorID: a.Installation.OperatorID, CustomerID: id, ActorID: a.Installation.OwnerStaffID, BusinessKey: "pre-sso", Reason: "gift", SourceID: uuid.NewString(), Kind: "manual_gift", Amount: ledger.MustDecimal("14")})
	must(err)
	// Admission and the ownership cutover both use PostgreSQL time. A host
	// clock ahead of the database can put this request after the cutover.
	var now time.Time
	must(a.DB.Raw("SELECT clock_timestamp()").Row().Scan(&now))
	request := uuid.NewString()
	must(a.DB.Create(&usage.Request{ID: request, CustomerID: id, OperatorID: a.Installation.OperatorID, BrandID: a.Installation.BrandID, OwnershipVersion: 1, KeyID: keyID, Source: usage.SourceAPI, BusinessKey: request, Fingerprint: "before-login", ModelID: "archived", Operation: modelruntime.Chat, Status: "completed", AcceptedAt: now, CompletedAt: &now, UsageDeadline: now.Add(time.Minute), WindowStart: now, PriceSnapshot: json.RawMessage("{}"), Candidates: json.RawMessage("[]")}).Error)
	// Reproduce the platform-to-first-OEM transition of the live storefront.
	f.installTestStorefront(t)
	must(a.DB.Exec("UPDATE organization_operator_statuses SET registration=false").Error)
	a.Config.InternalHost = "inner.example.test"
	a.Config.Casdoor = CasdoorConfig{Issuer: "https://auth.example.test", ClientID: "studio", Secret: "test"}
	a.Config.PublicBaseURL = "https://alias.example.test"
	status, alias, _ := f.callOnHost(t, "alias.example.test", "GET", "/v1/public/context", nil, "")
	mustOK(t, status, alias)
	if alias["casdoor_account_linking"] == true {
		t.Fatal("linking available on non-official alias")
	}
	if get("/v1/public/context")["casdoor_account_linking"] != true {
		t.Fatal("storefront does not advertise account linking")
	}
	if !strings.Contains(f.finishCustomerSSO(t, "existing"), "casdoor=register") {
		t.Fatal("unmapped user must prove mailbox ownership")
	}
	email := map[string]string{"email": "  KEY-REPLAY@example.test "}
	status, out, _ := f.call(t, "POST", "/v1/auth/casdoor/email", email, "")
	mustOK(t, status, out)
	if out["kind"] != "link" || out["operator"] != nil || out["customer"] != nil {
		t.Fatal("expected a link challenge with no customer details", out)
	}
	challenge := out["verification_id"].(string)
	code := f.queuedCodes(t, challenge)["casdoor_link"]
	if code == "" {
		t.Fatal("missing link code")
	}
	const path = "/v1/auth/casdoor/link"
	input := map[string]string{"verification_id": challenge, "code": "00000000"}
	status, out, _ = f.call(t, "POST", path, input, "")
	assertVerificationError(t, status, out, 400, "invalid_verification_code")
	input["code"] = code
	status, _, _ = f.call(t, "POST", "/v1/auth/casdoor/register", map[string]string{"registration_id": challenge, "code": code, "invite_code": "BAD001", "display_name": "Other", "operator_id": a.Retail.OperatorID}, "")
	if status == 200 {
		t.Fatal("link proof usable for registration")
	}
	origin, _ := url.Parse(f.server.URL)
	cookies := f.client.Jar.Cookies(origin)
	f.finishCustomerSSO(t, "other-browser")
	if status, _, _ = f.call(t, "POST", path, input, ""); status == 200 {
		t.Fatal("proof usable by another login")
	}
	f.client.Jar.SetCookies(origin, cookies)
	var n int64
	must(a.DB.Table("portal_casdoor_customers").Count(&n).Error)
	if n != 0 {
		t.Fatal("linked before confirmation")
	}
	status, out, _ = f.call(t, "POST", path, input, "")
	mustOK(t, status, out)
	if out["kind"] != "customer" || out["customer"].(map[string]any)["id"] != id || out["operator"].(map[string]any)["id"] != a.Retail.OperatorID {
		t.Fatal("wrong customer or service owner")
	}
	if status, _, _ = f.call(t, "POST", path, input, ""); status == 200 {
		t.Fatal("proof replayed")
	}
	if dest := f.finishCustomerSSO(t, "existing"); dest != "/workspace" {
		t.Fatal("linked customer did not sign in again", dest)
	}
	if get("/v1/auth/me")["customer"].(map[string]any)["id"] != id || get("/v1/me/credits")["customer_atg"].(map[string]any)["available"] != "14" || get(secretPath)["secret"] != secret {
		t.Fatal("account assets changed")
	}
	row, err := a.Usage.CustomerRequest(ctx, id, a.Retail.BrandID, request)
	must(err)
	if row.KeyID != keyID {
		t.Fatal("historical usage changed")
	}
	f.finishCustomerSSO(t, "different")
	status, _, _ = f.call(t, "POST", "/v1/auth/casdoor/email", email, "")
	if status != 409 {
		t.Fatal("existing binding offered to another subject", status)
	}
	must(a.DB.Table("organization_customers").Count(&n).Error)
	if n != 1 {
		t.Fatal("created duplicate customer")
	}
}

func TestPostgresCasdoorLinkConcurrentAccounts(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	const first, second = "first@example.test", "second@example.test"
	f.registered(t, first)
	f.registered(t, second)
	f.a.Config.Casdoor = CasdoorConfig{Issuer: "https://auth.example.test", ClientID: "studio", Secret: "test"}
	// Two browsers complete SSO for the same subject before either confirms a link.
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	other := &testApp{a: f.a, server: f.server, client: &http.Client{Jar: jar}}
	var results [2]int
	t.Run("confirm", func(t *testing.T) {
		for i, client := range []*testApp{f, other} {
			email := []string{first, second}[i]
			client.finishCustomerSSO(t, "shared")
			status, out, _ := client.call(t, "POST", "/v1/auth/casdoor/email", map[string]string{"email": email}, "")
			mustOK(t, status, out)
			id := out["verification_id"].(string)
			input := map[string]string{"verification_id": id, "code": f.queuedCodes(t, id)["casdoor_link"]}
			t.Run(email, func(t *testing.T) {
				t.Parallel()
				results[i], _, _ = client.call(t, "POST", "/v1/auth/casdoor/link", input, "")
			})
		}
	})
	a, b := results[0], results[1]
	if !(a == 200 && b == 409 || a == 409 && b == 200) {
		t.Fatalf("expected one session and one conflict, got %d and %d", a, b)
	}
	var linked, completed int64
	if err = f.a.DB.Table("portal_casdoor_customers").Count(&linked).Error; err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Model(&emailVerification{}).Where("kind='casdoor_link' AND completed_at IS NOT NULL").Count(&completed).Error; err != nil {
		t.Fatal(err)
	}
	if linked != 1 || completed != 1 {
		t.Fatalf("expected one committed confirmation, got %d links and %d completions", linked, completed)
	}
}

func TestPostgresCasdoorLinkRequiresCurrentEmail(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	const email = "before@example.test"
	f.registered(t, email)
	a := f.a
	a.Config.Casdoor = CasdoorConfig{Issuer: "https://auth.example.test", ClientID: "studio", Secret: "test"}
	f.finishCustomerSSO(t, "original")
	origin, _ := url.Parse(f.server.URL)
	var signup string
	for _, cookie := range f.client.Jar.Cookies(origin) {
		if cookie.Name == "tokstudio_signup" {
			signup = a.casdoorKey("signup", cookie.Value)
		}
	}
	if err := a.Redis.Expire(t.Context(), signup, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := f.call(t, "POST", "/v1/auth/casdoor/email", map[string]string{"email": email}, ""); status != 401 {
		t.Fatal("sent a five-minute code with one minute left to confirm", status)
	}
	f.finishCustomerSSO(t, "original")
	st, out, _ := f.call(t, "POST", "/v1/auth/casdoor/email", map[string]string{"email": email}, "")
	mustOK(t, st, out)
	id := out["verification_id"].(string)
	code := f.queuedCodes(t, id)["casdoor_link"]
	if err := a.DB.Model(&emailVerification{}).Where("id=?", id).Update("expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	st, out, _ = f.call(t, "POST", "/v1/auth/casdoor/link", map[string]string{"verification_id": id, "code": code}, "")
	assertVerificationError(t, st, out, 400, "invalid_verification_code")
	st, out, _ = f.call(t, "POST", "/v1/auth/casdoor/email", map[string]string{"email": email}, "")
	mustOK(t, st, out)
	id = out["verification_id"].(string)
	code = f.queuedCodes(t, id)["casdoor_link"]
	if err := a.DB.Exec("UPDATE organization_customer_identities SET is_current=false WHERE email_normalized=?", email).Error; err != nil {
		t.Fatal(err)
	}
	st, _, _ = f.call(t, "POST", "/v1/auth/casdoor/link", map[string]string{"verification_id": id, "code": code}, "")
	if st != 400 {
		t.Fatal("linked a retired mailbox")
	}
	var count int64
	if err := a.DB.Table("portal_casdoor_customers").Count(&count).Error; err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
