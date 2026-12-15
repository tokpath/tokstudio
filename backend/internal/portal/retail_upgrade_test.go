package portal

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
)

func upgradeTestConfig() Config {
	return Config{BootstrapEmail: "installation@example.test", BootstrapPassword: "change-me-12345", OperatorName: "Test Platform", BrandName: "Brand", LegalName: "Test Operator"}
}
func TestInstallInitialStorefrontAndPlatform(t *testing.T) {
	ctx, gdb := t.Context(), dbtest.New(t)
	installation, err := Upgrade(ctx, upgradeTestConfig(), gdb)
	if err != nil {
		t.Fatal(err)
	}
	var members int64
	if err = gdb.Table("organization_staff_memberships").Where("staff_id=? AND role='owner'", installation.OwnerStaffID).Count(&members).Error; err != nil || members != 2 {
		t.Fatalf("the initial owner needs platform and storefront access, got %d (%v)", members, err)
	}
	for _, query := range []string{
		"SELECT count(*)=2 AND count(*) FILTER(WHERE kind='platform')=1 AND count(*) FILTER(WHERE kind='oem')=1 FROM organization_operators",
		"SELECT count(*)=1 FROM portal_staff",
		"SELECT NOT EXISTS(SELECT 1 FROM organization_customers)",
		"SELECT NOT EXISTS(SELECT 1 FROM ledger_accounts WHERE balance<>0 OR held<>0)",
		"SELECT NOT EXISTS(SELECT 1 FROM tokenhub_provider_credentials)",
		"SELECT NOT EXISTS(SELECT 1 FROM atg_orders)",
		"SELECT NOT EXISTS(SELECT 1 FROM atg_supplies)",
	} {
		var ok bool
		if err := gdb.Raw(query).Row().Scan(&ok); err != nil || !ok {
			t.Fatal("unexpected initial data", query, err)
		}
	}
	if gdb.Migrator().HasTable("ledger_monetary_settings") {
		t.Fatal("stale monetary configuration")
	}
}
func TestUpgradeRollsBackBeforeRetiringCredentialsAndReplaysExactlyOnce(t *testing.T) {
	ctx, gdb := t.Context(), dbtest.New(t)
	previous := migrationsBefore(t, map[string]string{
		"catalog_v2": "commerce_schema_18", "incentives": "0022", "operations": "0020", "portal": "0118", "atg": "0001",
	})
	if err := db.Apply(gdb, previous); err != nil {
		t.Fatal(err)
	}
	cfg := upgradeTestConfig()
	old, err := Bootstrap(ctx, cfg, gdb)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, params ...any) {
		t.Helper()
		if err := gdb.Exec(q, params...).Error; err != nil {
			t.Fatal(err)
		}
	}
	check := func(q string, params ...any) {
		t.Helper()
		var ok bool
		if err := gdb.Raw(q, params...).Row().Scan(&ok); err != nil || !ok {
			t.Fatalf("upgrade assertion %s: %v", q, err)
		}
	}
	exec(`INSERT INTO tokenhub_public_models(id,call_name,definition,version) VALUES
 ('off','test-off','{"id":"off","enabled":false}',1),
 ('live','test-live','{"id":"live","enabled":true}',1);
 INSERT INTO tokenhub_route_policies(model_id,strategy,version) VALUES('live','lowest_cost',2);
 INSERT INTO tokenhub_provider_credentials(id,provider_id,ciphertext,fingerprint,enabled,version,subscription_kind) VALUES
 ('regular','supplier','test-cipher','test-fp',true,1,''), ('pool','other','test-cipher2','test-fp2',true,1,'codex');
 INSERT INTO tokenhub_subscription_accounts(id,pool_id,name,ciphertext,identity_hash,enabled,version,refreshable) VALUES('old-account','pool','old','test-only','id',true,1,false);
 INSERT INTO tokenhub_upstreams(id,public_model_id,provider_id,definition,version) VALUES
 ('keep','live','supplier','{"credential_id":"regular"}',1),('retire','live','other','{"credential_id":"pool"}',1);
 INSERT INTO tokenhub_supplier_models(id,provider_id,definition,version) VALUES
 ('keep','supplier','{"credential_id":"regular"}',1),('retire','other','{"credential_id":"pool"}',1)`)
	exec("INSERT INTO tokenhub_model_pool_listings SELECT ?,id,true,1 FROM tokenhub_model_pools", old.OperatorID)
	// An unresolved legacy obligation would otherwise lose its unit at cutover.
	id := uuid.NewString()
	exec(`INSERT INTO ledger_accounts(id,operator_id,owner_id,purpose,unit,balance) VALUES(?,?,?,'customer:money','MONEY',14)`, id, old.OperatorID, uuid.NewString())
	if _, err = Upgrade(ctx, cfg, gdb); err == nil || !strings.Contains(err.Error(), "Unsettled historical funds") {
		t.Fatal("expected outstanding money to stop upgrade", err)
	}
	check("SELECT to_regclass('atg_cutover') IS NULL")
	check("SELECT count(*)=1 FROM tokenhub_subscription_accounts WHERE id='old-account'")
	check("SELECT count(*)=2 FROM tokenhub_provider_credentials")
	check("SELECT count(*)=1 FROM tokenhub_route_policies WHERE strategy='lowest_cost'")
	if err = db.Readiness(ctx, gdb, previous); err != nil {
		t.Fatal(err)
	}
	// Simulate completion of the legacy obligation before a second attempt.
	exec("UPDATE ledger_accounts SET balance=0 WHERE id=?", id)
	for range 2 {
		current, err := Upgrade(ctx, cfg, gdb)
		if err != nil || current.OperatorID != old.OperatorID {
			t.Fatal(current, err)
		}
	}
	if err = db.Readiness(ctx, gdb, AllMigrations()); err != nil {
		t.Fatal(err)
	}
	check("SELECT to_regclass('tokenhub_subscription_accounts') IS NULL")
	check("SELECT count(*)=1 AND min(id)='regular' FROM tokenhub_provider_credentials")
	check("SELECT count(*)=1 AND min(id)='keep' FROM tokenhub_upstreams")
	check("SELECT count(*)=1 AND min(id)='keep' FROM tokenhub_supplier_models")
	check("SELECT count(*)=1 FROM tokenhub_route_policies WHERE strategy='priority' AND version=3")
	check("SELECT count(*)=2 FROM tokenhub_public_models m JOIN tokenhub_model_pools p ON m.pool_id=p.id WHERE p.forwarding='direct'")
	check("SELECT count(*)=1 FROM organization_operators WHERE kind='oem'")
	check("SELECT count(*)=1 FROM tokenhub_model_pool_listings l JOIN atg_cutover a ON a.operator_id::text=l.operator_id WHERE l.enabled")
}

