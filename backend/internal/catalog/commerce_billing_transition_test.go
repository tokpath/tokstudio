package catalog

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPublicCacheReadPricesMergeCapabilitiesByModality(t *testing.T) {
	profile := modelruntime.BillingProfile{Input: []modelruntime.BillingItem{
		{Modality: "text", Template: "tokens"}, {Modality: "image", Template: "tokens"},
	}}
	model := PublicModel{
		Capabilities: []modelruntime.Capability{{Operation: modelruntime.Image}, {Operation: modelruntime.ImageEdit}},
		Billing: map[modelruntime.Operation]modelruntime.BillingProfile{
			modelruntime.Image: profile, modelruntime.ImageEdit: profile,
		},
	}
	price := ResolvedPrice{FactorNumerator: "1", FactorDenominator: "1", Components: []ComponentRate{
		{Key: "cache_text", Unit: "token", Per: "1000000", Rate: "0.2"},
		{Key: "cache_image", Unit: "token", Per: "1000000", Rate: "0.3"},
	}}
	items, err := publicPriceComponents(model, price)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || items[0].Component != "cache_text" || items[1].Component != "cache_image" ||
		items[0].Label != "图片生成、图片编辑 · 输入文本 · 缓存读取" || items[1].Label != "图片生成、图片编辑 · 输入图片 · 缓存读取" ||
		items[0].AmountATG != "0.2" || items[1].AmountATG != "0.3" {
		t.Fatalf("unexpected public cache-read prices: %+v", items)
	}
}

