package portal

import (
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/organization"
)

const staffLinkPath = "/v1/auth/casdoor/staff-link"

func (f *testApp) pendingStaffLink(t *testing.T, sub string) string {
	t.Helper()
	if next := f.finishSSO(t, casdoorFlow{Kind: "staff", Subject: sub}); !strings.Contains(next, "casdoor=link-staff") {
		t.Fatal("missing prompt", next)
	}
	status, out, _ := f.call(t, "GET", staffLinkPath, nil, "")
	mustOK(t, status, out)
	if link, ok := out["link_id"].(string); ok && len(link) == 64 {
		return link
	}
	t.Fatal("missing staff link ID")
	return ""
}

func TestPostgresCasdoorStaffLinkChannel(t *testing.T) {
	f := setupPortal(t)
	a := f.a
	channel, owner, _ := reviewChannel(t, f)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const password = "Local-channel-82"
	hash, err := organization.HashPassword(password)
	must(err)
	must(a.DB.Model(&owner).Updates(map[string]any{"password_hash": hash, "email_verified": false}).Error)
	a.Config.Casdoor = CasdoorConfig{Issuer: "https://auth.example.test", ClientID: "studio", Secret: "test"}
	a.Config.InternalHost = "inner.example.test"
	if dest := f.finishSSO(t, casdoorFlow{Kind: "staff", Subject: "staff-a"}); !strings.Contains(dest, "staff-entry") {
		t.Fatal("storefront should direct staff to the internal host", dest)
	}
	for _, method := range []string{"GET", "POST"} {
		if st, _, _ := f.call(t, method, staffLinkPath, nil, ""); st != 403 {
			t.Fatalf("public %s returned %d", method, st)
		}
	}
	// Serve the internal hostname on the test listener.
	a.Config.InternalHost, a.Config.OfficialHost = "127.0.0.1", "store.example.test"
	if dest := f.finishSSO(t, casdoorFlow{Kind: "staff", Subject: "staff-a", Invitation: "bad"}); !strings.Contains(dest, "failed") {
		t.Fatal("invalid invitation fell back to password")
	}
	if st, _, _ := f.call(t, "GET", staffLinkPath, nil, ""); st != 401 {
		t.Fatal("unexpected pending link", st)
	}
	old := f.pendingStaffLink(t, "staff-a")
	_, out, _ := f.call(t, "POST", "/v1/auth/casdoor/start", map[string]string{"kind": "staff"}, "")
	if _, ok := out["url"]; !ok {
		t.Fatal("could not restart sign-in")
	}
	if st, _, _ := f.call(t, "GET", staffLinkPath, nil, ""); st != 401 {
		t.Fatal("stale staff link still available", st)
	}
	link := f.pendingStaffLink(t, "staff-b")
	// A second browser may already have a pending link for the same subject.
	jar, _ := cookiejar.New(nil)
	other := &testApp{a: a, server: f.server, client: &http.Client{Jar: jar}}
	parallelLink := other.pendingStaffLink(t, "staff-b")
	post := func(id, pwd string, expected int) map[string]any {
		t.Helper()
		st, body, _ := f.call(t, "POST", staffLinkPath, map[string]string{"link_id": id, "email": owner.Email, "password": pwd}, "")
		if st != expected {
			t.Fatalf("staff link got %d want %d", st, expected)
		}
		return body
	}
	post(old, password, 401)
	post(link, "incorrect-password", 401)
	must(a.DB.Model(&owner).Update("must_change_password", true).Error)
	post(link, password, 401)
	must(a.DB.Model(&owner).Updates(map[string]any{"must_change_password": false, "status": "disabled"}).Error)
	post(link, password, 401)
	must(a.DB.Model(&owner).Update("status", "active").Error)
	member := a.DB.Table("organization_staff_memberships").Where("staff_id=?", owner.ID)
	must(member.Update("status", "suspended").Error)
	post(link, password, 401)
	var n int64
	must(a.DB.Table("portal_casdoor_staff").Count(&n).Error)
	if n != 0 {
		t.Fatal("ineligible staff were bound")
	}
	must(a.DB.Exec("UPDATE organization_staff_memberships SET status='active' WHERE staff_id=?", owner.ID).Error)
	out = post(link, password, 200)
	ws := out["workspaces"].([]any)
	if len(ws) != 1 || ws[0].(map[string]any)["operator"].(map[string]any)["id"] != channel.Operator.ID ||
		out["staff"].(map[string]any)["id"] != owner.ID {
		t.Fatal("lost channel role or gained another role")
	}
	var current Staff
	must(a.DB.First(&current, "id=?", owner.ID).Error)
	if current.Version != owner.Version+1 || current.EmailVerified || organization.CheckPassword(current.PasswordHash, password) {
		t.Fatal("did not retire old password, or assigned email verification without proof")
	}
	post(link, password, 401)
	otherCreds := map[string]string{"link_id": parallelLink, "email": "owner@example.test", "password": "owner-password-test"}
	if st, _, _ := other.call(t, "POST", staffLinkPath, otherCreds, ""); st != 401 {
		t.Fatal("one Casdoor identity claimed a second staff account", st)
	}
	var original Staff
	must(a.DB.First(&original, "id=?", a.Installation.OwnerStaffID).Error)
	if !organization.CheckPassword(original.PasswordHash, otherCreds["password"]) {
		t.Fatal("competing binding changed the other employee's password")
	}
	var linked string
	must(a.DB.Table("portal_casdoor_staff").Where("staff_id=?", owner.ID).Pluck("subject", &linked).Error)
	if linked != "staff-b" {
		t.Fatal("bound wrong Casdoor identity")
	}
}

