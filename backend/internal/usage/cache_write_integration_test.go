package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func setupCacheWriteModel(t *testing.T, f fixture, lifetimes ...string) string {
	t.Helper()
	profile := modelruntime.DefaultBilling(modelruntime.Chat)
	profile.Input[0].CacheWrite = lifetimes
	m := catalog.PublicModel{
		ID: "cache-write-model", Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat, Streaming: true}},
		Billing: map[modelruntime.Operation]modelruntime.BillingProfile{modelruntime.Chat: profile},
	}
	if err := f.cat.SavePublicModel(f.ctx, f.operator, m, 0); err != nil {
		t.Fatal(err)
	}
	upstreams, err := f.cat.AdminUpstreams(f.ctx, f.operator, "public-model")
	if err != nil || len(upstreams) != 1 {
		t.Fatal(upstreams, err)
	}
	u := upstreams[0]
	u.ID, u.PublicModelID, u.Identity = "cache-write-upstream", m.ID, m.ID
	if err = f.cat.SaveUpstream(f.ctx, f.operator, u, 0); err != nil {
		t.Fatal(err)
	}
	if err = f.cat.SetPublicModelEnabled(f.ctx, f.operator, m.ID, true, 1); err != nil {
		t.Fatal(err)
	}
	if err = f.cat.SetListing(f.ctx, f.operator, m.ID, true, 0); err != nil {
		t.Fatal(err)
	}
	return m.ID
}

func TestPostgresCacheWriteSettlementUsesRatesAcceptedBeforePriceChange(t *testing.T) {
	f := setup(t, "10", nil)
	modelID := setupCacheWriteModel(t, f, "all")
	now, err := f.s.businessTime(f.db)
	if err != nil {
		t.Fatal(err)
	}
	f.s.now = func() time.Time { return now }
	price := catalog.PriceVersion{
		ID: uuid.NewString(), Scope: catalog.PriceScope{Kind: "retail", SellerID: f.operator}, ModelID: modelID,
		Layer: "regular", EffectiveAt: now.Add(-time.Minute), Published: true,
		Rule: catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{
			{Key: "input", Unit: "token", Per: "1", Rate: "0.001"},
			{Key: "cache", Unit: "token", Per: "1", Rate: "0.0005"},
			{Key: "cache_write", Unit: "token", Per: "1", Rate: "0.003"},
			{Key: "output", Unit: "token", Per: "1", Rate: "0.001"},
		}},
	}
	validate := func(ctx context.Context, tx *gorm.DB, v catalog.PriceVersion) error {
		_, err := f.coop.Coverage(ctx, tx, f.operator, v.EffectiveAt)
		return err
	}
	changes := catalog.ChangeController{Catalog: f.cat, Audience: f.org, ValidateCoverage: validate, Now: f.s.now}
	if _, err := changes.SchedulePrice(f.ctx, f.operator, price, "initial cache write rates"); err != nil {
		t.Fatal(err)
	}
	r := request(t, false)
	r.PublicModel = modelID
	old, created, err := f.s.Admit(f.ctx, f.key.Key, "before-price-change", r)
	if err != nil || !created || old.EstimateATG.Cmp(d("0.622")) != 0 {
		t.Fatalf("accepted request %+v, created %v, error %v", old, created, err)
	}
	price.ID, price.EffectiveAt = uuid.NewString(), now.Add(20*time.Second)
	price.Rule.Components[2].Rate = "0.01"
	if _, err = changes.SchedulePrice(f.ctx, f.operator, price, ""); err != nil {
		t.Fatal(err)
	}
	now = price.EffectiveAt
	latest, created, err := f.s.Admit(f.ctx, f.key.Key, "after-price-change", r)
	if err != nil || !created || latest.EstimateATG.Cmp(d("0.86")) != 0 {
		t.Fatalf("request after price change %+v, created %v, error %v", latest, created, err)
	}
	usage := modelruntime.Usage{Source: "provider_usage", Reliable: true, Measurements: []modelruntime.Measurement{
		{Component: "input", Unit: "token", Quantity: "20"},
		{Component: "cache", Unit: "token", Quantity: "5"},
		{Component: "cache_write", Unit: "token", Quantity: "9"},
		{Component: "output", Unit: "token", Quantity: "10"},
	}}
	actual, err := f.s.Settle(f.ctx, nil, old.ID, usage)
	if err != nil || actual.ActualATG.Cmp(d("0.0595")) != 0 || actual.ChargedATG.Cmp(actual.ActualATG) != 0 {
		t.Fatalf("settlement charged %s of %s, error %v", actual.ChargedATG, actual.ActualATG, err)
	}
	var stored Settlement
	if err = json.Unmarshal(actual.Settlement, &stored); err != nil || len(stored.Usage.Measurements) != 4 || stored.Usage.Measurements[2] != usage.Measurements[2] {
		t.Fatalf("stored usage %+v, error %v", stored.Usage, err)
	}
}

