package portal

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func TestPostgresModelPriceBatchUsesCommonTime(t *testing.T) {
	f, model, scopes := modelPriceBatchFixture(t)
	ctx, operator := t.Context(), scopes[0].SellerID
	clock := time.Now().UTC().Truncate(time.Microsecond)
	effective := clock.Add(time.Minute)
	prior := clock.Add(-time.Minute)
	profile := modelruntime.DefaultBilling(modelruntime.Chat)
	retail, unselected := batchFixturePrice(scopes[0], profile, "1"), batchFixturePrice(scopes[3], profile, "5")
	for _, price := range []catalog.PriceVersion{retail, unselected} {
		price.ModelID, price.EffectiveAt, price.Published = model.ID, prior, true
		if err := f.a.Catalog.PublishPrice(ctx, operator, price, f.a.pricePublished); err != nil {
			t.Fatal(err)
		}
	}
	prices := []catalog.PriceVersion{batchFixturePrice(scopes[0], profile, "2"), batchFixturePrice(scopes[1], profile, "2"), batchFixturePrice(scopes[2], profile, "2")}
	request := map[string]any{"action": "model_pricing", "model_id": model.ID, "expected_version": model.Version, "prices": prices}
	assertPriceBatchError(t, f, operator, request, http.StatusBadRequest, "effective_time_required")
	request["effective_at"] = effective
	request["price"] = prices[0]
	assertPriceBatchError(t, f, operator, request, http.StatusBadRequest, "")
	delete(request, "price")
	request["prices"] = []catalog.PriceVersion{prices[0], batchFixturePrice(scopes[0], profile, "2")}
	assertPriceBatchError(t, f, operator, request, http.StatusBadRequest, "")
	request["prices"] = []catalog.PriceVersion{prices[0], batchFixturePrice(scopes[1], profile, "3")}
	assertPriceBatchError(t, f, operator, request, http.StatusBadRequest, "")
	request["prices"] = []catalog.PriceVersion{prices[0], batchFixturePrice(scopes[4], profile, "2")}
	assertPriceBatchError(t, f, operator, request, http.StatusForbidden, "")
	request["prices"] = prices

	check := f.a.CatalogChanges.ValidateCoverage
	var block atomic.Bool
	block.Store(true)
	f.a.CatalogChanges.ValidateCoverage = func(ctx context.Context, tx *gorm.DB, price catalog.PriceVersion) error {
		for _, target := range prices {
			resolved, err := (catalog.PriceResolver{Source: f.a.Catalog.WithDB(tx)}).Resolve(ctx, target.Scope, model.ID, price.EffectiveAt)
			if err != nil {
				return fmt.Errorf("coverage saw an incomplete batch: %w", err)
			}
			if resolved.Lineage[0].VersionID != target.ID {
				return fmt.Errorf("coverage saw an outdated price in the batch: %s", target.Scope.Key())
			}
		}
		if block.Load() && price.ID == prices[2].ID {
			return catalog.ErrPriceUnavailable
		}
		return check(ctx, tx, price)
	}
	key := uuid.NewString()
	status, out := postPriceBatch(t, f, operator, request, key)
	if status != http.StatusConflict || out["error"].(map[string]any)["code"] != "pending_configuration" {
		t.Fatalf("coverage failure published the batch: %d %v", status, out)
	}
	assertBatchVersionCount(t, f, prices, 0)
	var notices int64
	if err := f.a.DB.Model(&catalog.CatalogChange{}).Where("resource_id=? AND kind='price'", model.ID).Count(&notices).Error; err != nil || notices != 0 {
		t.Fatalf("rolled-back batch left %d price notices: %v", notices, err)
	}
	block.Store(false)
	status, out = postPriceBatch(t, f, operator, request, key)
	mustOK(t, status, out)
	status, replay := postPriceBatch(t, f, operator, request, key)
	mustOK(t, status, replay)
	if out["id"] != replay["id"] {
		t.Fatalf("idempotent replay returned a different batch: %v %v", out, replay)
	}
	assertBatchVersionCount(t, f, prices, int64(len(prices)))
	resolver := catalog.PriceResolver{Source: f.a.Catalog}
	for _, price := range prices {
		before, err := resolver.Resolve(ctx, price.Scope, model.ID, effective.Add(-time.Microsecond))
		if price.Scope == retail.Scope && (err != nil || before.Lineage[0].VersionID != retail.ID) ||
			price.Scope != retail.Scope && !errors.Is(err, catalog.ErrPriceUnavailable) {
			t.Fatalf("batch price activated before the common time: %+v %v", before, err)
		}
		after, err := resolver.Resolve(ctx, price.Scope, model.ID, effective)
		if err != nil || after.Lineage[0].VersionID != price.ID {
			t.Fatalf("batch price did not activate at the common time: %+v %v", after, err)
		}
	}
	untouched, err := resolver.Resolve(ctx, unselected.Scope, model.ID, effective)
	if err != nil || untouched.Lineage[0].VersionID != unselected.ID {
		t.Fatalf("unselected book changed: %+v %v", untouched, err)
	}
}

