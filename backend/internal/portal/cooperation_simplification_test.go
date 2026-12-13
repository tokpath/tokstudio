package portal

import (
	"testing"

	"github.com/google/uuid"
)

func TestPostgresTakeoverHasNoCashSettlementEndpoint(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	status, _, _ := f.call(t, "POST", "/v1/operators/"+f.a.Installation.OperatorID+"/takeovers/"+uuid.NewString()+"/settle", map[string]any{}, uuid.NewString())
	if status != 404 {
		t.Fatal("removed settlement route", status)
	}
}
