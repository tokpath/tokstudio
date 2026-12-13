package portal

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/config"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
	"github.com/tokpath/tokstudio/backend/internal/platform/mail"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

type mailbox struct {
	mu       sync.Mutex
	messages []mail.Message
}

func (m *mailbox) Send(_ context.Context, v mail.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.messages = append(m.messages, v)
	return nil
}

type testApp struct {
	a      *Application
	server *httptest.Server
	client *http.Client
	box    *mailbox
	csrf   string
}

func setupPortal(t *testing.T) *testApp {
	return setupPortalMonetary(t, true)
}
func setupPortalMonetary(t *testing.T, active bool) *testApp {
	t.Helper()
	redisURL := os.Getenv("TOKENHUB_TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("TOKENHUB_TEST_REDIS_URL required for the portal's temporary operations")
	}
	gin.SetMode(gin.TestMode)
	gdb := dbtest.New(t)
	if e := db.Apply(gdb, AllMigrations()); e != nil {
		t.Fatal(e)
	}
	cfg := Config{Config: &config.Config{Env: "development", PublicBaseURL: "http://127.0.0.1", WebOrigin: "http://127.0.0.1", EncryptionKey: strings.Repeat("k", 32)}, OfficialHost: "127.0.0.1", AppKey: strings.Repeat("k", 32), BootstrapEmail: "owner@example.test", BootstrapPassword: "owner-password-test", BootstrapName: "Owner", BrandName: "Test Brand", OperatorName: "Test Operator", LegalName: "Test Legal", TestLoopback: true}
	cfg.RedisURL = redisURL
	cfg.S3Endpoint = os.Getenv("TOKENHUB_TEST_S3_ENDPOINT")
	cfg.S3Region = os.Getenv("TOKENHUB_TEST_S3_REGION")
	cfg.S3Bucket = os.Getenv("TOKENHUB_TEST_S3_BUCKET")
	cfg.S3AccessKey = os.Getenv("TOKENHUB_TEST_S3_ACCESS_KEY")
	cfg.S3SecretKey = os.Getenv("TOKENHUB_TEST_S3_SECRET_KEY")
	cfg.S3ForcePathStyle = true
	if _, e := Bootstrap(context.Background(), cfg, gdb); e != nil {
		t.Fatal(e)
	}
	if active {
		if e := gdb.Exec("UPDATE ledger_monetary_settings SET effective_at=clock_timestamp()-interval '1 minute',configured_by='synthetic fixture' WHERE id='platform'").Error; e != nil {
			t.Fatal(e)
		}
	}
	a, e := New(context.Background(), cfg, gdb)
	if e != nil {
		t.Fatal(e)
	}
	box := &mailbox{}
	a.Mail.SetSender(box)
	s := httptest.NewUnstartedServer(a.Router())
	if os.Getenv("TOKENHUB_MOCK_CALLBACK_HOST") != "" {
		listener, e := net.Listen("tcp", "0.0.0.0:0")
		if e != nil {
			t.Fatal(e)
		}
		s.Listener.Close()
		s.Listener = listener
	}
	s.Start()
	if os.Getenv("TOKENHUB_MOCK_CALLBACK_HOST") != "" {
		_, port, _ := net.SplitHostPort(s.Listener.Addr().String())
		s.URL = "http://127.0.0.1:" + port
	}
	t.Cleanup(func() { s.Close(); a.Close() })
	jar, _ := cookiejar.New(nil)
	return &testApp{a: a, server: s, client: &http.Client{Jar: jar}, box: box}
}
func (f *testApp) call(t *testing.T, method, path string, input any, key string) (int, map[string]any, http.Header) {
	t.Helper()
	return f.callOnHost(t, "", method, path, input, key)
}

