package catalog

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

func multiCapabilityPricingModel(t *testing.T, s CommerceCatalog, enabled bool) PublicModel {
	t.Helper()
	ctx := t.Context()
	model := PublicModel{ID: "model", Identity: "exact-model@1", Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}, {Operation: modelruntime.Responses}}}
	if err := s.SavePublicModel(ctx, "platform", model, 0); err != nil {
		t.Fatal(err)
	}
	if enabled {
		if _, err := s.SaveCredential(ctx, "platform", "credential", "provider", "catalog key", "fixture-secret", true, 0); err != nil {
			t.Fatal(err)
		}
		upstream := UpstreamModel{ID: "upstream", PublicModelID: model.ID, Identity: model.Identity, ProviderID: "provider", Provider: "openai", Model: "exact-model", CredentialID: "credential", Capabilities: model.Capabilities, Enabled: true, Healthy: true}
		if err := s.SaveUpstream(ctx, "platform", upstream, 0); err != nil {
			t.Fatal(err)
		}
		if err := s.SetPublicModelEnabled(ctx, "platform", model.ID, true, 1); err != nil {
			t.Fatal(err)
		}
		if err := s.SetListing(ctx, "platform", model.ID, true, 0); err != nil {
			t.Fatal(err)
		}
	}
	current, err := s.PublicModel(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	return current
}

func combinedRateBook(id, key, rate string, at time.Time) PriceVersion {
	v := priceAt(id, PriceScope{Kind: "retail", SellerID: "platform"}, at, rate)
	v.Rule.Components[0].Key = key
	v.Rule.Components = append(v.Rule.Components, ComponentRate{Key: "output", Unit: "token", Per: "1000000", Rate: "1"})
	return v
}

func combinedPricingRequest(model PublicModel, price PriceVersion, effective time.Time) ModelPricingPublication {
	profile := modelruntime.DefaultBilling(modelruntime.Chat)
	profile.Input[0].Modality = "text"
	return ModelPricingPublication{ModelID: model.ID, ExpectedVersion: model.Version, Operations: []modelruntime.Operation{modelruntime.Chat, modelruntime.Responses},
		Billing: profile, Price: price, EffectiveAt: effective}
}

