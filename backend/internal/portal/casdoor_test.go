package portal

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/branding"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/config"
)

func TestCasdoorConfiguration(t *testing.T) {
	cfg := Config{Config: &config.Config{Env: "production", WebOrigin: "https://test.example.org"}, OfficialHost: "test.example.org", AppKey: strings.Repeat("x", 32)}
	cfg.Casdoor = CasdoorConfig{Issuer: "https://auth.example.org", ClientID: "test", Secret: "secret"}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, origin := range []string{"http://test.example.org", "https://elsewhere.example.org", "https://test.example.org/x"} {
		cfg.WebOrigin = origin
		if cfg.Validate() == nil {
			t.Fatal("bad callback origin accepted", origin)
		}
	}
	cfg.WebOrigin = "https://test.example.org"
	cfg.Casdoor.Secret = ""
	if cfg.Validate() == nil {
		t.Fatal("partial config enabled")
	}
}

func TestPostgresCasdoorOnly(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	f.a.Config.Casdoor = CasdoorConfig{Issuer: "https://auth.example.test", ClientID: "studio", Secret: "test"}
	status, out, _ := f.call(t, "GET", "/v1/public/context", nil, "")
	mustOK(t, status, out)
	if out["casdoor"] != true || out["google_sign_in"] != false {
		t.Fatal(out)
	}
	for _, path := range []string{"login", "google/start", "google/test", "google/finish", "registrations", "email/continue", "staff-invitations/accept", "password-resets", "password-resets/complete", "verify", "staff-password"} {
		status, _, _ = f.call(t, "POST", "/v1/auth/"+path, map[string]string{"email": "owner@example.test", "password": "owner-password-test"}, "")
		if status != 403 {
			t.Fatalf("%s: %d", path, status)
		}
	}
	f.a.Config.Casdoor.EmergencyUntil = time.Now().Add(10 * time.Minute)
	_, out, _ = f.call(t, "GET", "/v1/auth/me", nil, "")
	if out["kind"] != "anonymous" {
		t.Fatal("old owner session became an emergency session")
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	path := "/v1/operators/" + f.a.Installation.OperatorID + "/staff"
	status, _, _ = f.call(t, "POST", path, map[string]string{"email": "test@example.org", "role": "support", "delivery_mode": "manual", "initial_password": "example-password"}, "")
	if status != 403 {
		t.Fatal("manual staff provisioning enabled", status)
	}
	status, _, _ = f.call(t, "POST", path, map[string]string{"email": "owner@example.test", "role": "support"}, "")
	if status == 200 {
		t.Fatal("unusable invitation sent to legacy staff")
	}
	f.a.Config.Casdoor.EmergencyUntil = time.Now().Add(-time.Minute)
	status, out, _ = f.call(t, "GET", "/v1/auth/me", nil, "")
	if status != 200 || out["kind"] != "anonymous" {
		t.Fatal("expired emergency session", out)
	}
	f.a.Config.Casdoor.EmergencyUntil = time.Now().Add(time.Minute)
	f.a.Config.InternalHost = "inner.example.test"
	login := map[string]string{"email": "owner@example.test", "password": "owner-password-test"}
	if status, _, _ = f.call(t, "POST", "/v1/auth/login", login, ""); status != 403 {
		t.Fatal("public storefront allowed emergency login")
	}
	status, out, _ = f.callOnHost(t, f.a.Config.InternalHost, "POST", "/v1/auth/login", login, "")
	mustOK(t, status, out)
	if status, _, _ = f.callOnHost(t, f.a.Config.InternalHost, "POST", "/v1/auth/casdoor/start", map[string]string{"kind": "customer"}, ""); status != 400 {
		t.Fatal("customer flow started on staff host", status)
	}
}

// Exercise a real authorization code exchange and signature check against an isolated issuer.
func TestPostgresCasdoorRoundTrip(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	enc := base64.RawURLEncoding.EncodeToString
	pack := func(v any) string { b, _ := json.Marshal(v); return enc(b) }
	var issuer, nonce, challenge string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/.well-known/jwks":
			json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "test", "n": enc(key.N.Bytes()), "e": enc(big.NewInt(int64(key.E)).Bytes())}}})
		case "/api/login/oauth/access_token":
			digest := sha256.Sum256([]byte(r.FormValue("code_verifier")))
			if r.Method != "POST" || enc(digest[:]) != challenge || r.FormValue("grant_type") != "authorization_code" || r.FormValue("client_id") != "studio" || r.FormValue("client_secret") != "test" || r.FormValue("redirect_uri") != f.server.URL+"/api/v1/auth/casdoor/callback" {
				http.Error(w, "invalid request", 400)
				return
			}
			claims := map[string]any{"iss": issuer, "sub": "edu-user", "aud": "studio", "nonce": nonce, "exp": time.Now().Add(time.Minute).Unix(), "iat": time.Now().Unix()}
			if bad := r.FormValue("code"); bad == "legacy" {
				claims["sub"], claims["email"] = "old-owner", "identity@example.test"
			} else if bad == "exp" {
				claims["exp"] = time.Now().Add(-time.Hour).Unix()
			} else if bad != "valid" {
				claims[bad] = "wrong"
			}
			token := pack(map[string]string{"alg": "RS256", "kid": "test"}) + "." + pack(claims)
			hash := sha256.Sum256([]byte(token))
			sig, _ := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
			json.NewEncoder(w).Encode(map[string]string{"access_token": "synthetic", "token_type": "Bearer", "id_token": token + "." + enc(sig)})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	issuer = server.URL
	f.a.Config.WebOrigin = f.server.URL
	f.a.Config.Casdoor = CasdoorConfig{Issuer: issuer, ClientID: "studio", Secret: "test"}
	f.client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	redirect := func(client *http.Client, path string) string {
		u, err := url.Parse(path)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Get(f.server.URL + strings.TrimPrefix(u.RequestURI(), "/api"))
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		return res.Header.Get("Location")
	}
	var invitation string
	begin := func(kind, code string) string {
		st, out, _ := f.call(t, "POST", "/v1/auth/casdoor/start", map[string]string{"kind": kind, "invitation": invitation}, "")
		mustOK(t, st, out)
		u, _ := url.Parse(out["url"].(string))
		q := u.Query()
		challenge, nonce = q.Get("code_challenge"), q.Get("nonce")
		if nonce == "" || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" {
			t.Fatal("missing flow binding")
		}
		path := "/v1/auth/casdoor/callback?state=" + url.QueryEscape(q.Get("state")) + "&code=" + code
		next := redirect(f.client, path)
		if strings.Contains(redirect(f.client, path), "ticket=") {
			t.Fatal("state replayed")
		}
		return next
	}
	for _, bad := range []string{"aud", "iss", "nonce", "exp", "azp"} {
		if strings.Contains(begin("customer", bad), "ticket=") {
			t.Fatal("accepted", bad)
		}
	}
	other := &http.Client{CheckRedirect: f.client.CheckRedirect}
	stolen := begin("customer", "valid")
	if strings.Contains(redirect(other, stolen), "register") {
		t.Fatal("wrong browser")
	}
	if !strings.Contains(redirect(f.client, begin("staff", "valid")), "casdoor=link-staff") {
		t.Fatal("unlinked staff were not offered a credential check")
	}
	if status, out, _ := f.call(t, "GET", "/v1/auth/me", nil, ""); status != 200 || out["kind"] != "anonymous" {
		t.Fatal("an unlinked identity was granted staff access", status)
	}
	if status, _, _ := f.call(t, "POST", "/v1/auth/casdoor/email", map[string]string{"email": "unrelated@example.test"}, ""); status != 401 {
		t.Fatal("staff session accepted at customer signup", status)
	}
	ticket := begin("customer", "valid")
	if !strings.Contains(redirect(f.client, ticket), "register") {
		t.Fatal("no registration")
	}
	if status, _, _ := f.call(t, "GET", "/v1/auth/casdoor/staff-link", nil, ""); status != 401 {
		t.Fatal("customer session accepted at staff link", status)
	}
	begin("customer", "valid")
	if status, _, _ := f.call(t, "POST", "/v1/auth/casdoor/email", map[string]string{"email": "stale@example.org"}, ""); status != 401 {
		t.Fatal("previous registration survived a new sign-in", status)
	}
	if !strings.Contains(redirect(f.client, begin("customer", "valid")), "register") {
		t.Fatal("no replacement registration")
	}
	if strings.Contains(redirect(f.client, ticket), "register") {
		t.Fatal("ticket replay")
	}
	status, out, _ := f.call(t, "POST", "/v1/auth/casdoor/email", map[string]string{"email": "new-casdoor@example.test"}, "")
	mustOK(t, status, out)
	id := out["registration_id"].(string)
	input := map[string]string{"display_name": "Student", "registration_id": id, "operator_id": f.a.Installation.OperatorID, "code": f.queuedCodes(t, id)["registration"]}
	status, out, _ = f.call(t, "POST", "/v1/auth/casdoor/register", input, "")
	mustOK(t, status, out)
	if out["kind"] != "customer" {
		t.Fatal(out)
	}
	customer := out["customer"].(map[string]any)["id"]
	if !strings.Contains(redirect(f.client, begin("customer", "valid")), "/workspace") {
		t.Fatal("repeat login")
	}
	status, out, _ = f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, out)
	if out["customer"].(map[string]any)["id"] != customer {
		t.Fatal("duplicated customer")
	}

	// Staff access is separate from customer access, even for the same subject.
	f.a.Config.Casdoor.EmergencyUntil = time.Now().Add(time.Minute)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	const colleague = "new-casdoor@example.test"
	status, out, _ = f.call(t, "POST", "/v1/operators/"+f.a.Installation.OperatorID+"/staff", map[string]string{"email": colleague, "role": "support"}, "")
	mustOK(t, status, out)
	if err = f.a.RunMailJobs(t.Context(), "casdoor-invite", 10); err != nil {
		t.Fatal(err)
	}
	for _, msg := range f.box.messages {
		for _, line := range strings.Split(msg.Text, "\n") {
			if msg.To == colleague && strings.Contains(line, "/staff-invitation?") {
				invitation = queryValue(t, line, "token")
			}
		}
	}
	f.a.Config.Casdoor.EmergencyUntil = time.Time{}
	if invitation == "" || !strings.Contains(redirect(f.client, begin("staff", "valid")), "casdoor=staff") {
		t.Fatal("could not accept an invitation")
	}
	if !strings.Contains(redirect(f.client, begin("staff", "valid")), "failed") {
		t.Fatal("invitation replayed")
	}
	invitation = ""
	if !strings.Contains(redirect(f.client, begin("staff", "valid")), "casdoor=staff") {
		t.Fatal("staff could not log back in")
	}
	status, out, _ = f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, out)
	if out["kind"] != "staff" || out["requires_password_change"] != false || len(out["workspaces"].([]any)) != 1 {
		t.Fatal(out)
	}

	// Exercise a different hostname with independent cookies but the same issuer and callback.
	const host = "login.oem.example.test"
	f.casdoorOEM(t, host)
	base := f.server.URL
	transport := &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, f.server.Listener.Addr().String())
	}}
	defer transport.CloseIdleConnections()
	f.client.Transport = transport
	f.server.URL = "http://" + host
	status, out, _ = f.call(t, "POST", "/v1/auth/casdoor/start", map[string]string{"kind": "customer"}, "")
	mustOK(t, status, out)
	f.server.URL = base
	authorize, _ := url.Parse(out["url"].(string))
	query := authorize.Query()
	nonce, challenge = query.Get("nonce"), query.Get("code_challenge")
	if query.Get("redirect_uri") != base+"/api/v1/auth/casdoor/callback" {
		t.Fatal("unexpected OEM callback")
	}
	back := redirect(f.client, "/v1/auth/casdoor/callback?code=valid&state="+query.Get("state"))
	if !strings.HasPrefix(back, "http://"+host+"/api/v1/auth/casdoor/finish?ticket=") {
		t.Fatal("did not return to OEM")
	}
	f.server.URL = "http://" + host
	dest := redirect(f.client, back)
	status, _, _ = f.call(t, "POST", "/v1/auth/casdoor/link", map[string]string{"verification_id": "unavailable", "code": "CODE1234"}, "")
	f.server.URL = base
	if status != http.StatusForbidden {
		t.Fatal("storefront account linking exposed on another OEM", status)
	}
	if !strings.Contains(dest, "casdoor=register") {
		t.Fatal("OEM inherited a different brand's customer", dest)
	}

	// A different verified Casdoor identity can migrate the original staff
	// account, including the OEM role added above, without any email access.
	if !strings.Contains(redirect(f.client, begin("staff", "legacy")), "casdoor=link-staff") {
		t.Fatal("missing original staff sign-in")
	}
	status, out, _ = f.call(t, "GET", "/v1/auth/casdoor/staff-link", nil, "")
	mustOK(t, status, out)
	if out["account"] != "identity@example.test" || out["subject"] != nil {
		t.Fatal("incorrect pending identity")
	}
	creds := map[string]any{"link_id": out["link_id"], "email": " OWNER@example.test ", "password": "owner-password-test"}
	status, out, _ = f.call(t, "POST", "/v1/auth/casdoor/staff-link", creds, "")
	mustOK(t, status, out)
	checkOwner := func(session map[string]any) {
		t.Helper()
		if session["kind"] != "staff" || session["staff"].(map[string]any)["id"] != f.a.Installation.OwnerStaffID ||
			len(session["workspaces"].([]any)) != 2 || session["csrf_token"] == "" {
			t.Fatal("staff identity or memberships changed")
		}
	}
	checkOwner(out)
	if status, _, _ := f.call(t, "POST", "/v1/auth/casdoor/staff-link", creds, ""); status != 401 {
		t.Fatal("used staff link survived confirmation", status)
	}
	f.csrf = out["csrf_token"].(string)
	status, out, _ = f.call(t, "POST", "/v1/auth/logout", nil, "")
	mustOK(t, status, out)
	if !strings.Contains(redirect(f.client, begin("staff", "legacy")), "casdoor=staff&") {
		t.Fatal("linked owner did not sign in directly")
	}
	status, out, _ = f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, out)
	checkOwner(out)
}

