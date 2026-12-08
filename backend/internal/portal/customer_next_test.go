package portal

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

func TestSafeCustomerNext(t *testing.T) {
	cases := []struct{ raw, want string }{
		{"/workspace/models?model=public-model", "/workspace/models?model=public-model"},
		{"/workspace/models?pool_id=00000000-0000-0000-0000-000000000002&model=shared%2Fchat&next=https%3A%2F%2Fevil.test", "/workspace/models?model=shared%2Fchat&pool_id=00000000-0000-0000-0000-000000000002"},
		{"/workspace/playground?model=public-model&key_id=00000000-0000-0000-0000-000000000003&pool_id=invalid", "/workspace/playground?model=public-model&key_id=00000000-0000-0000-0000-000000000003"},
		{"/workspace/plans?kol_activity=kol-one&plan=plan-one&invite=forged", "/workspace/plans?plan=plan-one&kol_activity=kol-one"},
		{"/workspace/playground?model=model-one&next=https%3A%2F%2Fevil.test", "/workspace/playground?model=model-one"},
		{"/workspace/models?plan=unrelated", "/workspace/models"},
		{"/workspace/plans?plan=first&plan=second", "/workspace/plans?plan=first"},
		{"/workspace/models?model=%5C%5Cevil.test", "/workspace/models"},
	}
	for _, raw := range []string{"", "https://evil.test/workspace/models", "//evil.test/workspace/plans", "/\\evil.test/workspace/models", "/workspace/models\\evil", "/workspace/plans/../models", "/workspace%2fmodels", "/workspace/models/", "/workspace/orders", "/manage/operator/plans", "/workspace/models#//evil", "/workspace/models?model=%ZZ", "/workspace/models?model=bad\nvalue"} {
		cases = append(cases, struct{ raw, want string }{raw, ""})
	}
	for _, tc := range cases {
		t.Run(tc.raw, func(t *testing.T) {
			if got := safeCustomerNext(tc.raw); got != tc.want {
				t.Fatalf("safeCustomerNext(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		})
	}
}

func TestPortalRegistrationContinuationStaysOutOfVerificationMail(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	for i, next := range []string{"/workspace/plans?plan=plan-one&kol_activity=kol-one&invite=forged", "//evil.test/workspace/plans"} {
		status, out, _ := f.call(t, "POST", "/v1/auth/registrations", map[string]any{"email": fmt.Sprintf("continuation-%d@example.test", i), "password": "customer-password-test", "display_name": "Customer", "next": next}, "")
		mustOK(t, status, out)
		id := out["registration_id"].(string)
		if err := f.a.RunMailJobs(context.Background(), "continuation-mail", 1); err != nil {
			t.Fatal(err)
		}
		f.box.mu.Lock()
		message := f.box.messages[len(f.box.messages)-1]
		f.box.mu.Unlock()
		if strings.Contains(message.Text, "http") || strings.Contains(message.Text, next) || strings.Contains(message.Text, id) {
			t.Fatal("verification email exposed a link or browser continuation")
		}
		status, out, _ = f.call(t, "POST", "/v1/auth/verify", map[string]string{"registration_id": id, "code": mailVerificationCode(t, message)}, "")
		mustOK(t, status, out)
	}
}