func (f *testApp) callOnHost(t *testing.T, host, method, path string, input any, key string) (int, map[string]any, http.Header) {
	t.Helper()
	var body io.Reader
	if input != nil {
		b, _ := json.Marshal(input)
		body = bytes.NewReader(b)
	}
	req, e := http.NewRequest(method, f.server.URL+path, body)
	if e != nil {
		t.Fatal(e)
	}
	req.Header.Set("Content-Type", "application/json")
	origin := f.server.URL
	if host != "" {
		req.Host = host
		origin = "http://" + host
	}
	if method != "GET" {
		if key == "" {
			key = uuid.NewString()
		}
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("X-CSRF-Token", f.csrf)
		req.Header.Set("Origin", origin)
	}
	resp, e := f.client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if json.Unmarshal(raw, &out) != nil {
		t.Fatalf("non JSON %d %s", resp.StatusCode, raw)
	}
	return resp.StatusCode, out, resp.Header
}
func mustOK(t *testing.T, status int, out any) {
	t.Helper()
	if status != 200 {
		t.Fatalf("status %d: %#v", status, out)
	}
}
func (f *testApp) login(t *testing.T, kind, email, password string) {
	t.Helper()
	status, out, h := f.call(t, "POST", "/v1/auth/login", map[string]any{"kind": kind, "email": email, "password": password}, "")
	mustOK(t, status, out)
	f.csrf = out["csrf_token"].(string)
	cookie := h.Get("Set-Cookie")
	if !strings.Contains(cookie, "HttpOnly") || !strings.Contains(cookie, "SameSite=Lax") {
		t.Fatal("unsafe session cookie", cookie)
	}
}
func (f *testApp) openRegistration(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	_, e := f.a.Incentives.SetPolicy(ctx, nil, f.a.Installation.OwnerStaffID, f.a.Installation.OperatorID, incentives.PolicyInput{ThresholdATG: ledger.MustDecimal("1"), DirectRate: ledger.MustDecimal("0.1"), IndirectRate: ledger.MustDecimal("0.02")})
	if e != nil {
		t.Fatal(e)
	}
	st, e := f.a.Organization.GetBusinessStatus(ctx, nil, f.a.Installation.OperatorID)
	if e != nil {
		t.Fatal(e)
	}
	_, e = f.a.Organization.SetBusinessStatus(ctx, nil, organization.SetBusinessStatusInput{ActorStaffID: f.a.Installation.OwnerStaffID, OperatorID: f.a.Installation.OperatorID, Feature: organization.Registration, Enabled: true, ExpectedVersion: st.Version, EvidenceReference: "test policy and mail ready"}, f.a)
	if e != nil {
		t.Fatal(e)
	}
}
func (f *testApp) registered(t *testing.T, email string) {
	t.Helper()
	status, out, _ := f.call(t, "POST", "/v1/auth/registrations", map[string]any{"email": email, "password": "customer-password-test", "display_name": "Customer"}, "")
	mustOK(t, status, out)
	id := out["registration_id"].(string)
	if e := f.a.RunMailJobs(context.Background(), "mail-test", 1); e != nil {
		t.Fatal(e)
	}
	f.box.mu.Lock()
	message := f.box.messages[len(f.box.messages)-1]
	f.box.mu.Unlock()
	status, out, _ = f.call(t, "POST", "/v1/auth/verify", map[string]string{"registration_id": id, "code": mailVerificationCode(t, message)}, "")
	mustOK(t, status, out)
}