func TestUpgradePreservesPlatformPoolPricingAndRejectsSilentRepricing(t *testing.T) {
	ctx, tx := t.Context(), dbtest.New(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(db.Apply(tx, migrationsBefore(t, map[string]string{
		"catalog_v2": "commerce_schema_18", "incentives": "0022", "operations": "0020", "portal": "0118", "atg": "0001",
	})))
	cfg := upgradeTestConfig()
	old, err := Bootstrap(ctx, cfg, tx)
	must(err)
	scope := catalog.PriceScope{Kind: "retail", SellerID: old.OperatorID}
	pool, at := catalog.DefaultModelPoolID, time.Now().UTC().Add(-time.Hour)
	encode := func(v any) string {
		raw, err := json.Marshal(v)
		must(err)
		return string(raw)
	}
	for _, id := range []string{"standard", "special", "image"} {
		must(tx.Exec("INSERT INTO tokenhub_public_models(id,call_name,definition,version) VALUES(?,?,?,1)", id, id, encode(map[string]string{"id": id})).Error)
		rule := catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{{Key: "input", Rate: "2", Per: "1000000", Unit: "token"}},
			ContextTiers: []catalog.ContextPriceTier{{AboveInputTokens: 100000, Rates: map[string]string{"input": "4"}}}}
		base := catalog.OfficialModelPrice{ID: "base-" + id, ModelID: id, EffectiveAt: at, Rule: rule, FactorNumerator: "100", FactorDenominator: "1"}
		must(tx.Exec("INSERT INTO tokenhub_official_model_prices(id,public_model_id,effective_at,definition) VALUES(?,?,?,?)", base.ID, id, at, encode(base)).Error)
	}
	add := func(id, model string, buyer catalog.PriceScope, rule catalog.PriceRule) {
		v := catalog.PriceVersion{ID: id, Scope: buyer, ModelID: model, Layer: "regular", EffectiveAt: at, Rule: rule, Published: true}
		if model == "*" {
			v.PoolID = pool
		}
		must(tx.Exec(`INSERT INTO tokenhub_model_price_versions
 (id,scope_key,public_model_id,layer,effective_at,definition,pool_id,pool_revision)
 VALUES(?,?,?,'regular',?,?,NULLIF(?,''),1)`, v.ID, buyer.Key(), model, at, encode(v), v.PoolID).Error)
	}
	add("platform", "*", scope, catalog.PriceRule{Mode: "official", Multiplier: "0.75", ModelMultipliers: map[string]string{"special": "1"}})
	channel := catalog.PriceScope{Kind: "retail", SellerID: uuid.NewString()}
	add("channel", "*", channel, catalog.PriceRule{Mode: "follow", Multiplier: "1", Follow: &catalog.PriceScope{Kind: "supply", SellerID: old.OperatorID, BuyerID: channel.SellerID}})
	add("custom", "image", scope, catalog.PriceRule{Mode: "manual", Components: []catalog.ComponentRate{
		{Key: "output_image_images", Unit: "image", Per: "1", Rate: "6"},
	}})
	// A migration changing a base before the ledger comparison must fail
	// atomically, even if none of the pool or manual price versions changed.
	must(tx.Exec(`CREATE FUNCTION change_price() RETURNS trigger AS $$ BEGIN
 UPDATE tokenhub_official_model_prices SET definition=jsonb_set(definition,'{factor_numerator}','"200"');
 RETURN NEW; END $$ LANGUAGE plpgsql;
 CREATE TRIGGER corrupt_rate AFTER UPDATE ON tokenhub_model_pools FOR EACH ROW EXECUTE FUNCTION change_price()`).Error)
	if _, err := Upgrade(ctx, cfg, tx); err == nil || !strings.Contains(err.Error(), "ATG cutover changed") {
		t.Fatalf("corrupt cutover was not rejected: %v", err)
	}
	must(tx.Exec("DROP TRIGGER corrupt_rate ON tokenhub_model_pools").Error)
	for range 2 {
		installed, err := Upgrade(ctx, cfg, tx)
		must(err)
		store := catalog.CommerceCatalog{DB: tx, PlatformOperatorID: installed.OperatorID}
		now := time.Now().UTC()
		states, err := store.PoolPriceStates(ctx, installed.OperatorID, []string{pool}, now)
		must(err)
		if target := pricingPoolTarget(states[pool], store.ServiceScope(), "price"); target["multiplier"] != "0.75" {
			t.Fatal("incorrect pricing page multiplier", target)
		}
		for model, expected := range map[string]string{"standard": "150", "special": "200", "image": "6"} {
			price, err := (catalog.PriceResolver{Source: store}).Resolve(ctx, store.ServiceScope(), model, now)
			must(err)
			display, err := price.DisplayRule()
			must(err)
			if len(display.Components) != 1 || display.Components[0].Rate != expected {
				t.Fatal(model, display)
			}
			if model == "standard" && (len(display.ContextTiers) != 1 || display.ContextTiers[0].Rates["input"] != "300") {
				t.Fatal("context price", display)
			}
		}
	}
}
