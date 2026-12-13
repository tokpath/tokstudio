package portal

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresOnlyPlatformCanSetTheSingleServicePrice(t *testing.T) {
	f, model, scopes := modelPriceBatchFixture(t)
	op := scopes[0].SellerID
	profile := modelruntime.DefaultBilling(modelruntime.Chat)
	price := batchFixturePrice(scopes[0], profile, "2")
	other := batchFixturePrice(scopes[1], profile, "3")
	request := map[string]any{"action": "model_pricing", "model_id": model.ID, "expected_version": model.Version, "prices": []catalog.PriceVersion{price, other}}
	assertPriceBatchError(t, f, op, request, http.StatusBadRequest, "")
	delete(request, "prices")
	request["price"] = other
	assertPriceBatchError(t, f, op, request, http.StatusForbidden, "")
	assertBatchVersionCount(t, f, []catalog.PriceVersion{price, other}, 0)
	request["price"] = price
	key := uuid.NewString()
	status, out := postPriceBatch(t, f, op, request, key)
	mustOK(t, status, out)
	status, replay := postPriceBatch(t, f, op, request, key)
	mustOK(t, status, replay)
	if out["id"] != replay["id"] {
		t.Fatal(out, replay)
	}
	assertBatchVersionCount(t, f, []catalog.PriceVersion{price, other}, 1)
	request = map[string]any{"action": "pool_pricing", "pool_id": model.PoolID, "expected_version": 0, "targets": []catalog.PoolPriceTarget{{BuyerID: scopes[1].BuyerID, Multiplier: "0.01"}}}
	assertPriceBatchError(t, f, op, request, http.StatusBadRequest, "")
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