func TestPostgresModelPricingBatchAppliesOneTemplateAndAllBooks(t *testing.T) {
	f, model, scopes := modelPriceBatchFixture(t)
	ctx, operator := t.Context(), scopes[0].SellerID
	clock := time.Now().UTC().Truncate(time.Microsecond)
	f.a.CatalogChanges.Now = func() time.Time { return clock }
	effective := clock.Add(time.Minute)
	profile := modelruntime.DefaultBilling(modelruntime.Chat)
	profile.Input[0].Modality, profile.Input[0].Template = "text", "characters"
	prices := []catalog.PriceVersion{batchFixturePrice(scopes[0], profile, "2"), batchFixturePrice(scopes[1], profile, "2"), batchFixturePrice(scopes[2], profile, "2")}
	operations := []modelruntime.Operation{modelruntime.Chat}
	request := map[string]any{"action": "model_pricing", "model_id": model.ID, "expected_version": model.Version,
		"prices": prices, "operations": operations, "billing": profile, "effective_at": effective}
	status, result := postPriceBatch(t, f, operator, request, "")
	mustOK(t, status, result)
	if result["status"] != "announced" {
		t.Fatalf("combined batch was not scheduled: %v", result)
	}
	path := "/v1/operators/" + operator + "/pricing"
	status, workspace, _ := f.call(t, http.MethodGet, path+"?q="+model.ID, nil, "")
	mustOK(t, status, workspace)
	books := workspace["items"].([]any)[0].(map[string]any)["values"].(map[string]any)["price_books"].([]any)
	if len(books) != len(prices) {
		t.Fatalf("workspace shows %d planned books: %v", len(books), books)
	}
	for _, raw := range books {
		book := raw.(map[string]any)
		if book["change_id"] != result["id"] || book["status"] != "scheduled" {
			t.Fatalf("workspace did not group pending prices: %v", book)
		}
	}
	request["prices"] = prices[:2]
	assertPriceBatchError(t, f, operator, request, http.StatusConflict, "model_pricing_pending")
	reordered := slices.Clone(prices)
	slices.Reverse(reordered)
	request["prices"] = reordered
	effective = effective.Add(time.Minute)
	request["effective_at"] = effective
	status, replacement := postPriceBatch(t, f, operator, request, "")
	mustOK(t, status, replacement)
	assertBatchVersionCount(t, f, prices, 0)
	var previous catalog.CatalogChange
	if err := f.a.DB.Take(&previous, "id=?", result["id"]).Error; err != nil || previous.State != "superseded" {
		t.Fatalf("full replacement did not supersede the original batch: %+v %v", previous, err)
	}

	validate := f.a.CatalogChanges.ValidateCoverage
	f.a.CatalogChanges.ValidateCoverage = func(ctx context.Context, tx *gorm.DB, price catalog.PriceVersion) error {
		if price.ID == reordered[len(reordered)-1].ID {
			return catalog.ErrPriceUnavailable
		}
		return validate(ctx, tx, price)
	}
	clock = effective
	if _, err := f.a.CatalogChanges.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	assertBatchVersionCount(t, f, prices, 0)
	current, err := f.a.Catalog.PublicModel(ctx, model.ID)
	if err != nil || current.Version != model.Version {
		t.Fatalf("a failed price activated the shared template: %+v %v", current, err)
	}
	f.a.CatalogChanges.ValidateCoverage = validate
	if _, err := f.a.CatalogChanges.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	assertBatchVersionCount(t, f, prices, int64(len(prices)))
	for _, price := range prices {
		revisions, err := f.a.Catalog.EffectivePriceVersions(ctx, price.Scope, model.ID, clock)
		if err != nil || len(revisions) != 1 || revisions[0].ID != price.ID || !revisions[0].EffectiveAt.Equal(effective) || revisions[0].NoticeID != replacement["id"] {
			t.Fatalf("price did not activate with its batch: %+v %v", revisions, err)
		}
	}
	current, err = f.a.Catalog.PublicModel(ctx, model.ID)
	if err != nil || current.Version != model.Version+1 || current.Billing[modelruntime.Chat].Input[0].Template != "characters" {
		t.Fatalf("retry did not apply a single shared template: %+v %v", current, err)
	}
}