func mailVerificationCode(t *testing.T, message mail.Message) string {
	t.Helper()
	for _, line := range strings.Split(message.Text, "\n") {
		if validVerificationCode(line) {
			return line
		}
	}
	t.Fatal("missing code in verification email")
	return ""
}
func TestPostgresBrowserIdentityCSRFAndScope(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	status, out, _ := f.call(t, "GET", "/v1/operators/"+f.a.Installation.OperatorID+"/atg/supplies", nil, "")
	mustOK(t, status, out)
	// CSRF must be verified before the action handler executes.
	saved := f.csrf
	f.csrf = "wrong"
	status, out, _ = f.call(t, "POST", "/v1/operators/"+f.a.Installation.OperatorID+"/atg/policy", map[string]any{"configuration": map[string]any{"threshold_atg": "999", "expected_version": 1}}, "")
	if status != 403 {
		t.Fatal(status, out)
	}
	f.csrf = saved
	policy, e := f.a.Incentives.CurrentPolicy(context.Background(), nil, f.a.Installation.OperatorID)
	if e != nil || policy.Version != 1 {
		t.Fatal("CSRF mutated domain", policy, e)
	}
	f.registered(t, "customer@example.test")
	f.login(t, "customer", "customer@example.test", "customer-password-test")
	status, out, _ = f.call(t, "GET", "/v1/me/credits", nil, "")
	mustOK(t, status, out)
	if out["customer_atg"].(map[string]any)["available"] != "0" {
		t.Fatal(out)
	}
	status, out, _ = f.call(t, "GET", "/v1/operators/"+f.a.Installation.OperatorID+"/atg/supplies", nil, "")
	if status != 403 {
		t.Fatal("customer accessed staff", status, out)
	}
	status, out, _ = f.call(t, "POST", "/v1/me/keys", map[string]any{"name": "Primary", "model_ids": nil, "budget": map[string]any{"limit_atg": "0.000000000000000001", "period": "month", "timezone": "Asia/Shanghai"}, "rate_limit_rpm": 30, "concurrency_limit": 3}, "")
	mustOK(t, status, out)
	for _, resource := range []string{"invoices", "account", "credit-sources"} {
		status, page, _ := f.call(t, "GET", "/v1/me/"+resource+"/workspace", nil, "")
		mustOK(t, status, page)
		if page["title"] == nil {
			t.Fatal("workspace route was shadowed", resource, page)
		}
	}
	secret := out["secret"].(string)
	key := out["key"].(map[string]any)
	if key["budget"].(map[string]any)["limit_atg"] != "0.000000000000000001" {
		t.Fatal(out)
	}
	status, out, _ = f.call(t, "GET", "/v1/me/keys", nil, "")
	mustOK(t, status, out)
	b, _ := json.Marshal(out)
	if bytes.Contains(b, []byte(secret)) {
		t.Fatal("secret leaked in list")
	}
	req, _ := http.NewRequest("GET", f.server.URL+"/v1/auth/me", nil)
	req.Host = "forged.example.test"
	resp, e := f.client.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Fatal("unknown host resolved", resp.StatusCode)
	}
}
func TestPostgresRegistrationIdempotencyFinalInviteAndRecovery(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	key := uuid.NewString()
	input := map[string]any{"email": "new@example.test", "password": "customer-password-test", "display_name": "Final", "invite_code": "DOES-NOT-EXIST"}
	status, out, _ := f.call(t, "POST", "/v1/auth/registrations", input, key)
	if status == 200 {
		t.Fatal("invalid invite silently fell back", out)
	}
	input["invite_code"] = ""
	key = uuid.NewString()
	status, first, _ := f.call(t, "POST", "/v1/auth/registrations", input, key)
	mustOK(t, status, first)
	status, second, _ := f.call(t, "POST", "/v1/auth/registrations", input, key)
	mustOK(t, status, second)
	if first["registration_id"] != second["registration_id"] {
		t.Fatal("replayed registration duplicated")
	}
	var queued int64
	if err := f.a.DB.Model(&jobs.Job{}).Where("queue=? AND payload->>'verification_id'=?", "portal-mail", first["registration_id"]).Count(&queued).Error; err != nil || queued != 1 {
		t.Fatalf("expected one verification delivery for the replayed registration, got %d: %v", queued, err)
	}
	for range 2 {
		if err := f.a.RunMailJobs(context.Background(), "mail-test", 10); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.box.messages) != 1 || f.box.messages[0].To != input["email"] {
		t.Fatalf("expected one delivered registration email, got %d", len(f.box.messages))
	}
	mailVerificationCode(t, f.box.messages[0])
	input["display_name"] = "Changed"
	status, out, _ = f.call(t, "POST", "/v1/auth/registrations", input, key)
	if status != 409 {
		t.Fatal("changed retry accepted", status, out)
	}
	// Bootstrap is resumable and does not reset a live staff password.
	cfg := f.a.Config
	cfg.BootstrapPassword = "changed-password-test"
	installed, e := Bootstrap(context.Background(), cfg, f.a.DB)
	if e != nil || installed != f.a.Installation {
		t.Fatal(installed, e)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	if e := db.Readiness(context.Background(), f.a.DB, AllMigrations()); e != nil {
		t.Fatal(e)
	}
	_ = time.Now()
}

func (f *testApp) configureExternalCatalog(t *testing.T, lab string, operations ...modelruntime.Operation) string {
	t.Helper()
	return f.configureExternalCatalogInPool(t, catalog.DefaultModelPoolID, lab, operations...)
}

func (f *testApp) configureExternalCatalogInPool(t *testing.T, poolID, lab string, operations ...modelruntime.Operation) string {
	t.Helper()
	ctx := context.Background()
	cat := f.a.Catalog
	platform := f.a.Installation.OperatorID
	modelID := "contract-" + uuid.NewString()
	upstreamID := uuid.NewString()
	providerID := uuid.NewString()
	credentialID := uuid.NewString()
	op, path := modelruntime.Chat, "/v1/chat/completions"
	if len(operations) > 0 {
		op = operations[0]
		switch op {
		case modelruntime.Responses:
			path = "/v1/responses"
		case modelruntime.Image:
			path = "/v1/images/generations"
		}
	}
	cap := modelruntime.DefaultBilling(op).Capability(op, op == modelruntime.Responses)
	m := catalog.PublicModel{ID: modelID, Identity: modelID, PoolID: poolID, CallName: modelID, Capabilities: []modelruntime.Capability{cap}}
	if e := cat.SavePublicModel(ctx, platform, m, 0); e != nil {
		t.Fatal(e)
	}
	if _, e := cat.SaveCredential(ctx, platform, credentialID, providerID, "fixture provider key", "fixture-provider-key", true, 0); e != nil {
		t.Fatal(e)
	}
	upstream := catalog.UpstreamModel{ID: upstreamID, PublicModelID: modelID, Identity: modelID, ProviderID: providerID, Provider: "openai", Model: "test-chat", CredentialID: credentialID, Endpoints: map[modelruntime.Operation]string{op: lab + path}, Capabilities: []modelruntime.Capability{cap}, Enabled: true, Healthy: true}
	if e := cat.SaveUpstream(ctx, platform, upstream, 0); e != nil {
		t.Fatal(e)
	}
	if e := cat.SetPublicModelEnabled(ctx, platform, m.ID, true, 1); e != nil {
		t.Fatal(e)
	}
	if e := cat.SetListing(ctx, platform, modelID, true, 0); e != nil {
		t.Fatal(e)
	}
	for _, scope := range []catalog.PriceScope{{Kind: "retail", SellerID: platform}} {
		price := catalog.PriceVersion{ID: uuid.NewString(), Scope: scope, ModelID: modelID, Layer: "regular", EffectiveAt: time.Now().Add(-time.Hour), Published: true, NoticeID: "explicit synthetic protocol terms", Rule: catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{{Key: "input", Unit: "token", Per: "1", Rate: "0.001"}, {Key: "output", Unit: "token", Per: "1", Rate: "0.001"}, {Key: "cache", Unit: "token", Per: "1", Rate: "0.001"}}}}
		if op == modelruntime.Image {
			price.Rule.Components = []catalog.ComponentRate{{Key: "output_image_images", Unit: "image", Per: "1", Rate: "0.25"}}
		}
		if e := cat.PublishPrice(ctx, platform, price); e != nil {
			t.Fatal(e)
		}
	}
	return modelID
}
func TestPostgresDurableScheduleSerializesCyclesAndRecordsFailures(t *testing.T) {
	f := setupPortal(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 24)
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- f.a.schedule(ctx, "retention", "same-subject", workerPayload{}, time.Minute)
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	var count int64
	f.a.DB.Model(&jobs.Job{}).Where("queue='portal-maintenance' AND kind='retention'").Count(&count)
	if count != 1 {
		t.Fatal("duplicate recurring jobs", count)
	}
	var original jobs.Job
	if e := f.a.DB.Where("queue='portal-maintenance' AND kind='retention'").First(&original).Error; e != nil {
		t.Fatal(e)
	}
	if e := f.a.DB.Model(&scheduledTask{}).Where("id=?", "retention:same-subject").Update("next_due_at", time.Now().Add(-time.Minute)).Error; e != nil {
		t.Fatal(e)
	}
	if e := f.a.schedule(ctx, "retention", "same-subject", workerPayload{}, time.Minute); e != nil {
		t.Fatal(e)
	}
	f.a.DB.Model(&jobs.Job{}).Where("kind='retention'").Count(&count)
	if count != 1 {
		t.Fatal("new cycle overlapped unfinished original", count)
	}
	if e := f.a.RunMaintenanceJobs(ctx, "worker-A", 1); e != nil {
		t.Fatal(e)
	}
	if e := f.a.DB.First(&original, "id=?", original.ID).Error; e != nil {
		t.Fatal(e)
	}
	if original.Status != "completed" || original.Attempts != 1 {
		t.Fatal("maintenance did not complete exactly once", original.Status, original.Attempts)
	}
	if e := f.a.schedule(ctx, "retention", "same-subject", workerPayload{}, time.Minute); e != nil {
		t.Fatal(e)
	}
	f.a.DB.Model(&jobs.Job{}).Where("kind='retention'").Count(&count)
	if count != 2 {
		t.Fatal("next actual cycle not created", count)
	}
	if e := f.a.schedule(ctx, "deliberately_unknown", "failure", workerPayload{}, time.Minute); e != nil {
		t.Fatal(e)
	}
	if e := f.a.RunMaintenanceJobs(ctx, "worker-B", 3); e != nil {
		t.Fatal(e)
	}
	var failed jobs.Job
	if e := f.a.DB.Where("kind='deliberately_unknown'").First(&failed).Error; e != nil {
		t.Fatal(e)
	}
	if failed.Status != "pending" || failed.Attempts != 1 || failed.LastError == "" {
		t.Fatal("worker error was swallowed", failed.Status, failed.Attempts, failed.LastError)
	}
	if e := f.a.DiscoverWorkerTasks(ctx); e != nil {
		t.Fatal("worker discovery does not match migrated schema", e)
	}
}

