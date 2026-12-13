package portal

import (
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestActionAuthorityMatchesThePermissionThatActuallyPerformsIt(t *testing.T) {
	contains := func(values []string, want string) bool {
		for _, value := range values {
			if value == want {
				return true
			}
		}
		return false
	}
	finance := navigationPermissions([]string{"payments.manage", "ledger.read"}, organization.OEM)
	if contains(finance, "exits.read") || contains(finance, "refunds.read") || !contains(finance, "takeovers.read") {
		t.Fatal("finance must review takeovers without removed refund actions", finance)
	}
	cooperation := navigationPermissions([]string{"cooperation.manage"}, organization.OEM)
	if !contains(cooperation, "exits.read") || contains(cooperation, "refunds.read") {
		t.Fatal("procurement authority opened the wrong finance workspace", cooperation)
	}
}