func TestPostgresCacheWriteFallbackReplaysEachAcceptedPriceBook(t *testing.T) {
	f := setup(t, "100", nil)
	modelID := setupCacheWriteModel(t, f, "all", "5m", "1h")
	ctx := f.ctx
	type party struct{ id, brand, owner, invite string }
	newParty := func(parent party, kind organization.OperatorKind) party {
		t.Helper()
		created, err := f.org.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: parent.owner,
			ParentOperatorID: parent.id, Kind: kind, Name: string(kind), BrandName: string(kind)})
		if err != nil {
			t.Fatal(err)
		}
		child := party{created.Operator.ID, created.Brand.ID, uuid.NewString(), created.InviteCode}
		email := string(kind) + "-cache-write@example.test"
		invitation, err := f.org.InviteStaff(ctx, nil, parent.owner, child.id, email, "owner")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.org.AcceptStaffInvitation(ctx, nil, invitation.Token, organization.VerifiedStaff{ID: child.owner, Email: email, EmailVerified: true}); err != nil {
			t.Fatal(err)
		}
		for _, feature := range []organization.BusinessFeature{organization.Registration, organization.ModelUsage} {
			status, err := f.org.GetBusinessStatus(ctx, nil, child.id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.org.SetBusinessStatus(ctx, nil, organization.SetBusinessStatusInput{ActorStaffID: child.owner, OperatorID: child.id,
				Feature: feature, Enabled: true, ExpectedVersion: status.Version, EvidenceReference: "test cache writes"}, ready{}); err != nil {
				t.Fatal(err)
			}
		}
		if err = f.cat.SetAuthorization(ctx, parent.id, child.id, modelID, true, 0); err != nil {
			t.Fatal(err)
		}
		if err = f.cat.SetListing(ctx, child.id, modelID, true, 0); err != nil {
			t.Fatal(err)
		}
		if _, err = f.coop.DeliverPurchase(ctx, nil, cooperation.PurchaseInput{BuyerID: child.id, SupplierID: parent.id,
			OrderID: uuid.NewString(), ReceiptReference: "verified:" + child.id, ActorID: child.owner, PaidMoney: d("100"), ExitTerms: []byte(`{}`), At: time.Now()}); err != nil {
			t.Fatal(err)
		}
		return child
	}
	oem := newParty(party{id: f.operator, owner: f.owner}, organization.OEM)
	channel := newParty(oem, organization.Channel)
	now := time.Now().UTC().Truncate(time.Microsecond)
	f.s.now = func() time.Time { return now }
	validate := func(ctx context.Context, tx *gorm.DB, v catalog.PriceVersion) error {
		_, err := f.coop.Coverage(ctx, tx, channel.id, v.EffectiveAt)
		return err
	}
	changes := catalog.ChangeController{Catalog: f.cat, Audience: f.org, ValidateCoverage: validate, Now: f.s.now}
	parts := func(input, read, output string, writes ...catalog.ComponentRate) []catalog.ComponentRate {
		return append([]catalog.ComponentRate{
			{Key: "input", Unit: "token", Per: "1", Rate: input},
			{Key: "cache", Unit: "token", Per: "1", Rate: read},
			{Key: "output", Unit: "token", Per: "1", Rate: output},
		}, writes...)
	}
	price := func(scope catalog.PriceScope, components []catalog.ComponentRate) catalog.PriceVersion {
		return catalog.PriceVersion{ID: uuid.NewString(), Scope: scope, ModelID: modelID, Layer: "regular", EffectiveAt: now.Add(-time.Minute),
			Published: true, Rule: catalog.PriceRule{Mode: "manual", Components: components}}
	}
	tier := func(book catalog.PriceVersion, threshold int64, rates map[string]string) catalog.PriceVersion {
		book.Rule.ContextTiers = []catalog.ContextPriceTier{{AboveInputTokens: threshold, Rates: rates}}
		return book
	}
	longRetail := catalog.ComponentRate{Key: "cache_write_1h", Unit: "token", Per: "1", Rate: "0.007"}
	retail := tier(price(catalog.PriceScope{Kind: "retail", SellerID: channel.id}, parts("0.003", "0.001", "0.002",
		catalog.ComponentRate{Key: "cache_write", Unit: "token", Per: "1", Rate: "0.008"}, longRetail)), 1000,
		map[string]string{"input": "0.004", "cache": "0.0015", "output": "0.004", "cache_write": "0.01"})
	for _, book := range []catalog.PriceVersion{
		tier(price(catalog.PriceScope{Kind: "supply", SellerID: f.operator, BuyerID: oem.id}, parts("0.001", "0.0005", "0.001")), 1100,
			map[string]string{"input": "0.0015", "output": "0.0015"}),
		tier(price(catalog.PriceScope{Kind: "supply", SellerID: oem.id, BuyerID: channel.id}, parts("0.002", "0.001", "0.001",
			catalog.ComponentRate{Key: "cache_write_5m", Unit: "token", Per: "1", Rate: "0.005"},
			catalog.ComponentRate{Key: "cache_write_1h", Unit: "token", Per: "1", Rate: "0.009"})), 1000,
			map[string]string{"input": "0.0025", "cache": "0.0012", "output": "0.002", "cache_write_5m": "0.006", "cache_write_1h": "0.012"}),
		retail,
	} {
		if _, err := changes.SchedulePrice(ctx, book.Scope.SellerID, book, "initial cache write rates"); err != nil {
			t.Fatal(err)
		}
	}
	intent, err := f.org.BeginRegistration(ctx, nil, organization.RegistrationIntentRequest{BrandID: channel.brand, InviteCode: channel.invite,
		Email: "cache-write-channel-customer@example.test", Password: "integration-strong-password"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.org.VerifyEmail(ctx, nil, intent.Intent.ID, intent.VerificationToken); err != nil {
		t.Fatal(err)
	}
	registration, err := f.org.CompleteRegistration(ctx, nil, organization.CompleteRegistrationInput{IntentID: intent.Intent.ID, VerificationToken: intent.VerificationToken})
	if err != nil || registration.Ownership.OperatorID != channel.id {
		t.Fatal("customer registration", registration.Ownership.OperatorID, err)
	}
	customer := registration.Customer.ID
	if _, err = f.l.IssueGrant(ctx, nil, ledger.GrantInput{OperatorID: channel.id, CustomerID: customer, OrderID: "cache-write-grant-order",
		BusinessKey: "cache-write-grant", ActorID: channel.owner, Reason: "test funded credits", EffectiveAt: now.Add(-time.Minute),
		Sources: []ledger.GrantSource{{Kind: "paid", Amount: d("100")}}, PaidMoney: d("100")}); err != nil {
		t.Fatal(err)
	}
	key, err := f.s.CreateKey(ctx, customer, "cache-write-key", KeyInput{Name: "cache write", Period: ledger.Month, Timezone: "UTC"})
	if err != nil {
		t.Fatal(err)
	}
	observed := modelruntime.Usage{Source: modelruntime.UsageSourceNormalized, Reliable: true, InputTokens: "1015", CacheWriteFallback: map[string]string{"input": "400"}, Measurements: []modelruntime.Measurement{
		{Component: "input", Unit: "token", Quantity: "10"}, {Component: "cache", Unit: "token", Quantity: "5"},
		{Component: "cache_write", Unit: "token", Quantity: "0"}, {Component: "cache_write_5m", Unit: "token", Quantity: "600"},
		{Component: "cache_write_1h", Unit: "token", Quantity: "0"}, {Component: "output", Unit: "token", Quantity: "10"},
	}}
	f.s.GrantObserver = &interruptedSettlementObserver{nextError: errInterruptedSettlement}
	f.s.Runtime = subscriptionTestRuntime(func(ctx context.Context, _ modelruntime.Attempt, _ modelruntime.Request, emit modelruntime.Emit) (modelruntime.Result, error) {
		if err := emit(ctx, modelruntime.Event{Data: []byte(`{"choices":[{"delta":{"content":"answer"}}]}`)}); err != nil {
			return modelruntime.Result{}, err
		}
		return modelruntime.Result{State: "completed", Usage: observed}, nil
	})
	raw := fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":%q}],"max_tokens":10,"stream":true}`, modelID, strings.Repeat("x", 600))
	input, err := modelruntime.DecodeProtocol("incoming", modelruntime.Chat, []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.Execute(ctx, key.Key, "cache-write-recovery", input, func(context.Context, modelruntime.Event) error { return nil }); !errors.Is(err, errInterruptedSettlement) {
		t.Fatal("expected settlement interruption", err)
	}
	var accepted Request
	if err = f.db.First(&accepted, requestByBusinessKey, key.Key.ID, SourceAPI, "cache-write-recovery").Error; err != nil || accepted.SettlementAttemptID == nil || accepted.EstimateATG.String() != "12.28" {
		t.Fatal("accepted request missing reservation or evidence", accepted.EstimateATG, accepted.SettlementAttemptID, err)
	}
	var holds []SupplyHold
	if err = json.Unmarshal(accepted.SupplyHolds, &holds); err != nil || len(holds) != 2 || holds[0].BuyerID != channel.id || holds[0].Maximum.String() != "14.708" || holds[1].BuyerID != oem.id || holds[1].Maximum.String() != "1.851" {
		t.Fatal("procurement reservations", holds, err)
	}

	retail.ID, retail.EffectiveAt = uuid.NewString(), now.Add(20*time.Second)
	retail.Rule.Components = parts("0.003", "0.001", "0.002", longRetail)
	retail.Rule.ContextTiers = nil
	if _, err = changes.SchedulePrice(ctx, channel.id, retail, ""); err != nil {
		t.Fatal(err)
	}
	now = accepted.UsageDeadline.Add(time.Second)
	settled, err := f.s.ReconcileSettlement(ctx, accepted.ID)
	if err != nil || settled.Status != "completed" || settled.ChargedATG.String() != "10.0875" {
		t.Fatal("retail recovery", settled.Status, settled.ChargedATG, err)
	}
	var result Settlement
	if err := json.Unmarshal(settled.Settlement, &result); err != nil || result.Usage.InputTokens != "1015" || result.Usage.CacheWriteFallback["input"] != "400" || len(result.Procurement) != 2 {
		t.Fatal("settlement evidence", result, err)
	}
	if result.Procurement[0].BuyerID != channel.id || result.Procurement[0].Deducted.String() != "8.451" || result.Procurement[1].BuyerID != oem.id || result.Procurement[1].Deducted.String() != "1.0225" {
		t.Fatal("procurement recoveries", result.Procurement)
	}
	again, err := f.s.ReconcileSettlement(ctx, accepted.ID)
	if err != nil || again.ChargedATG.Cmp(settled.ChargedATG) != 0 {
		t.Fatal("settlement replay", again.ChargedATG, err)
	}

	observed.InputTokens = ""
	unverified, err := f.s.Execute(ctx, key.Key, "cache-write-unverified-context", input, func(context.Context, modelruntime.Event) error { return nil })
	if err != nil || unverified.Request.Status != "awaiting_usage" || unverified.Request.SettlementAttemptID != nil {
		t.Fatal("unverified context must keep the request awaiting usage", unverified.Request.Status, unverified.Request.SettlementAttemptID, err)
	}
	now = unverified.Request.UsageDeadline.Add(time.Second)
	released, err := f.s.ResolveTimeout(ctx, unverified.Request.ID)
	if err != nil || released.Status != "free" || released.Reason != "usage_unverified_before_deadline" || !released.ChargedATG.IsZero() {
		t.Fatal("unverified context must release reservations at deadline", released.Status, released.Reason, released.ChargedATG, err)
	}
}
