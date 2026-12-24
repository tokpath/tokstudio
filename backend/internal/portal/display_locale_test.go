package portal

import "testing"

func TestPostgresDisplayLocaleIsPrivateToEachPrincipal(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	f.registered(t, "owner@example.test")
	check := func(kind, want string) {
		t.Helper()
		status, out, _ := f.call(t, "GET", "/v1/auth/me", nil, "")
		mustOK(t, status, out)
		if out[kind].(map[string]any)["locale"] != want {
			t.Fatalf("%s preference did not round-trip", kind)
		}
	}
	choose := func(locale string, want int) {
		t.Helper()
		status, out, _ := f.call(t, "POST", "/v1/auth/locale", map[string]string{"locale": locale}, "")
		if status != want || (status == 200 && out["locale"] != locale) {
			t.Fatalf("%s: %d %v", locale, status, out)
		}
	}
	f.login(t, "customer", "owner@example.test", "customer-password-test")
	check("customer", "")
	choose("auto", 400)
	choose("ja", 200)
	choose("ja", 200)
	check("customer", "ja")
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	check("staff", "")
	csrf := f.csrf
	f.csrf = ""
	choose("hi", 403)
	f.csrf = csrf
	choose("ms", 200)
	check("staff", "ms")
	f.login(t, "customer", "owner@example.test", "customer-password-test")
	check("customer", "ja")
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	check("staff", "ms")
}
