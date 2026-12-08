package portal

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func TestPostgresPoolPricingUsesTheExistingCompleteOfficialOffer(t *testing.T) {
	f := setupPortalMonetary(t, false)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	a := f.a
	operator := a.Installation.OperatorID
	ctx := t.Context()
	if err := a.DB.Exec("UPDATE ledger_monetary_settings SET currency='USD',atg_per_unit=100,effective_at=clock_timestamp()-interval '1 minute' WHERE id='platform'").Error; err != nil {
		t.Fatal(err)
	}
	const complete, partial = "gpt-test-complete", "gpt-test-partial"
	child, err := a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: a.Installation.OwnerStaffID,
		ParentOperatorID: operator, Kind: organization.Channel, Name: "Price summary buyer"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{complete, partial} {
		offer := modelpricing.DirectoryModel{Provider: "openai", ID: id, Source: "models.dev",
			InputModalities: []string{"text"}, OutputModalities: []string{"text"},
			Pricing: modelpricing.DirectoryPricing{Currency: "USD", Base: map[string]ledger.Decimal{"input": ledger.FromInt64(2)}}}
		if id == complete {
			offer.Pricing.Base["output"] = ledger.FromInt64(5)
			offer.Pricing.Base["cache_read"] = ledger.Zero()
		}
		raw, err := json.Marshal(offer)
		if err != nil {
			t.Fatal(err)
		}
		if err := a.DB.Exec("INSERT INTO model_directory_rows(provider, model_id, definition, search_text) VALUES(?,?,?::jsonb,?)",
			offer.Provider, id, string(raw), id).Error; err != nil {
			t.Fatal(err)
		}
		model := catalog.PublicModel{ID: id, OfficialProvider: offer.Provider, OfficialModel: id,
			Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
		if err := a.Catalog.SavePublicModel(ctx, operator, model, 0); err != nil {
			t.Fatal(err)
		}
	}
	endpoint := "/v1/operators/" + operator + "/pricing"
	status, summary, _ := f.call(t, http.MethodGet, endpoint+"?summary_only=true", nil, "")
	mustOK(t, status, summary)
	if len(summary["items"].([]any)) != 0 || len(summary["pricing_pools"].([]any)) != 1 {
		t.Fatal("the pricing index did not return just pool summaries", summary)
	}
	if summary["pricing_pools"].([]any)[0].(map[string]any)["has_current_inherited_price"] != false {
		t.Fatal("an unpublished official offer was treated as an active price", summary)
	}
	status, result, _ := f.call(t, http.MethodPost, endpoint, map[string]any{"configuration": map[string]any{
		"action": "pool_pricing", "pool_id": catalog.DefaultModelPoolID, "expected_version": 0,
		"targets": []map[string]string{{"multiplier": "1.5"}, {"buyer_id": child.Operator.ID, "multiplier": "2"}},
	}}, uuid.NewString())
	mustOK(t, status, result)
	status, listing, _ := f.call(t, http.MethodGet, endpoint+"?pool_id="+catalog.DefaultModelPoolID, nil, "")
	mustOK(t, status, listing)
	if listing["pricing_pools"].([]any)[0].(map[string]any)["has_current_inherited_price"] != true {
		t.Fatal("live inherited price was not marked for an advance effective date", listing)
	}
	rows := listing["items"].([]any)
	if len(rows) != 2 || rows[0].(map[string]any)["values"].(map[string]any)["pricing_components"] != nil {
		t.Fatal("the model list should load independently of editable prices", rows)
	}
	status, listing, _ = f.call(t, http.MethodGet, endpoint+"?pool_id="+catalog.DefaultModelPoolID+"&price_summary=true&buyer_id="+child.Operator.ID, nil, "")
	mustOK(t, status, listing)
	for _, item := range listing["items"].([]any) {
		row := item.(map[string]any)
		summary := row["values"].(map[string]any)["price_summary"].(map[string]any)
		components := summary["components"].([]any)
		if row["id"] == partial {
			if summary["status"] != "missing" || len(components) != 0 {
				t.Fatal("incomplete official data was displayed as a usable price", summary)
			}
			continue
		}
		if summary["status"] != "inherited" || len(components) != 3 ||
			components[0].(map[string]any)["amount_atg"] != "400" || components[1].(map[string]any)["amount_atg"] != "1000" ||
			components[2].(map[string]any)["amount_atg"] != "0" {
			t.Fatal("preparing a buyer's prices did not use its own multiplier, including the zero cache rate", summary)
		}
	}
	status, _, _ = f.call(t, http.MethodGet, endpoint+"?pool_id="+catalog.DefaultModelPoolID+"&price_summary=true&buyer_id="+uuid.NewString(), nil, "")
	if status != http.StatusForbidden {
		t.Fatal("price summary accepted a buyer outside the seller's scope", status)
	}
	for _, id := range []string{complete, partial} {
		status, detail, _ := f.call(t, http.MethodGet, endpoint+"?model_id="+id, nil, "")
		mustOK(t, status, detail)
		row := detail["items"].([]any)[0].(map[string]any)["values"].(map[string]any)
		target := row["inherited_prices"].([]any)[0].(map[string]any)
		if target["available"] != (id == complete) || target["multiplier"] != "1.5" {
			t.Fatal("the official rate book was wrongly available or scaled", target)
		}
		if id == partial {
			continue
		}
		rule := target["price"].(map[string]any)["rule"].(map[string]any)
		got := map[string]string{}
		for _, raw := range rule["components"].([]any) {
			rate := raw.(map[string]any)
			got[rate["key"].(string)] = rate["rate"].(string)
		}
		if got["input"] != "300" || got["output"] != "750" || got["cache"] != "0" {
			t.Fatal("official USD rates were not converted to exact ATG rates", got)
		}
	}
}
