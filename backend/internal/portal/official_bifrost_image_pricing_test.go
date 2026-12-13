package portal

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

const completeImageTokenSheetRow = `{
	"input_cost_per_token": 0.000005,
	"cache_read_input_token_cost": 1.25e-6,
	"input_cost_per_image_token": 0.000008,
	"cache_read_input_image_token_cost": 0.000002,
	"output_cost_per_image_token": 0.00003
}`

func TestBifrostImageTokenRatesRequireAllPublishedFields(t *testing.T) {
	expected := map[string]string{
		"input_text_tokens": "5", "cache_text": "1.25", "input_image_tokens": "8",
		"cache_image": "2", "output_image_tokens": "30", "output": "30",
	}
	if got := bifrostImageTokenRates(json.RawMessage(completeImageTokenSheetRow)); !maps.Equal(got, expected) {
		t.Fatalf("converted rates = %v", got)
	}
	withZero := strings.Replace(completeImageTokenSheetRow, "1.25e-6", "0", 1)
	if got := bifrostImageTokenRates(json.RawMessage(withZero)); got["cache_text"] != "0" {
		t.Fatalf("an explicit zero cache price was discarded: %v", got)
	}
	for _, invalid := range []string{"null", "-1.25e-6", `"1.25e-6"`} {
		bad := strings.Replace(completeImageTokenSheetRow, "1.25e-6", invalid, 1)
		if got := bifrostImageTokenRates(json.RawMessage(bad)); got != nil {
			t.Fatalf("invalid rate %s was accepted: %v", invalid, got)
		}
	}
}

