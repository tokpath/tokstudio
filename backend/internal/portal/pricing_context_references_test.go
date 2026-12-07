package portal

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestDirectoryRateForMeterPreservesExplicitZero(t *testing.T) {
	cache := modelruntime.BillingComponent{Key: "cache"}
	rates := map[string]ledger.Decimal{"input": ledger.MustDecimal("1.237"), "cache_read": ledger.Zero()}
	if value, ok := directoryRateForMeter(rates, cache); !ok || !value.IsZero() {
		t.Fatalf("explicit zero cache cost was lost: %s %v", value, ok)
	}
	delete(rates, "cache_read")
	if value, ok := directoryRateForMeter(rates, cache); !ok || value.String() != "1.237" {
		t.Fatalf("absent cache rate should use the input rate: %s %v", value, ok)
	}
}

func TestPostgresPricingWorkspaceUsesDirectoryContextRates(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	ctx, cat, operator := t.Context(), f.a.Catalog, f.a.Installation.OperatorID
	const modelID, provider, credentialID = "context-price-fixture", "openai", "context-price-credential"
	reference := modelpricing.DirectoryModel{
		Provider: provider, ID: modelID,
		Pricing: modelpricing.DirectoryPricing{
			Currency: "USD",
			Base:     map[string]ledger.Decimal{"input": ledger.FromInt64(2), "output": ledger.FromInt64(5)},
			Tiers: []modelpricing.DirectoryPriceTier{
				{AboveInputTokens: 200000, Rates: map[string]ledger.Decimal{"input": ledger.FromInt64(4)}},
				{AboveInputTokens: 400000, Rates: map[string]ledger.Decimal{"output": ledger.Zero()}},
			},
		},
	}
	raw, err := json.Marshal(reference)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Exec("INSERT INTO model_directory_rows(provider,model_id,definition,search_text) VALUES(?,?,?::jsonb,?)",
		provider, modelID, string(raw), modelID).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := cat.SaveCredential(ctx, operator, credentialID, credentialID, "Context price fixture", "test-key", true, 0); err != nil {
		t.Fatal(err)
	}
	capabilities := []modelruntime.Capability{{Operation: modelruntime.Chat}}
	supplier := catalog.SupplierModel{
		ID: "context-price-supplier", CredentialID: credentialID, Provider: provider, Model: modelID,
		ReferenceProvider: provider, ReferenceModel: modelID, Enabled: true, Capabilities: capabilities,
	}
	if err := cat.SaveSupplierModel(ctx, operator, supplier, 0); err != nil {
		t.Fatal(err)
	}
	if err := cat.SavePublicModel(ctx, operator, catalog.PublicModel{ID: modelID, Capabilities: capabilities}, 0); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveRouteConfiguration(ctx, operator, catalog.RouteConfiguration{
		PublicModelID: modelID, Bindings: []catalog.RouteBinding{{SupplierModelID: supplier.ID, Enabled: true}},
	}, 0); err != nil {
		t.Fatal(err)
	}
	status, out, _ := f.call(t, http.MethodGet, "/v1/operators/"+operator+"/pricing?q="+modelID, nil, "")
	mustOK(t, status, out)
	items := out["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("unexpected pricing rows: %v", items)
	}
	workspace := items[0].(map[string]any)["values"].(map[string]any)
	data, err := json.Marshal(workspace["reference_context_prices"])
	if err != nil {
		t.Fatal(err)
	}
	var projection modelpricing.DirectoryPricing
	if err := json.Unmarshal(data, &projection); err != nil {
		t.Fatal(err)
	}
	if len(projection.Tiers) != 2 || projection.Base["input"].String() != "2" || projection.Tiers[0].Rates["cache"].String() != "4" {
		t.Fatalf("wrong official context reference in the pricing workspace: %+v", projection)
	}
	if rate, ok := projection.Tiers[1].Rates["output"]; !ok || !rate.IsZero() {
		t.Fatalf("explicit zero tier rate was lost: %+v", projection.Tiers[1])
	}
}
