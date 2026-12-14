package portal

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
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
	for _, u := range []organization.RegistrationResult{r, direct} {
		_, e := a.Ledger.IssueCredit(ctx, nil, ledger.CreditInput{OperatorID: u.Ownership.OperatorID, CustomerID: u.Customer.ID, ActorID: old.OwnerStaffID, BusinessKey: "legacy", Reason: "gift", SourceID: uuid.NewString(), Kind: "manual_gift", Amount: ledger.MustDecimal("14")})
		must(e)
	}
	partnerKey, err := a.Usage.CreateKey(ctx, direct.Customer.ID, "direct-key", usage.KeyInput{Name: "direct", Period: "lifetime", Timezone: "UTC"})
	must(err)
	must(db.Exec("INSERT INTO organization_staff_memberships(id,operator_id,staff_id,role) VALUES(gen_random_uuid(),?,?,'owner')", ch.Operator.ID, old.OwnerStaffID).Error)
	manager := managerKeyForPartnerTest(t, f, ch.Operator.ID)
	link := map[string]any{"customer_id": direct.Customer.ID, "external_user_id": "legacy-client"}
	bind := uuid.NewString()
	for _, token := range []string{bind, bind, uuid.NewString()} {
		res := partnerTestCall(t, f, manager, "customer.bindExternalId", token, link, 200)
		if res["customer"].(map[string]any)["customer_id"] != direct.Customer.ID {
			t.Fatal("binding replaced original customer")
		}
	}
	link["external_user_id"] = "other-client"
	if conflict := partnerTestCall(t, f, manager, "customer.bindExternalId", uuid.NewString(), link, 409); conflict["code"] != "conflict" {
		t.Fatal("duplicate binding accepted")
	}
	link["customer_id"] = r.Customer.ID
	partnerTestCall(t, f, manager, "customer.bindExternalId", uuid.NewString(), link, 404)
	key, err := a.Usage.CreateKey(ctx, r.Customer.ID, "key", usage.KeyInput{Name: "before", Period: "lifetime", Timezone: "UTC"})
	must(err)
	// Include both supported sources and a deliberately unrelated brand.
	var before time.Time
	must(db.Raw("SELECT clock_timestamp()").Row().Scan(&before))
	ids := []string{}
	unrelated := uuid.NewString()
	for i, source := range []usage.RequestSource{usage.SourceAPI, usage.SourcePlayground, usage.SourceAPI} {
		brand := old.BrandID
		if i == 2 {
			brand = unrelated
		}
		id := uuid.NewString()
		ids = append(ids, id)
		must(db.Create(&usage.Request{ID: id, CustomerID: r.Customer.ID, OperatorID: old.OperatorID, BrandID: brand, OwnershipVersion: r.Ownership.Version, KeyID: key.Key.ID, Source: source, BusinessKey: id, Fingerprint: "cutover-history", ModelID: "archived", Operation: modelruntime.Chat, Status: "completed", AcceptedAt: before, CompletedAt: &before, UsageDeadline: before.Add(time.Minute), WindowStart: before, PriceSnapshot: json.RawMessage("{}"), Candidates: json.RawMessage("[]")}).Error)
	}
	batch := usage.ImageBatch{ID: uuid.NewString(), KeyID: key.Key.ID, CustomerID: r.Customer.ID, BrandID: old.BrandID, BusinessKey: uuid.NewString(), Fingerprint: "batch", ModelID: "archived", TaskName: "example", CreatedAt: before}
	must(db.Create(&batch).Error)
	must(db.Exec("INSERT INTO usage_image_batch_items(batch_id,custom_id,position,request_id) VALUES(?,?,0,?)", batch.ID, "first", ids[0]).Error)
	wrong := batch
	wrong.ID, wrong.BusinessKey, wrong.BrandID = uuid.NewString(), uuid.NewString(), unrelated
	must(db.Create(&wrong).Error)
	must(db.Exec("INSERT INTO usage_image_batch_items(batch_id,custom_id,position,request_id) VALUES(?,?,0,?)", wrong.ID, "other", ids[2]).Error)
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
	moved, err := a.Usage.AuthenticateKey(ctx, site.BrandID, key.Secret)
	must(err)
	page, err := a.openAPIUsage(ctx, openAPIUsageScope{BrandID: site.BrandID, CustomerID: r.Customer.ID, KeyID: key.Key.ID}, openAPIUsageParams{})
	must(err)
	items := page["items"].([]gin.H)
	if len(items) != 2 {
		t.Fatalf("expected two transferred requests, got %d", len(items))
	}
	for _, item := range items {
		if item["model_request_id"] == ids[2] {
			t.Fatal("unrelated brand leaked")
		}
	}
	original, err := a.Usage.RequestForKey(ctx, moved, ids[0])
	must(err)
	if original.BrandID != old.BrandID || original.OperatorID != old.OperatorID {
		t.Fatal("historical attribution overwritten")
	}
	if _, err := a.Usage.RequestForKey(ctx, moved, ids[2]); err == nil {
		t.Fatal("unrelated request readable")
	}
	// The same migration proof is required on each browser path. An
	// unrelated request with this very Key must not leak through totals,
	// detail, downloads, or result recovery.
	filter := usage.StatementFilter{Customer: r.Customer.ID, Brand: site.BrandID, From: before.Add(-time.Minute), Until: before.Add(time.Minute)}
	statement, totals, err := a.Usage.CustomerStatement(ctx, filter)
	must(err)
	if len(statement) != 2 || totals.Requests != 2 {
		t.Fatalf("customer statement after transfer: %d rows / %d totals", len(statement), totals.Requests)
	}
	for _, row := range statement {
		if row.ID != ids[0] && row.ID != ids[1] {
			t.Fatal("wrong request in customer statement")
		}
	}
	for _, id := range ids[:2] {
		v, err := a.Usage.CustomerRequest(ctx, r.Customer.ID, site.BrandID, id)
		must(err)
		if v.ID != id || v.BrandID != old.BrandID {
			t.Fatal("incorrect customer attribution")
		}
	}
	playback, err := a.Usage.GetPlaygroundRequest(ctx, r.Customer.ID, site.BrandID, key.Key.ID, ids[1])
	must(err)
	if playback.ID != ids[1] {
		t.Fatal("lost transferred playground request")
	}
	assertHidden := func(err error) {
		t.Helper()
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			t.Fatalf("unrelated or unproven request returned: %v", err)
		}
	}
	_, err = a.Usage.CustomerRequest(ctx, r.Customer.ID, site.BrandID, ids[2])
	assertHidden(err)
	_, err = a.Usage.CustomerRequest(ctx, direct.Customer.ID, site.BrandID, ids[0])
	assertHidden(err)
	// The same mailbox can legitimately exist in another brand. Only the
	// original customer owns this history, even on the original domain.
	email := "retail@example.test"
	var other organization.RegistrationResult
	must(db.Transaction(func(tx *gorm.DB) error {
		var e error
		other, e = a.Organization.CreatePartnerCustomer(ctx, tx, ch.Operator.ID, old.OwnerStaffID, uuid.NewString(), "Other account", &email, nil)
		return e
	}))
	if other.Customer.ID == r.Customer.ID || other.Customer.BrandID != old.BrandID {
		t.Fatal("same email was merged across independent brands")
	}
	_, err = a.Usage.CustomerRequest(ctx, other.Customer.ID, old.BrandID, ids[0])
	assertHidden(err)
	_, err = a.Usage.GetPlaygroundRequest(ctx, r.Customer.ID, site.BrandID, partnerKey.Key.ID, ids[1])
	assertHidden(err)
	_, _, _, err = a.Usage.ReadCustomerResultPreview(ctx, r.Customer.ID, site.BrandID, ids[2])
	assertHidden(err)
	_, err = a.Usage.ReadCustomerResult(ctx, r.Customer.ID, site.BrandID, ids[2])
	assertHidden(err)
	list, _, err := a.Usage.ListImageBatches(ctx, moved, "", 10)
	must(err)
	if len(list) != 1 || len(list[0].Items) != 1 || list[0].Items[0].RequestID != ids[0] {
		t.Fatal("historical batch missing after transfer")
	}
	_, err = a.Usage.ReadImageBatch(ctx, moved, wrong.ID)
	assertHidden(err)
	_, err = a.Usage.ReadImageBatch(ctx, partnerKey.Key, batch.ID)
	assertHidden(err)
	t.Log("cutover history: 1 API + 1 playground in browser, API and detail, unrelated brand denied for detail, preview and raw result")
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
	if balance.Purpose != ledger.OrdinaryATGAccountPurpose {
		t.Fatal("expected a permanent ordinary balance")
	}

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
	_, err = a.Usage.SetKeyState(ctx, r.Customer.ID, moved.ID, "disabled", moved.Version)
	must(err)
	openCall(t, f, a.Config.OfficialHost)("GET", "/v1/usage", key.Secret, "", nil, 401)
	_, err = a.Usage.CustomerRequest(ctx, r.Customer.ID, site.BrandID, ids[0])
	must(err)
	for _, secret := range []string{partnerKey.Secret, manager} {
		a.Config.LegacyPartnerHost = true
		checkHost(a.Config.OfficialHost, secret, 200)
		checkHost(a.Config.InternalHost, secret, 200)
		checkHost("untrusted.example.test", secret, map[bool]int{true: 401, false: 404}[secret == manager])
		a.Config.LegacyPartnerHost = false
		checkHost(a.Config.OfficialHost, secret, 401)
		checkHost(a.Config.InternalHost, secret, 200)
	}
	a.Config.LegacyPartnerHost = true
	checkPartnerTransition(t, f, ch.Operator.ID, direct.Customer.ID, manager, partnerKey.Secret)
	if db.Migrator().HasTable("ledger_monetary_settings") {
		t.Fatal("mutable base conversion retained")
	}
}