func TestPostgresBifrostImageOfficialPriceAdoptsOnlyAnUnpricedDefaultTemplate(t *testing.T) {
	f := setupPortalMonetary(t, false)
	a, ctx := f.a, t.Context()
	operator := a.Installation.OperatorID
	now := time.Now().UTC().Truncate(time.Microsecond)
	a.CatalogChanges.Now = func() time.Time { return now }
	if err := a.DB.Exec("UPDATE ledger_monetary_settings SET currency='USD',atg_per_unit=100,effective_at=? WHERE id='platform'", now.Add(-time.Minute)).Error; err != nil {
		t.Fatal(err)
	}
	if err := a.DB.Exec("UPDATE model_pricing_settings SET sheet_version='sheet-image-test' WHERE id='platform'").Error; err != nil {
		t.Fatal(err)
	}
	const actualName, publicName = "image-offer-flare", "canvas-public-alias"
	writeSheetRow := func(provider, model string, operation modelruntime.Operation, definition string) string {
		t.Helper()
		id := provider + "|" + model + "|" + string(operation)
		if err := a.DB.Exec("INSERT INTO model_pricing_rows(id,provider,model,mode,definition) VALUES(?,?,?,?,?::jsonb)",
			id, provider, model, operation, definition).Error; err != nil {
			t.Fatal(err)
		}
		return id
	}
	for _, name := range []string{actualName, "exact-manual", "legacy-template", "price-history", "official-history", "ambiguous"} {
		writeSheetRow("openai", name, modelruntime.Image, completeImageTokenSheetRow)
	}
	writeSheetRow("openai", "ambiguous", modelruntime.ImageEdit, completeImageTokenSheetRow)
	writeSheetRow("openai", "partial", modelruntime.Image, strings.Replace(completeImageTokenSheetRow, `"cache_read_input_image_token_cost"`, `"unused"`, 1))
	writeSheetRow("openai", "deprecated", modelruntime.Image, `{"is_deprecated":true,`+strings.TrimPrefix(completeImageTokenSheetRow, "{"))
	nonOpenAICostRef := writeSheetRow("openrouter", actualName, modelruntime.Image, completeImageTokenSheetRow)

	pool := createFlagTestPool(t, f, "Image pricing fixture")
	otherPool := createFlagTestPool(t, f, "Other provider fixture")
	if _, err := a.Catalog.SaveCredential(ctx, operator, "image-provider-credential", "image-provider", "Images fixture", "test-secret", true, 0); err != nil {
		t.Fatal(err)
	}
	createRoutedImage := func(pool, callName, upstreamName, pricingRef string, explicit bool) catalog.PublicModel {
		t.Helper()
		caps := []modelruntime.Capability{{Operation: modelruntime.Image}, {Operation: modelruntime.ImageEdit}}
		model := catalog.PublicModel{ID: uuid.NewString(), PoolID: pool, CallName: callName}
		if explicit {
			model.Billing = map[modelruntime.Operation]modelruntime.BillingProfile{
				modelruntime.Image: modelruntime.DefaultBilling(modelruntime.Image), modelruntime.ImageEdit: modelruntime.DefaultBilling(modelruntime.ImageEdit),
			}
		}
		if err := a.Catalog.SavePublicModel(ctx, operator, model, 0); err != nil {
			t.Fatal(err)
		}
		supplier := catalog.SupplierModel{ID: uuid.NewString(), CredentialID: "image-provider-credential",
			Provider: "openai", Model: upstreamName, Capabilities: caps, Enabled: true}
		if pricingRef != "" {
			supplier.ReferenceProvider = "openrouter"
			supplier.ReferenceModel = upstreamName
		}
		if err := a.Catalog.SaveSupplierModel(ctx, operator, supplier, 0); err != nil {
			t.Fatal(err)
		}
		if err := a.Catalog.SaveRouteConfiguration(ctx, operator, catalog.RouteConfiguration{PublicModelID: model.ID,
			Bindings: []catalog.RouteBinding{{SupplierModelID: supplier.ID, Enabled: true}}}, 0); err != nil {
			t.Fatal(err)
		}
		saved, err := a.Catalog.PublicModel(ctx, model.ID)
		if err != nil {
			t.Fatal(err)
		}
		return saved
	}
	publishable := createRoutedImage(pool, publicName, actualName, "", false)
	sameNameOtherPool := createRoutedImage(otherPool, publicName, actualName, nonOpenAICostRef, false)
	explicit := createRoutedImage(pool, "exact-manual", "exact-manual", "", true)
	legacy := createRoutedImage(pool, "legacy-template", "legacy-template", "", false)
	priced := createRoutedImage(pool, "price-history", "price-history", "", false)
	verified := createRoutedImage(pool, "official-history", "official-history", "", false)
	if !publishable.Billing[modelruntime.Image].Has("output", "image", "images") || publishable.BillingCustomized {
		t.Fatalf("fixture did not reproduce the materialized route default: %+v", publishable)
	}
	if err := a.Catalog.SetPublicModelEnabled(ctx, operator, publishable.ID, true, publishable.Version); err != nil {
		t.Fatal(err)
	}
	if err := a.Catalog.SetPoolListing(ctx, operator, pool, true, 0); err != nil {
		t.Fatal(err)
	}
	if err := a.DB.Exec(`INSERT INTO portal_commands(scope,business_key,fingerprint,response,created_at)
		VALUES(?, 'legacy-image-template', 'fixture', jsonb_build_object('id',?::text,'status','saved'),?)`,
		"operator:"+operator+":pricing:", legacy.ID, now.Add(-time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	protected := []catalog.PublicModel{sameNameOtherPool, explicit, legacy, priced, verified}
	for _, name := range []string{"image-offer", "partial", "deprecated", "ambiguous"} {
		protected = append(protected, createRoutedImage(pool, name, name, "", false))
	}

	scope := catalog.PriceScope{Kind: "retail", SellerID: operator}
	perImage := catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{
		{Key: "output_image_images", Unit: "image", Per: "1", Rate: "7"},
	}}
	if err := a.Catalog.PublishPrice(ctx, operator, catalog.PriceVersion{
		ID: uuid.NewString(), ModelID: priced.ID, Scope: scope, Layer: "regular",
		EffectiveAt: now.Add(-time.Minute), Published: true, Rule: perImage,
	}); err != nil {
		t.Fatal(err)
	}
	revision, err := a.Catalog.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.CatalogChanges.RefreshOfficialModelPrices(ctx, operator, revision, []catalog.OfficialModelPrice{{
		ModelID: verified.ID, ModelVersion: verified.Version, Provider: "openai", OfficialModel: verified.CallName,
		SourceVersion: catalog.VerifiedFirstPartyPricePrefix + "image-test", SourceURL: "https://example.test/pricing",
		Currency: "USD", Rule: perImage, FactorNumerator: "100", FactorDenominator: "1",
	}}); err != nil {
		t.Fatal(err)
	}
	var snapshot struct{ Definition json.RawMessage }
	if err := a.DB.Table("tokenhub_official_model_prices").Where("public_model_id=?", verified.ID).Take(&snapshot).Error; err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := a.RefreshOfficialPoolPrices(ctx); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := a.Catalog.PublicModel(ctx, publishable.ID)
	if err != nil || saved.Version != publishable.Version+2 || !saved.Enabled {
		t.Fatalf("unexpected first billing update: %+v %v", saved, err)
	}
	for _, operation := range []modelruntime.Operation{modelruntime.Image, modelruntime.ImageEdit} {
		billing := saved.Billing[operation]
		if !billing.Has("input", "text", "tokens") || !billing.Has("input", "image", "tokens") || !billing.Has("output", "image", "tokens") {
			t.Fatalf("wrong %s billing profile: %+v", operation, billing)
		}
	}
	var officialRows []struct{ Definition json.RawMessage }
	if err := a.DB.Table("tokenhub_official_model_prices").Find(&officialRows).Error; err != nil {
		t.Fatal(err)
	}
	if len(officialRows) != 2 {
		t.Fatalf("published %d official prices, expected the exact image fallback and the existing verified price", len(officialRows))
	}
	for _, row := range officialRows {
		var price catalog.OfficialModelPrice
		if err := json.Unmarshal(row.Definition, &price); err != nil {
			t.Fatal(err)
		}
		if price.ModelID == verified.ID {
			if string(row.Definition) != string(snapshot.Definition) {
				t.Fatalf("rewrote the verified price: %s", row.Definition)
			}
			continue
		}
		if price.ModelID != publishable.ID || price.Provider != "openai" || price.OfficialModel != actualName ||
			price.SourceURL != modelpricing.BifrostSourceURL || price.SourceVersion != catalog.BifrostImagePricePrefix+"sheet-image-test" ||
			price.FactorNumerator != "100" || price.FactorDenominator != "1" || !price.EffectiveAt.Equal(now) {
			t.Fatalf("unexpected official price provenance: %+v", price)
		}
		rates := make(map[string]string)
		for _, meter := range price.Rule.Components {
			if meter.Unit != "token" || meter.Per != "1000000" {
				t.Fatalf("wrong pricing unit for %s: %+v", meter.Key, meter)
			}
			rates[meter.Key] = meter.Rate
		}
		want := map[string]string{"input_text_tokens": "5", "cache_text": "1.25", "input_image_tokens": "8", "cache_image": "2", "output_image_tokens": "30"}
		if !maps.Equal(rates, want) {
			t.Fatalf("snapshot stored wrong rates: %v", rates)
		}
	}
	for _, model := range protected {
		got, err := a.Catalog.PublicModel(ctx, model.ID)
		if err != nil || got.Version != model.Version || !got.Billing[modelruntime.Image].Has("output", "image", "images") {
			t.Fatalf("replaced protected billing on %s: %+v, %v", model.CallName, got.Billing, err)
		}
	}
}
