package portal

import (
	"context"
	"testing"
)

func TestChannelTransitionCommandBoundary(t *testing.T) {
	for _, state := range []string{"preparing", "awaiting_approval", "completed"} {
		for _, path := range []string{"pricing", "marketing", "gifts", "business-status", "exits", "atg/settings", "atg/gifts", "atg/policy", "atg/function", "notifications"} {
			if channelCommandAllowed(state, path) {
				t.Errorf("%s allowed new business %s", state, path)
			}
		}
		for _, path := range []string{"invoices/invoice/register", "invoices/invoice/files", "procurement-invoices", "atg/resolve", "evidence", "exports", "notifications/read-all", "notifications/notice/read", "staff"} {
			if !channelCommandAllowed(state, path) {
				t.Errorf("%s blocked historical work %s", state, path)
			}
		}
	}
	if !channelCommandAllowed("preparing", "atg/receive") || !channelCommandAllowed("preparing", "atg/payouts") || channelCommandAllowed("completed", "atg/receive") || channelCommandAllowed("completed", "atg/payouts") {
		t.Fatal("outstanding preparation boundary")
	}
}

func TestPostgresCancelledTakeoverRestoresActionsWithoutReopeningBusiness(t *testing.T) {
	s := stockSetup(t)
	f := s.f
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + s.oem + "/takeovers"
	status, out, _ := f.call(t, "POST", base, map[string]any{"channel_id": s.channel}, "")
	mustOK(t, status, out)
	status, out, _ = f.call(t, "POST", base+"/"+out["id"].(string)+"/cancel", map[string]any{}, "")
	mustOK(t, status, out)
	op, e := f.a.Organization.GetOperator(context.Background(), nil, s.channel)
	if e != nil {
		t.Fatal(e)
	}
	if transition, e := f.a.operatorTransition(context.Background(), op); e != nil || transition != nil {
		t.Fatal("cancelled workspace still locked", transition, e)
	}
	business, e := f.a.Organization.GetBusinessStatus(context.Background(), nil, s.channel)
	if e != nil || business.NewPurchase || business.Registration {
		t.Fatal("cancel reopened business", business, e)
	}
	status, out, _ = f.call(t, "POST", "/v1/operators/"+s.channel+"/exits", map[string]any{}, "")
	mustOK(t, status, out)
}