func TestPostgresCasdoorStaffLinkBoundaries(t *testing.T) {
	f := setupPortal(t)
	a := f.a
	if st, _, _ := f.call(t, "GET", staffLinkPath, nil, ""); st != 403 {
		t.Fatal("enabled without SSO", st)
	}
	a.Config.Casdoor = CasdoorConfig{Issuer: "https://auth.example.test", ClientID: "studio", Secret: "test"}
	link := f.pendingStaffLink(t, "pending")
	creds := map[string]string{"link_id": link, "email": "owner@example.test", "password": "owner-password-test"}
	origin, _ := url.Parse(f.server.URL)
	var pending *http.Cookie
	for _, cookie := range f.client.Jar.Cookies(origin) {
		if cookie.Name == "tokstudio_signup" {
			pending = cookie
		}
	}
	if pending == nil {
		t.Fatal("missing pending cookie")
	}
	st, _, _ := f.call(t, "POST", "/v1/auth/logout", nil, "")
	if st != 200 {
		t.Fatal("logout", st)
	}
	f.client.Jar.SetCookies(origin, []*http.Cookie{pending})
	if st, _, _ := f.call(t, "POST", staffLinkPath, creds, ""); st != 401 {
		t.Fatal("logout left a usable proof", st)
	}

	creds["link_id"] = f.pendingStaffLink(t, "exhausted")
	for i := 0; i < 10; i++ {
		if err := a.limitAuth(t.Context(), []string{"staff-link:subject:exhausted"}, 10); err != nil {
			t.Fatal(err)
		}
	}
	if st, _, _ := f.call(t, "POST", staffLinkPath, creds, ""); st != 429 {
		t.Fatal("no identity rate limit", st)
	}
	creds["link_id"] = f.pendingStaffLink(t, "expiring")
	for _, cookie := range f.client.Jar.Cookies(origin) {
		if cookie.Name == "tokstudio_signup" {
			if err := a.Redis.Expire(t.Context(), a.casdoorKey("signup", cookie.Value), -time.Second).Err(); err != nil {
				t.Fatal(err)
			}
		}
	}
	if st, _, _ := f.call(t, "POST", staffLinkPath, creds, ""); st != 401 {
		t.Fatal("expired proof accepted", st)
	}
}

func TestPostgresCasdoorStaffLinkConcurrent(t *testing.T) {
	f := setupPortal(t)
	a := f.a
	a.Config.Casdoor = CasdoorConfig{Issuer: "https://auth.example.test", ClientID: "studio", Secret: "test"}
	jar, _ := cookiejar.New(nil)
	other := &testApp{a: a, server: f.server, client: &http.Client{Jar: jar}}
	var statuses [2]int
	t.Run("competing identities", func(t *testing.T) {
		for i, client := range []*testApp{f, other} {
			sub := []string{"first", "second"}[i]
			input := map[string]string{"link_id": client.pendingStaffLink(t, sub), "email": "owner@example.test", "password": "owner-password-test"}
			t.Run(sub, func(t *testing.T) {
				t.Parallel()
				statuses[i], _, _ = client.call(t, "POST", staffLinkPath, input, "")
			})
		}
	})
	if statuses != [2]int{200, 401} && statuses != [2]int{401, 200} {
		t.Fatal(statuses)
	}
	var bound, sessions int
	if err := a.DB.Raw("SELECT (SELECT count(*) FROM portal_casdoor_staff),(SELECT count(*) FROM portal_sessions WHERE auth_source='casdoor')").Row().Scan(&bound, &sessions); err != nil || bound != 1 || sessions != 1 {
		t.Fatal(err, bound, sessions)
	}
	// No path, even explicitly enabled emergency access, accepts the old password.
	a.Config.Casdoor.EmergencyUntil = time.Now().Add(time.Minute)
	if st, _, _ := f.call(t, "POST", "/v1/auth/login", map[string]string{"email": "owner@example.test", "password": "owner-password-test"}, ""); st != 401 {
		t.Fatal("retired password still accepted", st)
	}
}