func (f *testApp) casdoorOEM(t *testing.T, host string) {
	t.Helper()
	ctx, owner := t.Context(), f.a.Installation.OwnerStaffID
	oem, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: owner, ParentOperatorID: f.a.Installation.OperatorID, Kind: organization.OEM, Name: "OEM merchant", BrandName: "OEM brand", LegalName: "OEM legal"})
	if err != nil {
		t.Fatal(err)
	}
	inv, err := f.a.Organization.InviteFirstOwner(ctx, nil, owner, oem.Operator.ID, "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.a.Organization.AcceptAuthenticatedStaffInvitation(ctx, nil, inv.Token, owner, "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	domain, err := f.a.Branding.RequestDomain(ctx, nil, owner, oem.Brand.ID, host)
	if err != nil {
		t.Fatal(err)
	}
	verified, err := f.a.Branding.VerifyDomain(ctx, owner, domain.Domain.ID, branding.DomainVerifierFunc(func(context.Context, string, string) (branding.DomainVerification, error) {
		return branding.DomainVerification{OwnershipVerified: true, TLSReady: true, RouteReady: true, ProviderReference: "isolated verification"}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.a.Branding.SetDomainEnabled(ctx, nil, owner, verified.ID, true, verified.Version); err != nil {
		t.Fatal(err)
	}
}
