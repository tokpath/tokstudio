package usage

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

func TestPostgresCacheWriteSettlementUsesRatesAcceptedBeforePriceChange(t *testing.T) {
	f := setup(t, "10", nil)
	profile := modelruntime.DefaultBilling(modelruntime.Chat)
	profile.Input[0].CacheWrite = []string{"all"}
	m := catalog.PublicModel{
		ID: "cache-write-model", Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}},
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
	m.Enabled = true
	if err = f.cat.SavePublicModel(f.ctx, f.operator, m, 1); err != nil {
		t.Fatal(err)
	}
	if err = f.cat.SetListing(f.ctx, f.operator, m.ID, true, 0); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	f.s.now = func() time.Time { return now }
	price := catalog.PriceVersion{
		ID: uuid.NewString(), Scope: catalog.PriceScope{Kind: "retail", SellerID: f.operator}, ModelID: m.ID,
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
	if err = f.cat.PublishPrice(f.ctx, f.operator, price, validate); err != nil {
		t.Fatal(err)
	}
	r := request(t, false)
	r.PublicModel = m.ID
	old, created, err := f.s.Admit(f.ctx, f.key.Key, "before-price-change", r)
	if err != nil || !created || old.EstimateATG.Cmp(d("0.622")) != 0 {
		t.Fatalf("accepted request %+v, created %v, error %v", old, created, err)
	}
	changes := catalog.ChangeController{Catalog: f.cat, Audience: f.org, ValidateCoverage: validate, Now: f.s.now}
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
