package portal

import (
	"context"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

// Opt-in browser fixture: an actual application and isolated PostgreSQL schema,
// using the separately deployed model protocol service. No production
// database, real provider credential or external money transfer is involved.
// Delete the ready file to stop, or let the bounded lifetime expire. The normal
// regression does not claim this manually driven server as an acceptance test.
func TestExternalFrontendAcceptanceServer(t *testing.T) {
	ready := os.Getenv("TOKENHUB_FRONTEND_ACCEPTANCE_FILE")
	if ready == "" {
		t.Skip("requires explicit frontend acceptance ready file")
	}
	lab := os.Getenv("TOKENHUB_MODEL_MOCK_URL")
	if lab == "" {
		t.Fatal("independent protocol service required")
	}
	f := setupPortal(t)
	f.a.ModelPricing.TestSourceURL = lab + "/datasheet"
	f.server.Close()
	// The local Next proxy sends the original browser Host. Trust only its
	// loopback source, exactly as a configured ingress is trusted in deployment.
	f.a.Config.TrustedProxies = []string{"127.0.0.1", "::1"}
	listener, err := net.Listen("tcp", "127.0.0.1:18081")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewUnstartedServer(f.a.Router())
	server.Listener.Close()
	server.Listener = listener
	server.Start()
	server.URL = "http://127.0.0.1:18081"
	t.Cleanup(server.Close)
	f.server = server
	f.a.Config.WebOrigin = "http://127.0.0.1:13003"
	f.a.Config.PublicBaseURL = "http://127.0.0.1:13003"
	f.openRegistration(t)
	f.registered(t, "customer@frontend.test")
	model := f.configureExternalCatalog(t, lab)
	ctx := context.Background()
	op := f.a.Installation.OperatorID
	owner := f.a.Installation.OwnerStaffID
	for _, feature := range []organization.BusinessFeature{organization.ModelUsage} {
		state, e := f.a.Organization.GetBusinessStatus(ctx, nil, op)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = f.a.Organization.SetBusinessStatus(ctx, nil, organization.SetBusinessStatusInput{ActorStaffID: owner, OperatorID: op, Feature: feature, Enabled: true, ExpectedVersion: state.Version, EvidenceReference: "isolated browser acceptance against independent protocol service"}, f.a); e != nil {
			t.Fatal(e)
		}
	}
	child, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: owner, ParentOperatorID: op, Kind: organization.Channel, Name: "联调渠道", LegalName: "合成渠道主体"})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(filepath.Dir(ready), 0700); err != nil {
		t.Fatal(err)
	}
	if err = InstallRetail(ctx, f.a.DB, f.a.Installation); err != nil {
		t.Fatal(err)
	}
	if err = f.a.DB.Table("atg_cutover").Take(&f.a.Retail).Error; err != nil {
		t.Fatal(err)
	}
	store := f.a.Retail.OperatorID
	invoiceProcurementOrder(t, f, op, store, 5000)
	if err = f.a.DB.Exec("UPDATE organization_operator_statuses SET new_purchase=true,activity=true,model_usage=true WHERE operator_id=?", store).Error; err != nil {
		t.Fatal(err)
	}
	var persons []string
	if err = f.a.DB.Table("organization_service_ownerships").Where("operator_id=? AND ended_at IS NULL", store).Pluck("customer_id", &persons).Error; err != nil {
		t.Fatal(err)
	}
	for _, id := range persons {
		if _, err = f.a.ATG.Gift(ctx, nil, store, owner, uuid.NewString(), id, "gift", "demo", ledger.FromInt64(50)); err != nil {
			t.Fatal(err)
		}
	}
	personas := map[string]any{}
	if os.Getenv("TOKENHUB_SIMULATION") == "1" {
		personas["playground"] = map[string]string{
			"tool":    f.configureLabModel(t, catalog.DefaultModelPoolID, lab, "test-tool"),
			"image":   f.configureLabModel(t, catalog.DefaultModelPoolID, lab, "test-image", modelruntime.Image),
			"failure": f.configureLabModel(t, catalog.DefaultModelPoolID, lab, "test-503"),
		}
		personas["operators"] = f.seedOperatorSimulation(t, model, child.Operator.ID)
		personas["platform"] = f.seedPlatformSimulation(t, lab)
	}
	mailboxFile := filepath.Join(filepath.Dir(ready), "mailbox.json")
	writeMailbox := func() {
		f.box.mu.Lock()
		raw, err := json.Marshal(f.box.messages)
		f.box.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(mailboxFile+".tmp", raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.Rename(mailboxFile+".tmp", mailboxFile); err != nil {
			t.Fatal(err)
		}
	}
	writeMailbox()
	data, _ := json.MarshalIndent(map[string]any{"api_url": server.URL, "web_url": f.a.Config.WebOrigin, "operator_id": op, "oem_id": store, "model_id": model, "channel_id": child.Operator.ID, "owner_email": "owner@example.test", "owner_password": "owner-password-test", "customer_email": "customer@frontend.test", "customer_password": "customer-password-test", "started_at": time.Now(), "personas": personas, "mailbox_file": mailboxFile, "model_mock_url": lab}, "", "  ")
	if err = os.WriteFile(ready, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Log("Isolated acceptance application ready; remove the explicitly supplied ready file to finish")
	{
		workerCtx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.a.RunWorker(workerCtx, 2, func(kind string, err error) { t.Log("simulation worker", kind, err) })
		}()
		defer func() { cancel(); <-done }()
	}
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	deadline := time.NewTimer(90 * time.Minute)
	defer deadline.Stop()
	for {
		select {
		case <-deadline.C:
			return
		case <-tick.C:
			if _, e := os.Stat(ready); os.IsNotExist(e) {
				return
			}
			writeMailbox()

		}
	}
}
