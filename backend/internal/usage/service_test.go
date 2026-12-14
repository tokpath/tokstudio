package usage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
	"github.com/tokpath/tokstudio/backend/internal/platform/objectstore"
	"gorm.io/gorm"
)

func d(s string) ledger.Decimal { return ledger.MustDecimal(s) }

type ready struct{}

func (ready) Check(context.Context, *gorm.DB, organization.Operator, organization.BusinessFeature) ([]organization.Requirement, error) {
	return []organization.Requirement{{Code: "isolated_test_fixture", Ready: true}}, nil
}

type fixture struct {
	ctx                              context.Context
	s                                *Service
	db                               *gorm.DB
	org                              *organization.Service
	l                                *ledger.Service
	cat                              catalog.CommerceCatalog
	customer, operator, brand, owner string
	key                              KeySecret
}

func setup(t *testing.T, credits string, limit *ledger.Decimal, capabilityOverride ...modelruntime.Capability) fixture {
	t.Helper()
	return setupWithMonetaryRatio(t, credits, limit, "1", capabilityOverride...)
}

func setupWithMonetaryRatio(t *testing.T, credits string, limit *ledger.Decimal, ratio string, capabilityOverride ...modelruntime.Capability) fixture {
	t.Helper()
	db := dbtest.New(t)
	apply := func(_ string, f fs.FS) {
		entries, e := fs.ReadDir(f, ".")
		if e != nil {
			t.Fatal(e)
		}
		for _, entry := range entries {
			b, e := fs.ReadFile(f, entry.Name())
			if e != nil {
				t.Fatal(e)
			}
			if e = db.Exec(string(b)).Error; e != nil {
				t.Fatal(e)
			}
		}
	}
	apply(organization.Migrations())
	apply(ledger.Migrations())
	if e := db.Exec("UPDATE ledger_monetary_settings SET atg_per_unit=?,effective_at=clock_timestamp()-interval '1 minute' WHERE id='platform'", ratio).Error; e != nil {
		t.Fatal(e)
	}
	apply(commerce.Migrations())
	apply(cooperation.Migrations())
	if e := db.Exec(catalog.CommerceSchema()).Error; e != nil {
		t.Fatal(e)
	}
	apply(Migrations())
	ctx := context.Background()
	org := organization.New(db)
	l := ledger.New(db)
	owner := uuid.NewString()
	p, e := org.BootstrapPlatform(ctx, nil, organization.BootstrapInput{BrandName: "Official", OperatorName: "Platform", OwnerStaffID: owner})
	if e != nil {
		t.Fatal(e)
	}
	for _, feature := range []organization.BusinessFeature{organization.Registration, organization.ModelUsage} {
		st, e := org.GetBusinessStatus(ctx, nil, p.Operator.ID)
		if e != nil {
			t.Fatal(e)
		}
		_, e = org.SetBusinessStatus(ctx, nil, organization.SetBusinessStatusInput{ActorStaffID: owner, OperatorID: p.Operator.ID, Feature: feature, Enabled: true, ExpectedVersion: st.Version, EvidenceReference: "isolated test dependencies"}, ready{})
		if e != nil {
			t.Fatal(e)
		}
	}
	intent, e := org.BeginRegistration(ctx, nil, organization.RegistrationIntentRequest{BrandID: p.Brand.ID, Email: "customer@example.test", Password: "test-only-long-password"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = org.VerifyEmail(ctx, nil, intent.Intent.ID, intent.VerificationToken); e != nil {
		t.Fatal(e)
	}
	registered, e := org.CompleteRegistration(ctx, nil, organization.CompleteRegistrationInput{IntentID: intent.Intent.ID, VerificationToken: intent.VerificationToken})
	if e != nil {
		t.Fatal(e)
	}
	cat := catalog.CommerceCatalog{DB: db, PlatformOperatorID: p.Operator.ID, Operators: cooperation.CatalogDirectory{Organization: org}, EncryptionKey: "integration-only-encryption-key"}
	capability := modelruntime.Capability{Operation: modelruntime.Chat, BillableBounds: map[string]string{"input": "1000", "output": "1000"}, UsageRules: []modelruntime.UsageRule{{Component: "input", Unit: "token", Path: "/prompt_tokens"}, {Component: "output", Unit: "token", Path: "/completion_tokens"}}}
	if len(capabilityOverride) > 0 {
		capability = capabilityOverride[0]
	}
	streamed := capability
	streamed.Streaming = true
	model := catalog.PublicModel{ID: "public-model", Identity: "vendor/test@1", Capabilities: []modelruntime.Capability{capability, streamed}}
	if capability.Operation == modelruntime.Video {
		model.Capabilities = []modelruntime.Capability{capability}
	}
	if e = cat.SavePublicModel(ctx, p.Operator.ID, model, 0); e != nil {
		t.Fatal(e)
	}
	if _, e = cat.SaveCredential(ctx, p.Operator.ID, "credential", "provider", "integration test key", "integration-test-secret", true, 0); e != nil {
		t.Fatal(e)
	}
	base := strings.TrimRight(os.Getenv("TOKENHUB_MODEL_MOCK_URL"), "/")
	upstream := catalog.UpstreamModel{ID: "upstream", PublicModelID: model.ID, Identity: model.Identity, ProviderID: "provider", Provider: "openai", Model: "test-chat", CredentialID: "credential", Endpoints: map[modelruntime.Operation]string{modelruntime.Chat: base + "/v1/chat/completions"}, Capabilities: model.Capabilities, Enabled: true, Healthy: true}
	if capability.Operation == modelruntime.Video {
		upstream.Model = "test-video"
		upstream.Endpoints = map[modelruntime.Operation]string{modelruntime.Video: base + "/v1/videos", modelruntime.VideoRetrieve: base + "/v1/videos/{task_id}", modelruntime.VideoDownload: base + "/v1/videos/{task_id}/content"}
	} else if capability.Operation.IsImage() {
		path := "/v1/images/generations"
		if capability.Operation == modelruntime.ImageEdit {
			path = "/v1/images/edits"
		}
		upstream.Endpoints = map[modelruntime.Operation]string{capability.Operation: base + path}
	}
	if e = cat.SaveUpstream(ctx, p.Operator.ID, upstream, 0); e != nil {
		t.Fatal(e)
	}
	model.Enabled = true
	if e = cat.SavePublicModel(ctx, p.Operator.ID, model, 1); e != nil {
		t.Fatal(e)
	}
	if e = cat.SetListing(ctx, p.Operator.ID, model.ID, true, 0); e != nil {
		t.Fatal(e)
	}
	for _, scope := range []catalog.PriceScope{{Kind: "retail", SellerID: p.Operator.ID}} {
		price := catalog.PriceVersion{ID: uuid.NewString(), Scope: scope, ModelID: model.ID, Layer: "regular", EffectiveAt: time.Now().Add(-time.Hour), Published: true, NoticeID: "fixture-published-terms", Rule: catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{{Key: "input", Unit: "token", Per: "1", Rate: "0.001"}, {Key: "output", Unit: "token", Per: "1", Rate: "0.001"}, catalog.ComponentRate{Key: "cache", Unit: "token", Per: "1", Rate: "0.001"}}}}
		if capability.Operation == modelruntime.Video {
			price.Rule.Components = []catalog.ComponentRate{{Key: "output_video_seconds", Unit: "second", Per: "1", Rate: "0.01"}}
		} else if capability.Operation.IsImage() {
			price.Rule.Components = []catalog.ComponentRate{{Key: "output_image_images", Unit: "image", Per: "1", Rate: "0.25"}}
		}
		if e = cat.PublishPrice(ctx, p.Operator.ID, price); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = l.IssueCredit(ctx, nil, ledger.CreditInput{OperatorID: p.Operator.ID, CustomerID: registered.Customer.ID, ActorID: owner, BusinessKey: "fixture-grant", Reason: "test funded credits", SourceID: "fixture-order", Kind: "paid", Amount: d(credits)}); e != nil {
		t.Fatal(e)
	}
	s := New(db, Dependencies{Ledger: l, Organization: org, Catalog: cat, EncryptionKey: cat.EncryptionKey, UsageTimeout: time.Minute})
	if endpoint := os.Getenv("TOKENHUB_TEST_S3_ENDPOINT"); endpoint != "" {
		store, e := objectstore.New(ctx, objectstore.Settings{Endpoint: endpoint, Region: "us-east-1", Bucket: os.Getenv("TOKENHUB_TEST_S3_BUCKET"), AccessKey: os.Getenv("TOKENHUB_TEST_S3_ACCESS_KEY"), SecretKey: os.Getenv("TOKENHUB_TEST_S3_SECRET_KEY"), ForcePathStyle: true})
		if e != nil {
			t.Fatal(e)
		}
		if e = store.Ready(ctx); e != nil {
			t.Fatal(e)
		}
		s.ResultStore = store
	}
	key, e := s.CreateKey(ctx, registered.Customer.ID, "key-creation", KeyInput{Name: "Test key", Period: ledger.Month, Timezone: "UTC", BudgetLimit: limit})
	if e != nil {
		t.Fatal(e)
	}
	if revealed, err := s.OpenKeySecret(key.Key); err != nil || revealed != key.Secret {
		t.Fatal(revealed, key.Secret, err)
	}
	return fixture{ctx, s, db, org, l, cat, registered.Customer.ID, p.Operator.ID, p.Brand.ID, owner, key}
}
func request(t *testing.T, stream bool) modelruntime.Request {
	t.Helper()
	// 520 output tokens prices this fixture between 0.5 and 0.6 ATG. One credit
	// can hold only one such request, and the 0.6 budget still accepts it.
	body := `{"model":"public-model","messages":[{"role":"user","content":"hello"}],"max_tokens":520}`
	if stream {
		body = `{"model":"public-model","messages":[{"role":"user","content":"hello"}],"max_tokens":520,"stream":true}`
	}
	r, e := modelruntime.DecodeProtocol("incoming", modelruntime.Chat, []byte(body))
	if e != nil {
		t.Fatal(e)
	}
	return r
}
func measured(input, output string) modelruntime.Usage {
	return modelruntime.Usage{Source: "provider_usage", Reliable: true, Measurements: []modelruntime.Measurement{{Component: "input", Unit: "token", Quantity: input}, {Component: "output", Unit: "token", Quantity: output}, {Component: "cache", Unit: "token", Quantity: "0"}}}
}
func TestFixtureRequestReservationSplitsOneCreditOnce(t *testing.T) {
	q := quote(catalog.ComponentRate{Key: "input", Unit: "token", Per: "1", Rate: "0.001"}, catalog.ComponentRate{Key: "output", Unit: "token", Per: "1", Rate: "0.001"}, catalog.ComponentRate{Key: "cache", Unit: "token", Per: "1", Rate: "0.001"})
	est, err := Estimate(q, request(t, false))
	if err != nil {
		t.Fatal(err)
	}
	if est.Cmp(d("0.5")) <= 0 || est.Cmp(d("0.6")) > 0 {
		t.Fatalf("fixture reservation %s must be above 0.5 ATG and at most 0.6 ATG", est)
	}
}

func TestPostgresArchivedModelPreservesAcceptedRequestAndBill(t *testing.T) {
	f := setup(t, "2", nil)
	input := request(t, false)
	accepted, created, err := f.s.Admit(f.ctx, f.key.Key, "original", input)
	if err != nil || !created {
		t.Fatal("original request was not admitted", err)
	}
	archived, err := f.cat.ArchivePublicModel(f.ctx, f.operator, accepted.ModelID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.Admit(f.ctx, f.key.Key, "after-archive", input); !errors.Is(err, catalog.ErrModelNotVisible) {
		t.Fatal("unexpected admission result for archived model", err)
	}
	if replay, created, err := f.s.Admit(f.ctx, f.key.Key, "original", input); err != nil || created || replay.ID != accepted.ID {
		t.Fatal("original request could not be retrieved", replay.ID, created, err)
	}
	if err := f.cat.ClaimRoute(f.ctx, "upstream", uuid.NewString(), accepted.ID, accepted.UsageDeadline); err != nil {
		t.Fatal("archiving the model invalidated its accepted dispatch", err)
	}
	settled, err := f.s.Settle(f.ctx, nil, accepted.ID, measured("100", "200"))
	if err != nil || settled.ChargedATG.String() != "0.3" {
		t.Fatal("accepted request did not settle at its original price", settled.ChargedATG, err)
	}
	if restored, err := f.cat.RestorePublicModel(f.ctx, f.operator, accepted.ModelID, archived.ArchiveVersion); err != nil || restored.ID != accepted.ModelID || restored.Enabled {
		t.Fatal("restore must return the disabled original", restored, err)
	}
	billed, err := f.s.GetRequest(f.ctx, f.customer, accepted.ID)
	if err != nil || billed.ModelID != accepted.ModelID || billed.CallName() != input.PublicModel || billed.ChargedATG.Cmp(settled.ChargedATG) != 0 {
		t.Fatal("the original customer bill could not be read after restore", billed, err)
	}
}

func TestPostgresActualOverageNoCustomerDebtAndKeyResetPreservesBudget(t *testing.T) {
	limit := d("0.6")
	f := setup(t, "0.7", &limit)
	r, created, e := f.s.Admit(f.ctx, f.key.Key, "request", request(t, false))
	if e != nil || !created {
		t.Fatalf("admit: %v", e)
	}
	reset, e := f.s.ResetKey(f.ctx, f.customer, f.key.Key.ID, "reset", 1)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = f.s.AuthenticateKey(f.ctx, f.brand, f.key.Secret); !errors.Is(e, ErrKey) {
		t.Fatalf("old secret remained valid: %v", e)
	}
	if revealed, err := f.s.OpenKeySecret(reset.Key); err != nil || revealed != reset.Secret {
		t.Fatal(revealed, reset.Secret, err)
	}
	settled, e := f.s.Settle(f.ctx, nil, r.ID, measured("400", "400"))
	if e != nil {
		t.Fatal(e)
	}
	if settled.ActualATG.String() != "0.8" || settled.ChargedATG.String() != "0.7" || settled.MerchantShortfall.String() != "0.1" || settled.BudgetOverage.String() != "0.2" {
		t.Fatalf("settlement %+v", settled)
	}
	b, e := f.s.KeyBudget(f.ctx, nil, reset.Key, time.Time{})
	if e != nil || b.SpentATG.String() != "0.8" || !b.HeldATG.IsZero() {
		t.Fatalf("reset erased budget: %+v %v", b, e)
	}
	again, e := f.s.Settle(f.ctx, nil, r.ID, measured("400", "400"))
	if e != nil || again.ChargedATG.Cmp(settled.ChargedATG) != 0 {
		t.Fatal("settlement not idempotent", e)
	}
}
func TestPostgresConcurrentSharedPoolAndUnknownUsageFinality(t *testing.T) {
	f := setup(t, "1", nil)
	second, e := f.s.CreateKey(f.ctx, f.customer, "second", KeyInput{Name: "Second", Period: ledger.Lifetime, Timezone: "UTC"})
	if e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	var admitted atomic.Int64
	ids := make(chan string, 10)
	errs := make(chan error, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			key := f.key.Key
			if i%2 == 0 {
				key = second.Key
			}
			r, _, e := f.s.Admit(f.ctx, key, uuid.NewString(), request(t, false))
			if e == nil {
				admitted.Add(1)
				ids <- r.ID
			} else if !errors.Is(e, ledger.ErrInsufficient) {
				errs <- e
			}
		}(i)
	}
	wg.Wait()
	close(ids)
	close(errs)
	for e := range errs {
		t.Fatal(e)
	}
	if admitted.Load() != 1 {
		t.Fatalf("shared pool spent twice: %d", admitted.Load())
	}
	id := <-ids
	f.s.now = func() time.Time { return time.Now().Add(2 * time.Minute) }
	expired, e := f.s.ResolveTimeout(f.ctx, id)
	if e != nil || expired.Status != "free" {
		t.Fatalf("timeout %+v %v", expired, e)
	}
	late, e := f.s.Settle(f.ctx, nil, id, measured("100", "100"))
	if e != nil || !late.ChargedATG.IsZero() {
		t.Fatalf("late usage charged: %+v %v", late, e)
	}

	a, e := f.l.AccountInTransaction(f.ctx, nil, f.ordinaryAccount(t).ID)
	if e != nil || a.Available().String() != "1" {
		t.Fatalf("released balance %+v %v", a, e)
	}
}
func TestExternalModelToLedgerHTTPIdempotencyAndMissingUsage(t *testing.T) {
	base := strings.TrimRight(os.Getenv("TOKENHUB_MODEL_MOCK_URL"), "/")
	if base == "" {
		t.Skip("TOKENHUB_MODEL_MOCK_URL required")
	}
	origin, e := url.Parse(base)
	if e != nil || origin.Hostname() != "127.0.0.1" {
		t.Fatal("explicit test loopback required")
	}
	f := setup(t, "100", nil)
	if f.s.ResultStore == nil {
		t.Fatal("HTTP replay integration requires TOKENHUB_TEST_S3_ENDPOINT and private bucket credentials")
	}
	runtime, e := modelruntime.NewBifrost(f.ctx, modelruntime.BifrostConfig{Providers: []string{"openai"}, AllowTestLoopback: true, Credentials: f.cat, EndpointGuard: func(_ context.Context, target string) error {
		u, e := url.Parse(target)
		if e != nil || u.Host != origin.Host {
			return modelruntime.ErrInvalidRequest
		}
		return nil
	}})
	if e != nil {
		t.Fatal(e)
	}
	defer runtime.Close()
	f.s.Runtime = runtime
	first, e := f.s.Execute(f.ctx, f.key.Key, "real-http", request(t, false), nil)
	if e != nil {
		t.Fatal(e)
	}
	if first.Request.Status != "completed" || first.Request.ChargedATG.String() != "0.017" {
		t.Fatalf("HTTP cost %+v", first.Request)
	}
	repeat, e := f.s.Execute(f.ctx, f.key.Key, "real-http", request(t, false), nil)
	if e != nil || !repeat.Replay {
		t.Fatalf("repeat %+v %v", repeat, e)
	}
	var attempts int64
	if e = f.db.Model(&AttemptRecord{}).Where("request_id=?", first.Request.ID).Count(&attempts).Error; e != nil || attempts != 1 {
		t.Fatalf("duplicate provider call %d %v", attempts, e)
	}
	var row struct{ Definition []byte }
	if e = f.db.Table("tokenhub_upstreams").Select("definition").Where("id='upstream'").Take(&row).Error; e != nil {
		t.Fatal(e)
	}
	var u catalog.UpstreamModel
	if e = json.Unmarshal(row.Definition, &u); e != nil {
		t.Fatal(e)
	}
	u.Model = "test-chat-usage-missing"
	if e = f.cat.SaveUpstream(f.ctx, f.operator, u, 1); e != nil {
		t.Fatal(e)
	}
	missing, e := f.s.Execute(f.ctx, f.key.Key, "missing-usage", request(t, false), nil)
	if e != nil || missing.Request.Status != "completed" || missing.Request.Reason != "estimated_usage" || missing.Request.ChargedATG.Sign() <= 0 {
		t.Fatalf("missing usage was not estimated on returned text: %s %s %v", missing.Request.Status, missing.Request.Reason, e)
	}
	budget, err := f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Time{})
	if err != nil || !budget.HeldATG.IsZero() {
		t.Fatal(budget, err)
	}

}

type unavailableInputRuntime struct{}

func (unavailableInputRuntime) Execute(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error) {
	return modelruntime.Result{State: "not_dispatched", ErrorCode: "input_quantity_unavailable"}, modelruntime.ErrUsageUnknown
}
func TestUnmeasurableInputReleasesAllHoldsWithoutBreakingSupplierCircuit(t *testing.T) {
	f := setup(t, "100", nil)
	f.s.Runtime = unavailableInputRuntime{}
	ex, e := f.s.Execute(f.ctx, f.key.Key, "unmeasurable-input", request(t, false), nil)
	if !errors.Is(e, modelruntime.ErrUsageUnknown) || ex.Request.Status != "failed" || !ex.Request.ChargedATG.IsZero() {
		t.Fatal(ex.Request, e)
	}

	account, e := f.l.AccountInTransaction(f.ctx, nil, f.ordinaryAccount(t).ID)
	if e != nil || account.Balance.String() != "100" || !account.Held.IsZero() {
		t.Fatal(account, e)
	}
	var attempt AttemptRecord
	if e = f.db.Where("request_id=?", ex.Request.ID).Take(&attempt).Error; e != nil || attempt.State != "not_dispatched" {
		t.Fatal(attempt, e)
	}
	health, _, e := f.cat.RouteHealth(f.ctx, "public")
	if e != nil {
		t.Fatal(e)
	}
	for _, route := range health {
		if route.Circuit == "open" || route.Failures != 0 || route.UnknownUsage != 0 {
			t.Fatal("local media validation affected supplier health", route)
		}
	}
}

func TestPostgresKeyBudgetFollowsCurrentTimezoneAndOriginalUsage(t *testing.T) {
	f := setup(t, "0.01", nil)
	key := f.key.Key
	accepted := time.Date(2026, 6, 30, 18, 30, 0, 0, time.UTC)
	// July starts at 18:30 UTC in Kolkata and 18:15 UTC in Kathmandu.
	// These fixture requests deliberately share one UTC hour across both edges.
	for i, sample := range []struct {
		minutes                             int
		status, actual, corrected, estimate string
	}{
		{-16, "completed", "9", "1", "10"},
		{-10, "completed", "5", "2", "10"},
		{0, "accepted", "0", "0", "4"},
		{10, "completed", "8", "3", "10"},
	} {
		at := accepted.Add(time.Duration(sample.minutes) * time.Minute)
		row := Request{ID: uuid.NewString(), CustomerID: key.CustomerID, OperatorID: f.operator, BrandID: key.BrandID, OwnershipVersion: 1, KeyID: key.ID, BusinessKey: fmt.Sprintf("timezone-edge-%d", i), Fingerprint: "budget-fixture", ModelID: "test", Operation: modelruntime.Chat, Status: sample.status, AcceptedAt: at, UsageDeadline: at.Add(time.Hour), WindowStart: at, EstimateATG: d(sample.estimate), ActualATG: d(sample.actual), CorrectedATG: d(sample.corrected), PriceSnapshot: []byte("{}"), Candidates: []byte("[]")}
		if err := f.db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	key.CreatedAt = accepted.AddDate(-1, 0, 0)
	queryAt := accepted.Add(time.Hour)
	for _, sample := range []struct {
		period            ledger.Period
		zone, spent, held string
	}{
		{ledger.Month, "Asia/Kolkata", "5", "4"},
		{ledger.Month, "Asia/Kathmandu", "8", "4"},
		{ledger.Lifetime, "UTC", "16", "4"},
	} {
		key.Period, key.Timezone = sample.period, sample.zone
		totals, err := f.s.KeyBudget(f.ctx, nil, key, queryAt)
		if err != nil || totals.SpentATG.String() != sample.spent || totals.HeldATG.String() != sample.held {
			t.Fatal(sample, totals, err)
		}
	}
	if err := f.db.Model(&Request{}).Where("key_id=? AND business_key=?", key.ID, "timezone-edge-2").Updates(map[string]any{"status": "free"}).Error; err != nil {
		t.Fatal(err)
	}
	total, err := f.s.KeyBudget(f.ctx, nil, key, queryAt)
	if err != nil || !total.HeldATG.IsZero() || total.SpentATG.String() != "16" {
		t.Fatal(total, err)
	}
}
func (f fixture) ordinaryAccount(t *testing.T) ledger.Account {
	t.Helper()
	a, err := f.l.FindAccount(f.ctx, nil, f.operator, f.customer, ledger.OrdinaryATGAccountPurpose)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// One short message adds 34 estimated input tokens. At .001 ATG per
// token the 4,966 requested output tokens bring the reservation to exactly 5.
func TestPostgresFiveATGReservationAndFinalKeyBudget(t *testing.T) {
	for _, tc := range []struct {
		name, opening, limit, charge, left, gap string
		failure                                 bool
	}{
		{"key-boundary", "20", "5", "8", "12", "0", false},
		{"wallet-boundary", "6", "20", "6", "0", "2", false},
		{"upstream-refused", "20", "5", "0", "20", "0", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limit := d(tc.limit)
			f := setup(t, tc.opening, &limit)
			input, e := modelruntime.DecodeProtocol("incoming", modelruntime.Chat, []byte(`{"model":"public-model","messages":[{"role":"user","content":"hello"}],"max_tokens":4966}`))
			if e != nil {
				t.Fatal(e)
			}
			stock, e := f.l.Stock(f.ctx, nil, f.operator)
			if e != nil {
				t.Fatal(e)
			}
			type attempt struct {
				req Request
				err error
			}
			const n = 8
			responses := make(chan attempt, n)
			for range n {
				go func() {
					r, _, err := f.s.Admit(f.ctx, f.key.Key, uuid.NewString(), input)
					responses <- attempt{r, err}
				}()
			}
			var winner Request
			denied := ErrBudget
			if tc.name == "wallet-boundary" {
				denied = ledger.ErrInsufficient
			}
			for range n {
				a := <-responses
				if a.err != nil {
					if !errors.Is(a.err, denied) {
						t.Fatal("denied by wrong boundary", a.err)
					}
					continue
				}
				if winner.ID != "" {
					t.Fatal("duplicate hold")
				}
				winner = a.req
			}
			if winner.ID == "" || winner.EstimateATG.String() != "5" || f.ordinaryAccount(t).Held.String() != "5" {
				t.Fatal("reservation", winner.EstimateATG)
			}
			b, e := f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Time{})
			if e != nil || b.HeldATG.String() != "5" {
				t.Fatal("key held", b.HeldATG, e)
			}
			var final Request
			if tc.failure {
				f.s.Runtime = testRuntimeFunc(func(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error) {
					return modelruntime.Result{State: "failed", ProviderStatus: 502, ProviderError: true}, &modelruntime.UpstreamFailure{Status: 502}
				})
				out, err := f.s.executeAdmitted(f.ctx, winner, input, nil, false)
				if err == nil || out.Request.Status != "failed" {
					t.Fatal("expected terminal failure", out.Request.Status, err)
				}
				final = out.Request
			} else {
				for range 2 {
					final, e = f.s.Settle(f.ctx, nil, winner.ID, measured("4000", "4000"))
					if e != nil {
						t.Fatal(e)
					}
				}
			}
			remaining := f.ordinaryAccount(t)
			b, e = f.s.KeyBudget(f.ctx, nil, f.key.Key, time.Time{})
			if e != nil || !b.HeldATG.IsZero() || b.SpentATG.Cmp(final.ActualATG) != 0 || !remaining.Held.IsZero() || remaining.Balance.String() != tc.left || final.ChargedATG.String() != tc.charge || final.MerchantShortfall.String() != tc.gap {
				t.Fatal(e, b, remaining.Balance, remaining.Held, final.ActualATG, final.ChargedATG, final.MerchantShortfall)
			}
			after, e := f.l.Stock(f.ctx, nil, f.operator)
			if e != nil || after.Balance.Cmp(stock.Balance) != 0 || after.Held.Cmp(stock.Held) != 0 {
				t.Fatal("inventory changed at consumption", e)
			}
			t.Logf("parallel=%d admitted=1 wallet=%s budget=%s reserved=5 actual=%s charged=%s shortfall=%s available=%s held=0 keyHeld=0 stockDelta=0", n, tc.opening, tc.limit, final.ActualATG, final.ChargedATG, final.MerchantShortfall, remaining.Available())
		})
	}
}
