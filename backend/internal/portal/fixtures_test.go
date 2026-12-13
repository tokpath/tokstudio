package portal

import (
	"context"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"testing"
	"time"
)

func riskOperators(t *testing.T, f *testApp) map[organization.OperatorKind]string {
	t.Helper()
	owner := f.a.Installation.OwnerStaffID
	operators := map[organization.OperatorKind]string{organization.Platform: f.a.Installation.OperatorID}
	parent := f.a.Installation.OperatorID
	for _, kind := range []organization.OperatorKind{organization.OEM, organization.Channel} {
		child, err := f.a.Organization.CreateOperator(context.Background(), nil, organization.CreateOperatorInput{ActorStaffID: owner, ParentOperatorID: parent, Kind: kind, Name: "Risk " + string(kind), BrandName: "Risk OEM"})
		if err != nil {
			t.Fatal(err)
		}
		inv, err := f.a.Organization.InviteStaff(context.Background(), nil, owner, child.Operator.ID, "owner@example.test", "owner")
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.a.Organization.AcceptStaffInvitation(context.Background(), nil, inv.Token, organization.VerifiedStaff{ID: owner, Email: "owner@example.test", EmailVerified: true})
		if err != nil {
			t.Fatal(err)
		}
		operators[kind], parent = child.Operator.ID, child.Operator.ID
	}
	return operators
}
func (f *testApp) seedPaymentOperatorRoles(t *testing.T) []map[string]string {
	t.Helper()
	ctx := t.Context()
	parent, actor := f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	roles := []map[string]string{}
	for _, kind := range []organization.OperatorKind{organization.OEM, organization.Channel} {
		label := string(kind)
		created, e := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: actor, ParentOperatorID: parent, Kind: kind, Name: "Payment " + label, BrandName: "Payment test brand"})
		if e != nil {
			t.Fatal(e)
		}
		email, password := label+"-fees@example.test", "operator-password-test"
		hash, e := organization.HashPassword(password)
		if e != nil {
			t.Fatal(e)
		}
		person := Staff{ID: uuid.NewString(), Email: email, DisplayName: "Payment " + label, PasswordHash: hash, Version: 1, Status: "active", EmailVerified: true, CreatedAt: time.Now()}
		if e = f.a.DB.Create(&person).Error; e != nil {
			t.Fatal(e)
		}
		invite, e := f.a.Organization.InviteStaff(ctx, nil, actor, created.Operator.ID, email, "owner")
		if e != nil {
			t.Fatal(e)
		}
		if _, e = f.a.Organization.AcceptStaffInvitation(ctx, nil, invite.Token, organization.VerifiedStaff{ID: person.ID, Email: email, EmailVerified: true}); e != nil {
			t.Fatal(e)
		}
		roles = append(roles, map[string]string{"kind": label, "operator": created.Operator.ID, "email": email, "password": password})
		parent, actor = created.Operator.ID, person.ID
	}
	return roles
}

type stockFixture struct {
	f            *testApp
	oem, channel string
}

func stockSetup(t *testing.T) stockFixture {
	t.Helper()
	f := setupPortal(t)
	ids := riskOperators(t, f)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	return stockFixture{f, ids[organization.OEM], ids[organization.Channel]}
}