func TestPostgresIdleDiscoveryOnlySchedulesPartitionMaintenance(t *testing.T) {
	f := setupPortal(t)
	ctx := t.Context()
	if err := f.a.DiscoverWorkerTasks(ctx); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"retention", "kvoucher_payments", "risks"} {
		if err := f.a.recordWorkerScan(ctx, kind, "global", workerPayload{}, nil); err != nil {
			t.Fatal(err)
		}
	}
	var kinds []string
	if err := f.a.DB.Model(&jobs.Job{}).Pluck("kind", &kinds).Error; err != nil || len(kinds) != 1 || kinds[0] != "partition_maintenance" {
		t.Fatal("idle discovery enqueued application work", kinds, err)
	}
	var cursorRows int64
	if err := f.a.DB.Table("portal_worker_progress").Count(&cursorRows).Error; err != nil || cursorRows != 0 {
		t.Fatal("idle discovery persisted empty cursors", cursorRows, err)
	}
	if err := f.a.DB.Exec("INSERT INTO portal_worker_progress(id,cursor) VALUES('operators','')").Error; err != nil {
		t.Fatal(err)
	}
	var first, second string
	if err := f.a.DB.Raw("SELECT xmin::text||':'||xmax::text FROM portal_worker_progress WHERE id='operators'").Row().Scan(&first); err != nil {
		t.Fatal(err)
	}
	if err := f.a.DiscoverWorkerTasks(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Raw("SELECT xmin::text||':'||xmax::text FROM portal_worker_progress WHERE id='operators'").Row().Scan(&second); err != nil || second != first {
		t.Fatal("unchanged worker cursor was rewritten", first, second, err)
	}
}

