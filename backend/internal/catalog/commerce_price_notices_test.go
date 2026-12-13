package catalog

import (
	"slices"
	"testing"
	"time"
)

func TestPostgresLatePriceFanoutDoesNotNotifyForPrelistingEdits(t *testing.T) {
	s := newCommerceTestStore(t)
	seedCommerceModel(t, s)
	ctx := t.Context()
	controller, now, _ := testController(t, s, "platform")
	scope := PriceScope{Kind: "retail", SellerID: "platform"}
	if err := s.PublishPrice(ctx, "platform", priceAt("setup-base", scope, now.Add(-time.Hour), "1")); err != nil {
		t.Fatal(err)
	}
	next := priceAt("setup-revision", scope, now.Add(time.Minute), "2")
	change, err := controller.SchedulePrice(ctx, "platform", next, "")
	if err != nil {
		t.Fatal(err)
	}
	if err = s.SetListing(ctx, "platform", "model", true, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = controller.Run(ctx, 100); err != nil {
		t.Fatal(err)
	}
	var noticeCount int64
	if err = s.DB.Table("test_catalog_announcements").Where("change_id=?", change.ID).Count(&noticeCount).Error; err != nil || noticeCount != 0 {
		t.Fatal("prelisting setup generated customer notices after listing", noticeCount, err)
	}
	preview, err := s.PublicChanges(ctx, "platform", "model", *now)
	if err != nil || len(preview) != 0 {
		t.Fatal("private setup appeared in the public preview", preview, err)
	}
	price, err := (PriceResolver{Source: s}).Resolve(ctx, scope, "model", next.EffectiveAt)
	if err != nil || price.Lineage[0].VersionID != next.ID {
		t.Fatal("no-audience price did not become effective", price, err)
	}
}

func TestPostgresPriceNoticeFollowsEffectivePricesAndPromotionMasking(t *testing.T) {
	s := newCommerceTestStore(t)
	seedCommerceModel(t, s)
	ctx := t.Context()
	controller, now, _ := testController(t, s, "platform")
	controller.Audience = testNoticeAudience{descendants: map[string][]string{"platform": {"oem", "channel"}}}
	for _, link := range [][2]string{{"platform", "oem"}, {"oem", "channel"}} {
		if err := s.SetAuthorization(ctx, link[0], link[1], "model", true, 0); err != nil {
			t.Fatal(err)
		}
		if err := s.SetListing(ctx, link[1], "model", true, 0); err != nil {
			t.Fatal(err)
		}
	}
	platform := s.ServiceScope()
	if err := s.PublishPrice(ctx, "platform", priceAt("platform-base", platform, now.Add(-time.Hour), "1")); err != nil {
		t.Fatal(err)
	}
	promo := priceAt("platform-promo", platform, now.Add(2*time.Minute), "0.5")
	end := now.Add(15 * time.Minute).Truncate(time.Microsecond)
	promo.Layer, promo.EndsAt = "promotion", &end
	if _, err := controller.SchedulePrice(ctx, "platform", promo, ""); err != nil {
		t.Fatal(err)
	}
	revision, err := controller.SchedulePrice(ctx, "platform", priceAt("platform-revised", platform, now.Add(5*time.Minute), "2"), "")
	if err != nil {
		t.Fatal(err)
	}
	assertPreview := func(operator, id, amount string, at time.Time) {
		t.Helper()
		changes, err := s.PublicChanges(ctx, operator, "model", *now)
		if err != nil {
			t.Fatal(err)
		}
		match := slices.IndexFunc(changes, func(change PublicCatalogChange) bool { return change.ID == id })
		if amount == "" {
			if match >= 0 {
				t.Fatal("unchanged retail was exposed as a price change", changes)
			}
			return
		}
		if match < 0 || !changes[match].EffectiveAt.Equal(at) || len(changes[match].Prices) != 1 || changes[match].Prices[0].AmountATG != amount {
			t.Fatal("retail price preview did not reflect effective terms", changes)
		}
	}
	assertPreview("oem", revision.ID, "2", end)
	assertPreview("channel", revision.ID, "2", end)
	for range 4 {
		if _, err = controller.Run(ctx, 100); err != nil {
			t.Fatal(err)
		}
	}
	var recipients []string
	if err = s.DB.Table("test_catalog_announcements").Where("change_id=?", revision.ID).
		Order("operator_id,recipient_id").Pluck("operator_id||':'||recipient_id", &recipients).Error; err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(recipients, []string{"channel:test-customer", "oem:test-customer"}) {
		t.Fatal("price-chain recipients did not reflect who was affected", recipients)
	}

	sameAfterPromo := priceAt("same-after-promotion", platform, now.Add(40*time.Minute), "6")
	ends := now.Add(50 * time.Minute)
	sameAfterPromo.Layer, sameAfterPromo.EndsAt = "promotion", &ends
	if _, err = controller.SchedulePrice(ctx, "platform", sameAfterPromo, ""); err != nil {
		t.Fatal(err)
	}
	revision, err = controller.SchedulePrice(ctx, "platform", priceAt("current-promo-rate", platform, now.Add(45*time.Minute), "6"), "")
	if err != nil {
		t.Fatal(err)
	}
	assertPreview("channel", revision.ID, "", time.Time{})
	if _, err = controller.Run(ctx, 100); err != nil {
		t.Fatal(err)
	}
	recipients = nil
	if err = s.DB.Table("test_catalog_announcements").Where("change_id=?", revision.ID).Pluck("recipient_id", &recipients).Error; err != nil {
		t.Fatal(err)
	}
	if len(recipients) > 0 {
		t.Fatal("unchanged effective price triggered a notice", recipients)
	}
}