func modelPriceBatchFixture(t *testing.T) (*testApp, catalog.PublicModel, []catalog.PriceScope) {
	t.Helper()
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	ctx, operator, owner := t.Context(), f.a.Installation.OperatorID, f.a.Installation.OwnerStaffID
	model := catalog.PublicModel{ID: "model-price-batch", Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
	if err := f.a.Catalog.SavePublicModel(ctx, operator, model, 0); err != nil {
		t.Fatal(err)
	}
	model, err := f.a.Catalog.PublicModel(ctx, model.ID)
	if err != nil {
		t.Fatal(err)
	}
	child := func(parent, name string, kind organization.OperatorKind) string {
		t.Helper()
		created, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: owner,
			ParentOperatorID: parent, Kind: kind, Name: name, LegalName: name, BrandName: name})
		if err != nil {
			t.Fatal(err)
		}
		return created.Operator.ID
	}
	oem := child(operator, "OEM", organization.OEM)
	other := child(operator, "Direct channel", organization.Channel)
	unselected := child(operator, "Unselected channel", organization.Channel)
	if err := f.a.DB.Table("organization_operators").Where("id=?", oem).Update("lifecycle", "active").Error; err != nil {
		t.Fatal(err)
	}
	membership := organization.Membership{ID: uuid.NewString(), OperatorID: oem, StaffID: owner, Role: "owner", Status: "active", CreatedAt: time.Now().UTC()}
	if err := f.a.DB.Table("organization_staff_memberships").Create(&membership).Error; err != nil {
		t.Fatal(err)
	}
	grandchild := child(oem, "Indirect channel", organization.Channel)
	return f, model, []catalog.PriceScope{
		{Kind: "retail", SellerID: operator},
		{Kind: "supply", SellerID: operator, BuyerID: oem},
		{Kind: "supply", SellerID: operator, BuyerID: other},
		{Kind: "supply", SellerID: operator, BuyerID: unselected},
		{Kind: "supply", SellerID: operator, BuyerID: grandchild},
	}
}

func batchFixturePrice(scope catalog.PriceScope, profile modelruntime.BillingProfile, rate string) catalog.PriceVersion {
	var components []catalog.ComponentRate
	for _, meter := range profile.Components(modelruntime.Chat) {
		components = append(components, catalog.ComponentRate{Key: meter.Key, Unit: meter.Unit, Per: meter.Per, Rate: rate})
	}
	return catalog.PriceVersion{ID: uuid.NewString(), Scope: scope, Layer: "regular", Rule: catalog.PriceRule{Mode: "manual", Components: components}}
}

func postPriceBatch(t *testing.T, f *testApp, operator string, configuration map[string]any, key string) (int, map[string]any) {
	t.Helper()
	status, body, _ := f.call(t, http.MethodPost, "/v1/operators/"+operator+"/pricing", map[string]any{"configuration": configuration}, key)
	return status, body
}

func assertPriceBatchError(t *testing.T, f *testApp, operator string, configuration map[string]any, wantStatus int, wantCode string) {
	t.Helper()
	status, result := postPriceBatch(t, f, operator, configuration, "")
	if status != wantStatus || wantCode != "" && result["error"].(map[string]any)["code"] != wantCode {
		t.Fatalf("unexpected pricing batch response: %d %v", status, result)
	}
}

func assertBatchVersionCount(t *testing.T, f *testApp, prices []catalog.PriceVersion, want int64) {
	t.Helper()
	var ids []string
	for _, price := range prices {
		ids = append(ids, price.ID)
	}
	var count int64
	if err := f.a.DB.Table("tokenhub_model_price_versions").Where("id IN ?", ids).Count(&count).Error; err != nil || count != want {
		t.Fatalf("found %d versions from the batch, want %d: %v", count, want, err)
	}
}