func TestPostgresRetentionKeepsLiveRouteLeases(t *testing.T) {
	f := setupPortal(t)
	ctx := t.Context()
	gdb := f.a.DB
	now := time.Now().UTC()
	old := now.Add(-48 * time.Hour)
	statement := func(query string, args ...any) {
		t.Helper()
		if err := gdb.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	statement(`INSERT INTO tokenhub_public_models(id,definition,version,call_name) VALUES('retention-model','{}',1,'retention-model')`)
	statement(`INSERT INTO tokenhub_upstreams VALUES('retention-route','retention-model','test','{}',1)`)
	key := usage.Key{ID: uuid.NewString(), CustomerID: uuid.NewString(), BrandID: f.a.Installation.BrandID, Name: "fixture", Kind: "api", TokenHash: "fixture", Status: "active", Period: ledger.Lifetime, Timezone: "UTC", Version: 1}
	if err := gdb.Create(&key).Error; err != nil {
		t.Fatal(err)
	}
	request := usage.Request{ID: uuid.NewString(), CustomerID: key.CustomerID, OperatorID: f.a.Installation.OperatorID, BrandID: key.BrandID, OwnershipVersion: 1, KeyID: key.ID, BusinessKey: "route-retention", ModelID: "retention-model", Operation: modelruntime.Chat, Status: "awaiting_usage", AcceptedAt: old, UsageDeadline: old.Add(15 * time.Minute), WindowStart: old, SupplyHolds: json.RawMessage(`[]`), PriceSnapshot: json.RawMessage(`{}`), Candidates: json.RawMessage(`[]`)}
	if err := gdb.Create(&request).Error; err != nil {
		t.Fatal(err)
	}
	const lease = `INSERT INTO tokenhub_route_leases(attempt_id,upstream_id,request_id,epoch,probe,limits,started_at,expires_at,finished_at)
 VALUES(?,'retention-route',?,0,false,'{}',?,?,?)`
	statement(lease, "expired", uuid.NewString(), old, old, old)
	statement(lease, "in-flight", request.ID, old, old, nil)
	statement(lease, "recent", uuid.NewString(), now, now.Add(time.Minute), nil)
	if _, err := f.a.runRetentionTick(ctx); err != nil {
		t.Fatal(err)
	}
	var remaining []string
	if err := gdb.Table("tokenhub_route_leases").Order("attempt_id").Pluck("attempt_id", &remaining).Error; err != nil || strings.Join(remaining, ",") != "in-flight,recent" {
		t.Fatal("retention deleted a needed lease or kept an expired one", remaining, err)
	}
}

func TestPostgresLifecycleKeepsStoppedAssetsAndRequiresExplicitATGWaiver(t *testing.T) {
	f := setupPortal(t)
	f.openRegistration(t)
	f.registered(t, "closing@example.test")
	f.login(t, "customer", "closing@example.test", "customer-password-test")
	status, session, _ := f.call(t, "GET", "/v1/auth/me", nil, "")
	mustOK(t, status, session)
	customer := session["customer"].(map[string]any)["id"].(string)
	ctx := context.Background()
	grant, e := f.a.Ledger.IssueGrant(ctx, nil, ledger.GrantInput{OperatorID: f.a.Installation.OperatorID, CustomerID: customer, BusinessKey: "lifecycle-explicit-fixture", ActorID: f.a.Installation.OwnerStaffID, Reason: "isolated lifecycle test funded grant", PaidMoney: ledger.MustDecimal("5"), Sources: []ledger.GrantSource{{Kind: "paid", Amount: ledger.MustDecimal("5")}, {Kind: "package_gift", Amount: ledger.MustDecimal("2")}}, EffectiveAt: time.Now().Add(-time.Minute)})
	if e != nil {
		t.Fatal(e)
	}
	status, out, _ := f.call(t, "POST", "/v1/me/account/lifecycle/stop", map[string]any{"version": 1}, "")
	mustOK(t, status, out)
	if out["status"] != "stopped" {
		t.Fatal(out)
	}
	g, e := f.a.Ledger.GetGrant(ctx, nil, grant.ID)
	if e != nil || g.Cancelled.Sign() != 0 {
		t.Fatal("stop destroyed assets", g, e)
	}
	status, out, _ = f.call(t, "POST", "/v1/me/account/lifecycle/begin-close", map[string]any{"version": 2}, "")
	mustOK(t, status, out)
	status, out, _ = f.call(t, "POST", "/v1/me/account/lifecycle/complete-close", map[string]any{"version": 3}, "")
	if status == 200 {
		t.Fatal("closure bypassed outstanding ATG", out)
	}
	status, out, _ = f.call(t, "POST", "/v1/me/account/waive-credits", map[string]any{"version": 3, "waiver_evidence": "I explicitly waive my remaining purchased and gift ATG for closure"}, "")
	mustOK(t, status, out)
	g, e = f.a.Ledger.GetGrant(ctx, nil, grant.ID)
	if e != nil || g.Cancelled.String() != "7" {
		t.Fatal("explicit waiver not recorded", g, e)
	}
	status, out, _ = f.call(t, "POST", "/v1/me/account/lifecycle/complete-close", map[string]any{"version": 3, "evidence": "customer confirms all obligations settled"}, "")
	mustOK(t, status, out)
	if out["status"] != "closed" {
		t.Fatal(out)
	}
	status, out, _ = f.call(t, "GET", "/v1/me/credits", nil, "")
	if status != 401 {
		t.Fatal("closed identity kept access", status, out)
	}
}

func TestPostgresPublicContextAndManagementActions(t *testing.T) {
	f := setupPortalMonetary(t, false)
	if err := f.a.DB.Exec("UPDATE ledger_monetary_settings SET atg_per_unit=2.5,effective_at=clock_timestamp()-interval '1 minute'").Error; err != nil {
		t.Fatal(err)
	}
	status, out, _ := f.call(t, "GET", "/v1/public/context", nil, "")
	mustOK(t, status, out)
	if out["operator"].(map[string]any)["id"] != f.a.Installation.OperatorID {
		t.Fatal("public page lost actual operator", out)
	}
	f.openRegistration(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	scope := "/v1/operators/" + f.a.Installation.OperatorID
	for _, resource := range []string{"overview", "customers", "reports", "ledger", "exports", "notifications", "operators"} {
		status, out, _ = f.call(t, "GET", scope+"/"+resource, nil, "")
		mustOK(t, status, out)
		if _, has := out["items"]; !has {
			t.Fatalf("%s has no actual records collection %#v", resource, out)
		}
	}
	status, out, _ = f.call(t, "GET", scope+"/valuations", nil, "")
	if status != 404 {
		t.Fatal("removed exchange-rate configuration remains available", status, out)
	}
	status, out, _ = f.call(t, "GET", scope+"/approvals", nil, "")
	if status != 404 {
		t.Fatal("removed approval inbox remains available", status, out)
	}
	for _, resource := range []string{"plans", "payments", "refunds", "risk-rules", "account-pools"} {
		status, _, _ = f.call(t, "GET", scope+"/"+resource, nil, "")
		if status == 200 {
			t.Fatalf("retired %s still available", resource)
		}
	}
}
