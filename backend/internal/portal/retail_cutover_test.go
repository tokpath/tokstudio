package portal

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

func TestRetailCutoverPreservesAssetsAndChannel(t *testing.T) {
	f := setupPortal(t)
	a := f.a
	ctx := t.Context()
	db := a.DB
	old := a.Installation
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.Exec("UPDATE organization_operator_statuses SET registration=true,model_usage=true").Error)
	ch, err := a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: old.OwnerStaffID, ParentOperatorID: old.OperatorID, Kind: organization.Channel, Name: "Partner"})
	must(err)
	must(db.Exec("UPDATE organization_operators SET lifecycle='active'").Error)
	must(db.Exec("UPDATE organization_operator_statuses SET registration=true,model_usage=true").Error)
	register := func(email, code string) organization.RegistrationResult {
		c, e := a.Organization.BeginRegistration(ctx, nil, organization.RegistrationIntentRequest{BrandID: old.BrandID, InviteCode: code, Email: email, Password: "valid-test-password"})
		must(e)
		_, e = a.Organization.VerifyEmail(ctx, nil, c.Intent.ID, c.VerificationToken)
		must(e)
		r, e := a.Organization.CompleteRegistration(ctx, nil, organization.CompleteRegistrationInput{IntentID: c.Intent.ID, VerificationToken: c.VerificationToken})
		must(e)
		return r
	}
	r := register("retail@example.test", "")
	_ = register("invitee@example.test", r.InviteCode)
	direct := register("partner@example.test", ch.InviteCode)
	must(db.Transaction(func(tx *gorm.DB) error {
		_, e := a.Ledger.MoveStock(ctx, tx, ch.Operator.ID, old.OwnerStaffID, "stock", "legacy", uuid.NewString(), "", ledger.MustDecimal("100"))
		return e
	}))
	until := time.Now().Add(time.Hour)
	for _, u := range []organization.RegistrationResult{r, direct} {
		_, e := a.Ledger.IssueGrant(ctx, nil, ledger.GrantInput{OperatorID: u.Ownership.OperatorID, CustomerID: u.Customer.ID, OrderID: uuid.NewString(), BusinessKey: "legacy", ActorID: old.OwnerStaffID, Reason: "gift", Sources: []ledger.GrantSource{{Kind: "manual_gift", Amount: ledger.MustDecimal("14")}}, EffectiveAt: time.Now(), ExpiresAt: &until})
		must(e)
	}
	partnerKey, err := a.Usage.CreateKey(ctx, direct.Customer.ID, "direct-key", usage.KeyInput{Name: "direct", Period: "lifetime", Timezone: "UTC"})
	must(err)
	must(db.Exec("INSERT INTO organization_staff_memberships(id,operator_id,staff_id,role) VALUES(gen_random_uuid(),?,?,'owner')", ch.Operator.ID, old.OwnerStaffID).Error)
	manager := managerKeyForPartnerTest(t, f, ch.Operator.ID)
	key, err := a.Usage.CreateKey(ctx, r.Customer.ID, "key", usage.KeyInput{Name: "before", Period: "lifetime", Timezone: "UTC"})
	must(err)
	policy, err := a.Incentives.SetPolicy(ctx, nil, old.OwnerStaffID, old.OperatorID, incentives.PolicyInput{
		ThresholdATG: ledger.MustDecimal("50"), DirectRate: ledger.MustDecimal("0.05"),
	})
	must(err)
	must(InstallRetail(ctx, db, old))
	must(InstallRetail(ctx, db, old))
	var site RetailSite
	must(db.Table("atg_cutover").Where("id='retail'").Take(&site).Error)
	current, err := a.Incentives.CurrentPolicy(ctx, nil, site.OperatorID)
	must(err)
	if current.Version != policy.Version || current.ThresholdATG.String() != "50" || current.DirectRate.String() != "0.05" {
		t.Fatalf("copied policy hidden by default: %+v", current)
	}
	updated, err := a.Incentives.SetPolicy(ctx, nil, old.OwnerStaffID, site.OperatorID, incentives.PolicyInput{
		ExpectedVersion: current.Version, ThresholdATG: ledger.MustDecimal("80"),
	})
	must(err)
	next, err := a.Incentives.CurrentPolicy(ctx, nil, site.OperatorID)
	must(err)
	if next.Version != updated.Version || next.ThresholdATG.String() != "80" {
		t.Fatal(next)
	}
	auth, err := a.Organization.AuthenticateCredentials(ctx, nil, site.BrandID, "retail@example.test", "valid-test-password")
	must(err)
	if auth.Customer.ID != r.Customer.ID || auth.Ownership.OperatorID != site.OperatorID {
		t.Fatal(auth)
	}
	_, err = a.Organization.AuthenticateCredentials(ctx, nil, old.BrandID, "partner@example.test", "valid-test-password")
	must(err)
	_, err = a.Usage.AuthenticateKey(ctx, site.BrandID, key.Secret)
	must(err)
	stock, e := a.ATG.Stock(ctx, nil, ch.Operator.ID)
	must(e)
	if stock.Available.String() != "86" {
		t.Fatal(stock)
	}
	var balance ledger.Account
	must(db.Where("operator_id=? AND owner_id=? AND purpose LIKE 'customer:atg:%'", site.OperatorID, r.Customer.ID).Take(&balance).Error)
	if balance.Available().String() != "14" {
		t.Fatal(balance)
	}
	var n int64
	must(db.Table("ledger_grants").Where("expires_at IS NOT NULL").Count(&n).Error)
	if n != 0 {
		t.Fatal("unspent credits retained an expiry")
	}
	m, err := ledger.RequireMonetary(ctx, db)
	must(err)
	a.Retail = site
	a.Config.InternalHost = "inner.example.test"
	a.Config.LegacyPartnerHost = true
	checkHost := func(host, secret string, want int) {
		t.Helper()
		req, err := http.NewRequest("GET", f.server.URL+"/v1/balance", nil)
		must(err)
		if strings.HasPrefix(secret, partnerCredentialPrefix) {
			req, err = http.NewRequest("POST", f.server.URL+"/partner/v1", strings.NewReader("{\"method\":\"model.list\",\"params\":{}}"))
			must(err)
			req.Header.Set("Content-Type", "application/json")
		}
		req.Host = host
		req.Header.Set("Authorization", "Bearer "+secret)
		resp, err := http.DefaultClient.Do(req)
		must(err)
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d want %d", host, req.URL.Path, resp.StatusCode, want)
		}
	}
	checkHost(a.Config.OfficialHost, key.Secret, 200)
	checkHost(a.Config.InternalHost, key.Secret, 401)
	for _, secret := range []string{partnerKey.Secret, manager} {
		a.Config.LegacyPartnerHost = true
		checkHost(a.Config.OfficialHost, secret, 200)
		checkHost(a.Config.InternalHost, secret, 200)
		checkHost("untrusted.example.test", secret, map[bool]int{true: 401, false: 404}[secret == manager])
		a.Config.LegacyPartnerHost = false
		checkHost(a.Config.OfficialHost, secret, 401)
		checkHost(a.Config.InternalHost, secret, 200)
	}
	if m.Currency != "USD" || m.AtgPerUnit.String() != "100" {
		t.Fatal(m)
	}
}