func TestPostgresModelPricingAcceptsBothPartsAtomicallyAfterRetry(t *testing.T) {
	s := newCommerceTestStore(t)
	ctx := t.Context()
	current := multiCapabilityPricingModel(t, s, true)
	c, now, _ := testController(t, s, "platform")
	*now = now.Truncate(time.Microsecond)
	base := combinedRateBook("base", "input", "1", now.Add(-time.Hour))
	base.Rule.Components = append(base.Rule.Components, ComponentRate{Key: "cache", Unit: "token", Per: "1000000", Rate: "1"})
	if err := s.PublishPrice(ctx, "platform", base, c.ValidateCoverage); err != nil {
		t.Fatal(err)
	}
	price := combinedRateBook("paired", "input_text_tokens", "2", time.Time{})
	price.Rule.Components = append(price.Rule.Components, ComponentRate{Key: "cache_text", Unit: "token", Per: "1000000", Rate: "1"})
	effective := now.Add(time.Minute)
	plan, err := c.PublishModelPricing(ctx, "platform", combinedPricingRequest(current, price, effective))
	if err != nil || plan.State != "announced" || plan.Kind != ModelPricingChangeKind || !plan.EffectiveAt.Equal(effective) {
		t.Fatal(plan, err)
	}
	prepared, err := s.PreparedBillingModel(ctx, current)
	if err != nil || prepared.Version != current.Version+1 || prepared.Billing[modelruntime.Responses].Input[0].Modality != "text" {
		t.Fatal("combined profile was unavailable for price preparation", prepared, err)
	}
	preview, err := s.PublicChanges(ctx, "platform", current.ID, *now)
	if err != nil || len(preview) != 1 || preview[0].ID != plan.ID || len(preview[0].Prices) != 3 || preview[0].Prices[0].Component != "input_text_tokens" {
		t.Fatal("public preview", preview, err)
	}
	request, err := modelruntime.DecodeProtocol("request", modelruntime.Chat, []byte(`{"model":"model","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	quote := func() (ModelQuote, error) {
		var q ModelQuote
		err := s.DB.Transaction(func(tx *gorm.DB) error {
			var err error
			q, err = s.WithDB(tx).Quote(ctx, "official", "platform", request, *now)
			return err
		})
		return q, err
	}
	assertUnchanged := func() ModelQuote {
		t.Helper()
		q, err := quote()
		if err != nil || q.Retail.Lineage[0].VersionID != base.ID || q.Billing.Billing.Input[0].Modality != "all" {
			t.Fatal("partial publication changed admission", q, err)
		}
		var count int64
		if err = s.DB.Table("tokenhub_model_price_versions").Where("id=?", price.ID).Count(&count).Error; err != nil || count != 0 {
			t.Fatal("scheduled price was written before the paired model", count, err)
		}
		return q
	}
	old := assertUnchanged()
	*now = effective
	c.ValidateCoverage = func(_ context.Context, _ *gorm.DB, _ PriceVersion) error { return ErrUnboundedCoverage }
	if _, err = c.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	var awaiting CatalogChange
	if err = s.DB.First(&awaiting, "id=?", plan.ID).Error; err != nil || awaiting.State != "announced" || awaiting.ErrorCode == "" {
		t.Fatal("failed publication was not kept for review", awaiting, err)
	}
	assertUnchanged()
	live, err := s.PublicModel(ctx, current.ID)
	if err != nil || live.Version != current.Version {
		t.Fatal("model CAS advanced despite rollback", live, err)
	}

	*now = effective.Add(time.Second)
	entered, release := make(chan struct{}), make(chan struct{})
	c.ValidateCoverage = func(ctx context.Context, tx *gorm.DB, v PriceVersion) error {
		live, err := s.WithDB(tx).PublicModel(ctx, current.ID)
		if err != nil || live.Billing[modelruntime.Chat].Input[0].Modality != "text" || live.Billing[modelruntime.Responses].Input[0].Modality != "text" {
			return fmt.Errorf("updated template was not visible in coverage: %v", err)
		}
		actual, err := (PriceResolver{Source: s.WithDB(tx)}).Resolve(ctx, v.Scope, current.ID, *now)
		if err != nil || actual.Lineage[0].VersionID != v.ID || !actual.AcceptedAt.Equal(*now) {
			return fmt.Errorf("updated price was not visible in coverage: %v", err)
		}
		close(entered)
		<-release
		return nil
	}
	finished := make(chan error, 1)
	go func() { _, err := c.Run(ctx, 20); finished <- err }()
	select {
	case <-entered:
	case err = <-finished:
		t.Fatal("combined publication did not reach coverage", err)
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("combined publication blocked before coverage")
	}
	type observedQuote struct {
		quote ModelQuote
		err   error
	}
	admission := make(chan observedQuote, 1)
	go func() { q, err := quote(); admission <- observedQuote{q, err} }()
	select {
	case early := <-admission:
		close(release)
		t.Fatal("admission bypassed the catalog transaction", early)
	case <-time.After(50 * time.Millisecond):
		close(release)
	}
	if err = <-finished; err != nil {
		t.Fatal(err)
	}
	accepted := <-admission
	if accepted.err != nil || accepted.quote.Retail.Lineage[0].VersionID != price.ID || accepted.quote.Billing.Billing.Input[0].Modality != "text" {
		t.Fatal("admission did not see the combined publication", accepted)
	}
	var applied CatalogChange
	if err = s.DB.First(&applied, "id=?", plan.ID).Error; err != nil || applied.State != "applied" || !applied.EffectiveAt.Equal(*now) {
		t.Fatal("combined publication status", applied, err)
	}
	settled, err := old.Retail.Charge(map[string]string{"input": "1000000", "cache": "0", "output": "0"})
	if err != nil || settled.RatString() != "1" {
		t.Fatal("accepted price snapshot changed", settled, err)
	}
}

func TestPostgresModelPricingPublishesFirstDraftTogetherAndRejectsPartialInput(t *testing.T) {
	s := newCommerceTestStore(t)
	ctx := t.Context()
	model := multiCapabilityPricingModel(t, s, false)
	c, _, _ := testController(t, s, "platform")
	price := combinedRateBook("first", "input_text_tokens", "2", time.Time{})
	price.Rule.Components = append(price.Rule.Components, ComponentRate{Key: "cache_text", Unit: "token", Per: "1000000", Rate: "0"})
	in := combinedPricingRequest(model, price, time.Time{})
	in.Operations = append(in.Operations, modelruntime.Image)
	if _, err := c.PublishModelPricing(ctx, "platform", in); !errors.Is(err, ErrInvalidInput) {
		t.Fatal("unoffered capability was accepted", err)
	}
	in.Operations = in.Operations[:2]
	in.Price.Rule.Components = in.Price.Rule.Components[:1]
	if _, err := c.PublishModelPricing(ctx, "platform", in); !errors.Is(err, ErrPriceUnavailable) {
		t.Fatal("incomplete shared price was accepted", err)
	}
	in.Price = price
	out, err := c.PublishModelPricing(ctx, "platform", in)
	if err != nil || out.State != "applied" || out.AppliedAt == nil || !out.EffectiveAt.Equal(*out.AppliedAt) {
		t.Fatal(out, err)
	}
	updated, err := s.PublicModel(ctx, model.ID)
	if err != nil || updated.Version != model.Version+1 || updated.Billing[modelruntime.Chat].Input[0].Modality != "text" || updated.Billing[modelruntime.Responses].Input[0].Modality != "text" {
		t.Fatal("first publication did not update both capabilities", updated, err)
	}
	v, err := (PriceResolver{Source: s}).Resolve(ctx, price.Scope, model.ID, out.EffectiveAt)
	if err != nil || v.Lineage[0].VersionID != price.ID {
		t.Fatal("first price not effective alongside its template", v, err)
	}
}

func TestPostgresModelPricingProtectsPendingPriceForAnotherScopeOrLayer(t *testing.T) {
	s := newCommerceTestStore(t)
	ctx := t.Context()
	model := multiCapabilityPricingModel(t, s, true)
	c, now, _ := testController(t, s, "platform")
	price := combinedRateBook("base-plan", "input_text_tokens", "2", time.Time{})
	price.Rule.Components = append(price.Rule.Components, ComponentRate{Key: "cache_text", Unit: "token", Per: "1000000", Rate: "1"})
	in := combinedPricingRequest(model, price, now.Add(time.Minute))
	old, err := c.PublishModelPricing(ctx, "platform", in)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.SchedulePublicModel(ctx, "platform", model, model.Version, in.EffectiveAt, ""); !errors.Is(err, ErrModelPricingPending) {
		t.Fatal("standalone template displaced the pending price", err)
	}
	standalone := combinedRateBook("standalone", "input", "3", in.EffectiveAt)
	if _, err = c.SchedulePrice(ctx, "platform", standalone, ""); !errors.Is(err, ErrModelPricingPending) {
		t.Fatal("standalone price displaced the pending price", err)
	}
	u := in
	u.Price.ID = "supply-plan"
	u.Price.Scope = PriceScope{Kind: "supply", SellerID: "platform", BuyerID: "oem"}
	if _, err = c.PublishModelPricing(ctx, "platform", u); !errors.Is(err, ErrModelPricingPending) {
		t.Fatal("different price scope displaced the pending price", err)
	}
	u = in
	u.Price.ID, u.Price.Layer = "promotion-plan", "promotion"
	end := now.Add(time.Hour)
	u.Price.EndsAt = &end
	if _, err = c.PublishModelPricing(ctx, "platform", u); !errors.Is(err, ErrModelPricingPending) {
		t.Fatal("different price layer displaced the pending price", err)
	}
	in.Price.ID = "replacement-plan"
	replacement, err := c.PublishModelPricing(ctx, "platform", in)
	if err != nil || replacement.ID == old.ID {
		t.Fatal(replacement, err)
	}
	if err = s.DB.First(&old, "id=?", old.ID).Error; err != nil || old.State != "superseded" {
		t.Fatal("the original paired publication wasn't replaced as a whole", old.State, err)
	}
}

func TestPostgresModelPricingPreservesACompatiblePromotion(t *testing.T) {
	s := newCommerceTestStore(t)
	ctx := t.Context()
	current := multiCapabilityPricingModel(t, s, true)
	c, now, _ := testController(t, s, "platform")
	base := combinedRateBook("base", "input", "1", now.Add(-time.Hour))
	base.Rule.Components = append(base.Rule.Components, ComponentRate{Key: "cache", Unit: "token", Per: "1000000", Rate: "1"})
	if err := s.PublishPrice(ctx, "platform", base, c.ValidateCoverage); err != nil {
		t.Fatal(err)
	}
	end := now.Add(2 * time.Minute)
	promotion := combinedRateBook("promotion", "input", "0.3", now.Add(-time.Minute))
	promotion.Layer, promotion.EndsAt = "promotion", &end
	promotion.Rule.Components = append(promotion.Rule.Components,
		ComponentRate{Key: "cache", Unit: "token", Per: "1000000", Rate: "0.1"},
		ComponentRate{Key: "input_text_tokens", Unit: "token", Per: "1000000", Rate: "0.3"},
		ComponentRate{Key: "cache_text", Unit: "token", Per: "1000000", Rate: "0.1"})
	if _, err := c.SchedulePrice(ctx, "platform", promotion, ""); err != nil {
		t.Fatal(err)
	}
	price := combinedRateBook("paired", "input_text_tokens", "2", time.Time{})
	price.Rule.Components = append(price.Rule.Components, ComponentRate{Key: "cache_text", Unit: "token", Per: "1000000", Rate: "1"})
	next := combinedPricingRequest(current, price, now.Add(time.Minute))
	future := combinedRateBook("old-scheduled", "input", "4", now.Add(3*time.Minute))
	future.Rule.Components = append(future.Rule.Components, ComponentRate{Key: "cache", Unit: "token", Per: "1000000", Rate: "0.1"})
	if _, err := c.SchedulePrice(ctx, "platform", future, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.PublishModelPricing(ctx, "platform", next); !errors.Is(err, ErrModelPricingPending) {
		t.Fatal("an already scheduled price would make the new template unpriceable", err)
	}
	// Schedule after the older regular version while the compatible promotion
	// is still effective. The two price layers keep their existing precedence.
	next.EffectiveAt = future.EffectiveAt.Add(time.Minute)
	end = next.EffectiveAt.Add(time.Minute)
	promotion.EffectiveAt, promotion.ID = end.Add(-2*time.Minute), "later-promotion"
	if _, err := c.SchedulePrice(ctx, "platform", promotion, ""); err != nil {
		t.Fatal(err)
	}
	plan, err := c.PublishModelPricing(ctx, "platform", next)
	if err != nil {
		t.Fatal(err)
	}
	*now = plan.EffectiveAt
	if _, err = c.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	live, err := s.PublicModel(ctx, current.ID)
	if err != nil || live.Version != current.Version+1 {
		t.Fatal("promotion delayed a compatible paired publication", live, err)
	}
	active, err := (PriceResolver{Source: s}).Resolve(ctx, price.Scope, live.ID, *now)
	if err != nil || active.Lineage[0].VersionID != promotion.ID {
		t.Fatal("paired regular price displaced the promotion", active, err)
	}
	after, err := (PriceResolver{Source: s}).Resolve(ctx, price.Scope, live.ID, end)
	if err != nil || after.Lineage[0].VersionID != price.ID {
		t.Fatal("paired regular price did not follow the promotion", after, err)
	}
}

func TestPostgresModelPricingLetsOtherBooksPrepareWithoutChangingLiveMeters(t *testing.T) {
	s := newCommerceTestStore(t)
	ctx := t.Context()
	current := multiCapabilityPricingModel(t, s, true)
	c, now, _ := testController(t, s, "platform")
	if err := s.SetAuthorization(ctx, "platform", "oem", current.ID, true, 0); err != nil {
		t.Fatal(err)
	}
	if err := s.SetListing(ctx, "oem", current.ID, true, 0); err != nil {
		t.Fatal(err)
	}
	supply := PriceScope{Kind: "supply", SellerID: "platform", BuyerID: "oem"}
	retail := PriceScope{Kind: "retail", SellerID: "oem"}
	for _, scope := range []PriceScope{supply, retail} {
		base := combinedRateBook("base-"+scope.Kind, "input", "1", now.Add(-time.Hour))
		base.Scope = scope
		base.Rule.Components = append(base.Rule.Components, ComponentRate{Key: "cache", Unit: "token", Per: "1000000", Rate: "1"})
		if err := s.PublishPrice(ctx, scope.SellerID, base, c.ValidateCoverage); err != nil {
			t.Fatal(err)
		}
	}
	price := combinedRateBook("paired", "input_text_tokens", "2", time.Time{})
	price.Rule.Components = append(price.Rule.Components, ComponentRate{Key: "cache_text", Unit: "token", Per: "1000000", Rate: "1"})
	plan, err := c.PublishModelPricing(ctx, "platform", combinedPricingRequest(current, price, now.Add(2*time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []PriceScope{supply, retail} {
		prepared := price
		prepared.ID, prepared.Scope, prepared.EffectiveAt = "prepared-"+scope.Kind, scope, now.Add(time.Minute)
		if _, err = c.SchedulePrice(ctx, scope.SellerID, prepared, ""); err != nil {
			t.Fatal(err)
		}
	}
	request, err := modelruntime.DecodeProtocol("request", modelruntime.Chat, []byte(`{"model":"model","messages":[{"role":"user","content":"hi"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	check := func(modality, rate string) {
		t.Helper()
		q, err := s.Quote(ctx, "oem-brand", "oem", request, *now)
		if err != nil || len(q.Supply) != 1 || q.Billing.Billing.Input[0].Modality != modality {
			t.Fatal("other scope quote changed out of step with its template", q, err)
		}
		for _, book := range []ResolvedPrice{q.Retail, q.Supply[0]} {
			input, found := book.matchingRate(q.Billing.Billing.Input[0].Key("input"))
			if !found || input.Rate != rate {
				t.Fatal("the active input rate was not preserved", book.Scope, input, found)
			}
		}
	}
	*now = now.Add(time.Minute)
	check("all", "1")
	*now = plan.EffectiveAt
	if _, err = c.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	check("text", "2")
}
