package portal

import (
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func opsModel(t *testing.T, p opsClient, pool, name string) string {
	t.Helper()
	return opsFind(t, p.previewAndApply(t, "model.batchCreate", gin.H{"pool_id": pool, "call_names": []string{name, name}}), "call_name", name)["model_id"].(string)
}

func opsOffer(t *testing.T, f *testApp, name string) {
	t.Helper()
	writeOfficialDirectoryOffer(t, f.a, modelpricing.DirectoryModel{Provider: "openai", ID: name, Source: "models.dev",
		InputModalities: []string{"text"}, OutputModalities: []string{"text"},
		Pricing: modelpricing.DirectoryPricing{Currency: "USD", Base: map[string]ledger.Decimal{"input": ledger.FromInt64(3), "output": ledger.FromInt64(5), "cache_read": ledger.Zero()}}})
}

func opsModelPrice(t *testing.T, p opsClient, id string) map[string]any {
	t.Helper()
	return p.ok(t, "price.get", gin.H{"model_id": id})
}

func opsAssertRate(t *testing.T, p opsClient, id, want string) {
	t.Helper()
	v := opsModelPrice(t, p, id)
	if v["price_status"] == "missing" {
		t.Fatal("unexpected missing rate", v)
	}
	h := opsFind(t, map[string]any{"items": v["components"]}, "component", "input")
	if h["per"] != "1000000" || h["amount_atg"] != want {
		t.Fatal("unexpected price", h)
	}
}

func opsBinding(id string, supplier any, v int) gin.H {
	return gin.H{"model_id": id, "expected_version": v, "strategy": "priority", "bindings": []gin.H{{"supplier_model_id": supplier, "enabled": true}}}
}

func opsModelSource(t *testing.T, p opsClient, name string) (string, string) {
	t.Helper()
	// Static catalog and pricing checks must neither depend on public DNS nor probe the supplier.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected supplier request during setup: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(upstream.Close)
	conn := gin.H{"name": "Routes", "adapter": "openai", "base_url": upstream.URL, "api_key": "mock-test-key-123456789"}
	r := p.previewAndApply(t, "supplierModel.batchSave", gin.H{"new_connection": conn, "models": []gin.H{opsSupplierRow(name)}})
	return r["connection_id"].(string), opsFind(t, r, "model", name)["id"].(string)
}

func opsManualPrice(rate string) gin.H {
	items := []catalog.ComponentRate{}
	for _, m := range modelruntime.DefaultBilling(modelruntime.Chat).Components(modelruntime.Chat) {
		items = append(items, catalog.ComponentRate{Key: m.Key, Unit: m.Unit, Per: m.Per, Rate: rate})
	}
	return gin.H{"components": items}
}

func TestPostgresOperationsCatalogFromRoutingToSale(t *testing.T) {
	f, p, a := opsRetail(t)
	m := createPartnerChannel(t, f)
	name := "gpt-ops-chat"
	pool, second := opsPool(t, p, "Shared"), opsPool(t, p, "Other")
	mult := gin.H{"pool_id": pool, "multiplier": "0.75", "expected_version": 0}
	p.ok(t, "price.setPoolMultiplier", mult)
	p.call(t, "price.setPoolMultiplier", mult, 409)
	first, other := opsModel(t, p, pool, name), opsModel(t, p, second, name)
	if first == other {
		t.Fatal("crossed pools")
	}
	opsOffer(t, f, name)
	conn, sid := opsModelSource(t, p, name)
	route := opsBinding(first, sid, 0)
	p.previewAndApply(t, "route.save", route)
	ref := gin.H{"model_id": first}
	if p.ok(t, "route.get", gin.H{"model_id": other})["version"] != float64(0) {
		t.Fatal("crossed scope")
	}
	opsFind(t, p.ok(t, "route.list", gin.H{"pool_id": pool}), "model_id", first)
	del := gin.H{"connection_id": conn}
	del["confirmation_token"] = p.ok(t, "supplier.previewDelete", del)["confirmation_token"]
	route["strategy"], route["expected_version"] = "lowest_latency", 1
	p.ok(t, "route.save", route)
	if v := p.ok(t, "route.get", ref); v["strategy"] != "lowest_latency" || v["version"] != float64(2) {
		t.Fatal(v)
	}
	p.call(t, "supplier.delete", del, 409)
	v := p.ok(t, "model.get", ref)
	if v["capability_mode"] != "route" || len(v["operations"].([]any)) != 2 {
		t.Fatal(v)
	}
	v = p.previewAndApply(t, "model.update", gin.H{"model_id": first, "expected_version": v["version"], "capability_mode": "manual", "operations": []string{"chat"}, "forwarding": "standard"})
	if v["effective_forwarding"] != "standard" || v["capability_mode"] != "manual" {
		t.Fatal(v)
	}
	opsAssertRate(t, p, first, "225")
	listing := p.ok(t, "price.list", gin.H{"pool_id": pool, "price_status": "inherited"})
	opsFind(t, listing, "model_id", first)
	enable := gin.H{"model_id": first, "enabled": true, "expected_version": v["version"]}
	p.previewAndApply(t, "model.setEnabled", enable)
	p.ok(t, "pool.setAuthorization", gin.H{"pool_id": pool, "expected_version": 0, "enabled": true, "buyer_id": a.space})
	a.ok(t, "pool.setListing", gin.H{"pool_id": pool, "expected_version": 0, "enabled": true})
	f.opsSQL(t, "UPDATE organization_operator_statuses SET model_usage=true WHERE operator_id IN ?", []string{p.space, a.space})
	if card := a.ok(t, "model.check", ref); card["forwarding"] != nil || card["route_version"] != nil || card["configured"] != true || card["verification"] != "not_probed" {
		t.Fatal(card)
	}
	verified := a.ok(t, "pool.check", gin.H{"pool_id": pool})
	if verified["ready_count"] != float64(1) || verified["sale_count"] != float64(1) {
		t.Fatal(verified)
	}
	opsFind(t, a.ok(t, "model.list", gin.H{"pool_id": pool, "view": "sale"}), "model_id", first)
	opsAssertRate(t, a, first, "225")
	plan := gin.H{"pool_id": pool, "expected_version": 1, "multiplier": "0.9", "effective_at": time.Now().UTC().Add(24 * time.Hour), "allowed_affected_operator_ids": []string{a.space}}
	plan["dry_run"] = true
	preview := p.ok(t, "price.setPoolMultiplier", plan)
	if preview["plan_id"] != nil || preview["operation_id"] != nil || preview["price_version"] != float64(1) {
		t.Fatal("tentative price id in preview")
	}
	entry := opsFind(t, preview, "model_id", first)
	for field, want := range map[string]string{"previous_components": "225", "components": "270"} {
		rate := opsFind(t, map[string]any{"items": entry[field]}, "component", "input")
		if rate["amount_atg"] != want {
			t.Fatal(field, rate)
		}
	}
	delete(plan, "dry_run")
	opsAssertRate(t, p, first, "225")
	scheduled := p.ok(t, "price.setPoolMultiplier", plan)
	if scheduled["plan_id"] == nil {
		t.Fatal("missing plan")
	}
	p.ok(t, "pool.setAuthorization", gin.H{"pool_id": pool, "buyer_id": m, "enabled": true, "expected_version": 0})
	audit := p.ok(t, "audit.get", gin.H{"operation_id": scheduled["operation_id"]})
	if audit["plans"].([]any)[0].(map[string]any)["error_code"] != "impact_out_of_scope" {
		t.Fatal(audit)
	}
	status := p.ok(t, "pool.get", gin.H{"pool_id": pool})
	if status["next_multiplier"] != nil || status["multiplier"] != "0.75" {
		t.Fatal(status)
	}
	model := opsModel(t, p, pool, "new-member")
	for method, params := range map[string]gin.H{"price.setPoolMultiplier": plan, "model.setEnabled": {"model_id": model, "enabled": true, "expected_version": 1}, "route.save": route, "supplier.delete": del} {
		params["allowed_affected_operator_ids"] = []string{a.space}
		if r := p.call(t, method, params, 409); r["code"] != "impact_out_of_scope" {
			t.Fatal(method, r)
		}
	}
	seenMessages := map[any]bool{}
	for _, language := range operationLocales {
		tool := p
		tool.language = language
		failure := tool.call(t, "price.setPoolMultiplier", plan, 409)
		if failure["code"] != "impact_out_of_scope" || failure["message"] == nil || seenMessages[failure["message"]] {
			t.Fatalf("missing localized impact error for %s", language)
		}
		seenMessages[failure["message"]] = true
	}
	opsAssertRate(t, p, first, "225")
	p.previewAndApply(t, "model.archive", gin.H{"model_id": other, "expected_version": 0})
	p.call(t, "model.batchCreate", gin.H{"pool_id": second, "call_names": []string{name}}, 409)
	opsFind(t, p.ok(t, "model.list", gin.H{"state": "archived"}), "model_id", other)
	p.previewAndApply(t, "model.restore", gin.H{"model_id": other, "expected_version": 1})
	if v := p.ok(t, "model.get", gin.H{"model_id": other}); v["enabled"] != false || v["archive_version"] != float64(2) {
		t.Fatal(v)
	}
}

func TestPostgresOperationsModelPriceAndFollow(t *testing.T) {
	f, p := setupOperations(t)
	pool := opsPool(t, p, "Books")
	p.ok(t, "price.setPoolMultiplier", gin.H{"pool_id": pool, "expected_version": 0, "multiplier": "0.75"})
	model := opsModel(t, p, pool, "test-meter")
	p.ok(t, "model.update", gin.H{"model_id": model, "expected_version": 1, "capability_mode": "manual", "operations": []string{"chat"}})
	price := opsModelPrice(t, p, model)
	first := gin.H{"model_id": model, "expected_version": price["price_version"], "price": opsManualPrice("180")}
	p.previewAndApply(t, "price.setModel", first)
	opsAssertRate(t, p, model, "180")
	p.call(t, "price.setModel", first, 409)
	p.call(t, "price.followPool", gin.H{"model_id": model, "expected_version": opsModelPrice(t, p, model)["price_version"]}, 409)
	opsAssertRate(t, p, model, "180")
	const ref = "gpt-ops-offer"
	opsOffer(t, f, ref)
	_, sid := opsModelSource(t, p, ref)
	p.ok(t, "route.save", opsBinding(model, sid, 0))
	opsCheck(t, f.a.RefreshOfficialPoolPrices(t.Context()))
	opsAssertRate(t, p, model, "180")
	revision := opsModelPrice(t, p, model)["price_version"]
	at := time.Now().UTC().Add(time.Hour)
	followed := p.previewAndApply(t, "price.followPool", gin.H{"model_id": model, "expected_version": revision, "effective_at": at})
	if followed["plan_id"] == nil || followed["status"] != "scheduled" {
		t.Fatal(followed)
	}
	cat := f.a.Catalog
	priceAt := func(id string, at time.Time) catalog.ResolvedPrice {
		t.Helper()
		price, e := (catalog.PriceResolver{Source: cat}).Resolve(t.Context(), cat.ServiceScope(), id, at)
		opsCheck(t, e)
		return price
	}
	published, e := priceAt(model, at.Add(time.Minute)).DisplayRule()
	opsCheck(t, e)
	if published.Components[0].Rate != "225" {
		t.Fatal(published)
	}
	opsAssertRate(t, p, model, "180")
	limited := f.issueOps(t, p.space, "price.setModel")
	add := func(name string, ops []string, bill modelruntime.BillingProfile) string {
		t.Helper()
		id := opsModel(t, p, pool, name)
		p.ok(t, "model.update", gin.H{"model_id": id, "expected_version": 1, "capability_mode": "manual", "operations": ops})
		meters := []catalog.ComponentRate{}
		for _, meter := range bill.Components(modelruntime.Operation(ops[0])) {
			rate := "100"
			if meter.Unit == "image" {
				rate = "6"
			}
			meters = append(meters, catalog.ComponentRate{Key: meter.Key, Rate: rate, Unit: meter.Unit, Per: meter.Per})
		}
		book := gin.H{"components": meters}
		if ops[0] == "chat" {
			book["context_tiers"] = []gin.H{{"above_input_tokens": 100, "rates": gin.H{"input": "200"}}}
		}
		in := gin.H{"model_id": id, "expected_version": opsModelPrice(t, p, id)["price_version"], "billing": bill, "operations": ops}
		limited.call(t, "price.setModel", in, 403)
		if ops[0] == "chat" {
			p.ok(t, "price.setModel", in)
			in["expected_version"] = opsModelPrice(t, p, id)["price_version"]
		}
		in["price"] = book
		composite := f.issueOps(t, p.space, "model.update", "price.setModel", "audit.get")
		repeat := uuid.NewString()
		save := composite.call(t, "price.setModel", in, 200, repeat)
		record := gin.H{"operation_id": save["operation_id"]}
		status, out, _ := f.call(t, "POST", "/v1/operators/"+p.space+"/operation-keys", gin.H{"action": "edit", "key_id": composite.id, "expected_version": 1, "name": "prices only", "methods": []string{"price.setModel", "audit.get"}}, "")
		mustOK(t, status, out)
		composite.call(t, "price.setModel", in, 403, repeat)
		status, out, _ = f.call(t, "POST", "/v1/operators/"+p.space+"/operation-keys", gin.H{"action": "edit", "key_id": composite.id, "expected_version": 2, "name": "audit only", "methods": []string{"audit.get"}}, "")
		mustOK(t, status, out)
		if event := composite.ok(t, "audit.get", record); event["summary"].(map[string]any)["changes"] != nil {
			t.Fatal("withdrawn grant exposed details")
		}
		return id
	}
	img := modelruntime.BillingProfile{Input: []modelruntime.BillingItem{{Modality: "text", Template: "tokens"}, {Modality: "image", Template: "images"}}, Output: []modelruntime.BillingItem{{Modality: "image", Template: "images"}}}
	ii := add("meter-image", []string{"image_generation", "image_edit"}, img)
	charge, e := priceAt(ii, time.Now()).ChargeUsage(&img, map[string]string{"input_text_tokens": "100", "cache_text": "0", "input_image_images": "1", "output_image_images": "2"}, modelruntime.Usage{})
	opsCheck(t, e)
	if charge.Cmp(big.NewRat(1801, 100)) != 0 {
		t.Fatal(charge)
	}
	text := modelruntime.DefaultBilling(modelruntime.Chat)
	text.Input[0].CacheWrite = []string{"all", "5m", "1h"}
	ti := add("meter-text", []string{"chat", "responses"}, text)
	for _, n := range []int64{99, 100, 101} {
		tokens := strconv.FormatInt(n, 10)
		value, e := priceAt(ti, time.Now()).ChargeUsage(&text, map[string]string{"input": tokens, "cache": "0", "output": "0", "cache_write": "0", "cache_write_5m": "0", "cache_write_1h": "0"}, modelruntime.Usage{InputTokens: tokens})
		opsCheck(t, e)
		rate := int64(100)
		if n > 100 {
			rate = 200
		}
		if value.Cmp(big.NewRat(n*rate, 1000000)) != 0 {
			t.Fatal(n, value)
		}
	}
}