func TestPostgresPendingBillingAcceptsResolutionPricesWithoutBreakingLiveMeters(t *testing.T) {
	s := newCommerceTestStore(t)
	seedCommerceModel(t, s)
	c, now, _ := testController(t, s, "platform")
	ctx := context.Background()
	scope := PriceScope{Kind: "retail", SellerID: "platform"}
	base := priceAt("base", scope, now.Add(-time.Hour), "1")
	if err := s.PublishPrice(ctx, "platform", base, c.ValidateCoverage); err != nil {
		t.Fatal(err)
	}
	model, err := s.PublicModel(ctx, "model")
	if err != nil {
		t.Fatal(err)
	}
	version := model.Version
	model.Billing[modelruntime.Chat] = modelruntime.BillingProfile{Input: []modelruntime.BillingItem{{Modality: "text", Template: "tokens"}, {Modality: "image", Template: "megapixels"}}, Output: []modelruntime.BillingItem{{Modality: "text", Template: "tokens"}}}
	modelChange, err := c.SchedulePublicModel(ctx, "platform", model, version, now.Add(10*time.Minute), "")
	if err != nil {
		t.Fatal(err)
	}
	promo := priceAt(uuid.NewString(), scope, now.Add(2*time.Minute), "0.5")
	promo.Layer = "promotion"
	end := now.Add(5 * time.Minute)
	promo.EndsAt = &end
	if _, err = c.SchedulePrice(ctx, "platform", promo, ""); err != nil {
		t.Fatal(err)
	}
	price := PriceVersion{ID: uuid.NewString(), Scope: scope, ModelID: "model", Layer: "regular", EffectiveAt: now.Add(3 * time.Minute), Published: true, Rule: PriceRule{Mode: "manual", Components: []ComponentRate{
		{Key: "input_text_tokens", Unit: "token", Per: "1000000", Rate: "2"},
		{Key: "cache_text", Unit: "token", Per: "1000000", Rate: "0.2"},
		{Key: "input_image_megapixels", Unit: "megapixel", Per: "1", Rate: "3"},
		{Key: "input_image_megapixels:1024x1024", Unit: "megapixel", Per: "1", Rate: "4"},
		{Key: "output_text_tokens", Unit: "token", Per: "1000000", Rate: "5"},
	}}}
	if _, err = c.SchedulePrice(WithoutResolutionChanges(ctx), "platform", price, ""); !errors.Is(err, ErrResolutionPrice) {
		t.Fatal("price-only permission added a size to the planned template", err)
	}
	if _, err = c.SchedulePrice(ctx, "platform", price, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = c.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	live, err := s.PublicModel(ctx, "model")
	if err != nil || live.Version != version || live.Billing[modelruntime.Chat].Input[0].Modality != "all" {
		t.Fatal("price preparation changed the active model", live, err)
	}
	*now = price.EffectiveAt.Add(3 * time.Minute)
	resolved, err := (PriceResolver{Source: s}).Resolve(ctx, scope, "model", *now)
	if err != nil {
		t.Fatal(err)
	}
	rates := map[string]string{}
	for _, component := range resolved.Components {
		rates[component.Key] = component.Rate
	}
	if rates["input"] != "1" || rates["input_image_megapixels:1024x1024"] != "4" {
		t.Fatal("new price lost live rates or pending size prices", rates)
	}
	*now = modelChange.EffectiveAt.Add(time.Second)
	if _, err = c.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	live, err = s.PublicModel(ctx, "model")
	if err != nil || live.Version != version+1 {
		t.Fatal("template publication was invalidated by size preparation", live, err)
	}
	found := false
	for _, component := range live.BillingComponents() {
		found = found || component.Key == "input_image_megapixels:1024x1024"
	}
	if !found {
		t.Fatal("published template lost its prepared resolution", live)
	}
}

func TestPostgresCacheWriteCoverageUsesTheActiveTemplate(t *testing.T) {
	s := newCommerceTestStore(t)
	seedCommerceModel(t, s)
	ctx := t.Context()
	if err := s.SetAuthorization(ctx, "platform", "oem", "model", true, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetListing(ctx, "oem", "model", true, 0); err != nil {
		t.Fatal(err)
	}
	c, now, _ := testController(t, s, "platform")
	retail := PriceScope{Kind: "retail", SellerID: "oem"}
	supply := PriceScope{Kind: "supply", SellerID: "platform", BuyerID: "oem"}
	draft, err := s.PublicModel(ctx, "model")
	if err != nil {
		t.Fatal(err)
	}
	draft.Billing[modelruntime.Chat].Input[0].CacheWrite = []string{"1h"}
	change, err := c.SchedulePublicModel(ctx, "platform", draft, draft.Version, now.Add(time.Minute), "")
	if err != nil {
		t.Fatal(err)
	}
	r := priceAt("retail", retail, now.Add(-time.Hour), "4")
	u := priceAt("supply", supply, now.Add(-time.Hour), "2")
	for _, version := range []*PriceVersion{&r, &u} {
		for _, key := range []string{"cache", "output"} {
			version.Rule.Components = append(version.Rule.Components, ComponentRate{Key: key, Unit: "token", Per: "1000000", Rate: version.Rule.Components[0].Rate})
		}
	}
	u.Rule.Components = append(u.Rule.Components, ComponentRate{Key: "cache_write_1h", Unit: "token", Per: "1000000", Rate: "100"})
	for _, version := range []PriceVersion{r, u} {
		if err = s.PublishPrice(ctx, version.Scope.SellerID, version, c.ValidateCoverage); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string, wantComplete bool) {
		t.Helper()
		factor, complete, err := s.PreparedLiabilityRate(ctx, "oem", retail, supply, *now)
		if err != nil || factor == nil || factor.RatString() != want || complete != wantComplete {
			t.Fatalf("liability factor %v, complete %v, error %v", factor, complete, err)
		}
	}
	check("1/2", true)
	*now = change.EffectiveAt
	if _, err = c.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	check("25", true)

	r.ID, r.EffectiveAt = "retail-with-write-rate", now.Add(time.Minute)
	r.Rule.Components = append(r.Rule.Components, ComponentRate{Key: "cache_write_1h", Unit: "token", Per: "1000000", Rate: "10"})
	if _, err = c.SchedulePrice(ctx, "oem", r, ""); err != nil {
		t.Fatal(err)
	}
	*now = r.EffectiveAt
	check("10", true)
	request, err := modelruntime.DecodeProtocol("request", modelruntime.Chat, []byte(`{"model":"model","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	quote, err := s.Quote(ctx, "oem-brand", "oem", request, *now)
	if err != nil || len(quote.Supply) != 1 {
		t.Fatal(quote, err)
	}
	quantities := map[string]string{"input": "100", "cache": "25", "cache_write_1h": "50", "output": "5"}
	for _, book := range []struct {
		price ResolvedPrice
		want  string
	}{{quote.Retail, "51/50000"}, {quote.Supply[0], "263/50000"}} {
		charge, err := book.price.Charge(quantities)
		if err != nil || charge.RatString() != book.want {
			t.Fatalf("%s charge %v, error %v", book.price.Scope.Kind, charge, err)
		}
	}
}
