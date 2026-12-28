package portal

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

// Use one real operator workflow, from a fresh supplier connection to the
// customer API and the CSV downloaded with the original operator key.
// Only the provider, mail delivery and initial operating permissions are fixtures.
func TestPostgresOperationsLaunchAndRequestExports(t *testing.T) {
	f, p, oem := opsRetail(t)
	other := f.issueOps(t, createPartnerChannel(t, f))
	restricted := f.issueOps(t, p.space, "export.preview", "export.create", "export.get", "export.list", "export.download")
	f.opsSQL(t, "UPDATE organization_operator_statuses SET model_usage=true WHERE operator_id IN ?", []string{p.space, oem.space})
	const name = "gpt-ops-chat"
	const providerKey = "isolated-ops-launch-test-only"
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+providerKey {
			t.Error("provider credential mismatch")
			w.WriteHeader(401)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprintf(w, `{"data":[{"id":%q,"supported_operations":["chat"]}]}`, name)
		case "/v1/chat/completions":
			var body struct {
				Model string `json:"model"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != name {
				t.Error("wrong model")
				w.WriteHeader(400)
				return
			}
			calls.Add(1)
			fmt.Fprintf(w, `{"id":"ops-acceptance","object":"chat.completion","created":123,"model":%q,"choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":3,"total_tokens":11}}`, name)
		default:
			t.Error("unexpected upstream path", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(server.Close)

	conn := p.previewAndApply(t, "supplier.create", gin.H{"name": "Launch", "adapter": "openai", "base_url": server.URL, "api_key": providerKey})
	id := conn["connection_id"]
	probe := gin.H{"connection_id": id, "expected_version": conn["version"], "expected_credential_version": conn["credential_version"]}
	directory := p.ok(t, "supplier.discover", probe)
	if directory["status"] != "discovered" || directory["count"] != float64(1) {
		t.Fatal("model discovery")
	}
	candidate := opsFind(t, p.ok(t, "supplierModel.list", gin.H{"connection_id": id, "view": "candidates"}), "model", name)
	probe["candidate_id"], probe["operation"], probe["expected_revision"] = candidate["candidate_id"], "chat", directory["revision"]
	if v := p.ok(t, "supplier.verify", probe); v["status"] != "verified" || v["http_status"] != float64(200) {
		t.Fatal("model verification", v)
	}
	saved := p.previewAndApply(t, "supplierModel.batchSave", gin.H{"connection_id": id, "models": []gin.H{{"model": name, "adapter": "openai", "operations": []string{"chat"}}}, "expected_version": conn["version"]})
	upstream := opsFind(t, saved, "model", name)["id"]
	group := p.previewAndApply(t, "group.create", gin.H{"name": "Launch"})["group_id"]
	p.previewAndApply(t, "group.updateNames", gin.H{"group_id": group, "expected_version": 1, "names": gin.H{"zh": "演示分组", "en": "Example"}})
	pool := p.previewAndApply(t, "pool.create", gin.H{"name": "Launch", "group_id": group, "description": "Source", "forwarding": "direct"})["pool_id"].(string)
	p.previewAndApply(t, "pool.updateDescriptions", gin.H{"pool_id": pool, "expected_version": 1, "descriptions": gin.H{"zh": "演示说明", "en": "Example pool"}})
	opsOffer(t, f, name)
	p.previewAndApply(t, "price.setPoolMultiplier", gin.H{"pool_id": pool, "multiplier": "0.75", "expected_version": 0})
	model := opsModel(t, p, pool, name)
	p.previewAndApply(t, "route.save", opsBinding(model, upstream, 0))
	ref := gin.H{"model_id": model}
	state := p.ok(t, "model.get", ref)
	p.previewAndApply(t, "model.setEnabled", gin.H{"model_id": model, "expected_version": state["version"], "enabled": true})
	opsAssertRate(t, p, model, "225")
	guard := opsBinding(model, upstream, 1)
	price := p.ok(t, "price.get", ref)
	guard["keep_price_version"] = 0
	p.call(t, "route.save", guard, 409)
	guard["keep_price_version"] = price["price_version"]
	p.previewAndApply(t, "route.save", guard)
	if after := p.ok(t, "price.get", ref); after["price_version"] != price["price_version"] {
		t.Fatal("route-only write changed the price")
	}
	sale := gin.H{"pool_id": pool, "locale": "zh"}
	oem.call(t, "pool.get", sale, 404)
	p.previewAndApply(t, "pool.setAuthorization", gin.H{"pool_id": pool, "buyer_id": oem.space, "expected_version": 0, "enabled": true})
	oem.previewAndApply(t, "pool.setListing", gin.H{"pool_id": pool, "expected_version": 0, "enabled": true})
	other.call(t, "pool.get", sale, 404)
	card := oem.ok(t, "pool.get", sale)
	if card["display_group_name"] != "演示分组" || card["display_description"] != "演示说明" || card["listing_enabled"] != true {
		t.Fatal("OEM catalog", card)
	}
	opsFind(t, oem.ok(t, "model.list", gin.H{"pool_id": pool, "view": "sale"}), "model_id", model)
	if calls.Load() != 1 {
		t.Fatal("configuration triggered an extra inference")
	}

	p.ok(t, "supply.register", opsFunds(oem.space, "100", "test-funding"))
	buyer := oem.register(t, "launch@example.test", "").Customer.ID
	oem.previewAndApply(t, "gift.issue", gin.H{"customer_id": buyer, "kind": "gift", "quantity": "10", "reason": "acceptance"})
	oem.stock(t, "90", "0")
	key, err := f.a.Usage.CreateKey(t.Context(), buyer, uuid.NewString(), usage.KeyInput{Name: "Launch", PoolID: pool, Period: ledger.Month, Timezone: "UTC"})
	opsCheck(t, err)
	if p.ok(t, "pool.get", sale)["active_key_count"] != float64(1) || oem.ok(t, "pool.get", sale)["active_key_count"] != nil {
		t.Fatal("pool key impact missing or exposed outside platform")
	}
	call := openCall(t, f, "")
	if list := call("GET", "/v1/models", key.Secret, "", nil, 200)["data"].([]any); len(list) != 1 || list[0].(map[string]any)["id"] != name {
		t.Fatal("customer catalog mismatch")
	}
	payload := gin.H{"model": name, "messages": []gin.H{{"role": "user", "content": "OK"}}, "max_tokens": 20}
	call("POST", "/v1/chat/completions", key.Secret, uuid.NewString(), payload, 200)
	records := call("GET", "/v1/usage", key.Secret, "", nil, 200)["items"].([]any)
	if len(records) != 1 || calls.Load() != 2 {
		t.Fatal("probe and billable calls must be separated")
	}
	const charged = "0.002925" // 8 x 225/M + 3 x 375/M
	if records[0].(map[string]any)["net_charged_atg"] != charged {
		t.Fatal("customer debit", records)
	}
	if balance := call("GET", "/v1/balance", key.Secret, "", nil, 200); balance["account_available_atg"] != "9.997075" {
		t.Fatal("unexpected balance", balance)
	}
	budget, err := f.a.Usage.KeyBudget(t.Context(), nil, key.Key, time.Now())
	opsCheck(t, err)
	if budget.SpentATG.String() != charged || budget.HeldATG.Sign() != 0 {
		t.Fatal("usage hold or charge mismatch", budget)
	}
	oem.stock(t, "90", "0")
	checkLaunchedRequestExport(t, f, p, oem, other, restricted, buyer, charged)
	requestID := records[0].(map[string]any)["model_request_id"].(string)
	if data, _ := json.Marshal(records); bytes.Contains(data, []byte("attempts")) || bytes.Contains(data, []byte("upstream_id")) {
		t.Fatal("technical fields in customer usage")
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	for _, suffix := range []string{"?q=" + requestID, "?record=" + requestID} {
		status, page, _ := f.call(t, "GET", "/v1/operators/"+p.space+"/requests"+suffix, nil, "")
		mustOK(t, status, page)
		data, _ := json.Marshal(page)
		if bytes.Contains(data, []byte(providerKey)) || bytes.Contains(data, []byte(server.URL)) {
			t.Fatal("attempt leaked credentials or endpoint")
		}
		detail := suffix == "?record="+requestID
		if bytes.Contains(data, []byte(`"attempts":`)) != detail || detail && (!bytes.Contains(data, []byte(`"wire":"openai_chat"`)) || !bytes.Contains(data, []byte(`"direct":true`))) {
			t.Fatalf("unexpected technical projection %s", data)
		}
	}

	// Removing an active listing requires notice. Advance only the fixture's
	// catalog clock, then apply the real scheduled change.
	now := time.Now().UTC()
	f.a.CatalogChanges.Now = func() time.Time { return now }
	advance := func() {
		now = now.Add(11 * time.Minute)
		for range 4 {
			_, e := f.a.CatalogChanges.Run(t.Context(), 20)
			opsCheck(t, e)
		}
	}
	oem.previewAndApply(t, "pool.setListing", gin.H{"pool_id": pool, "expected_version": 1, "enabled": false, "effective_at": now.Add(10 * time.Minute)})
	advance()
	if len(call("GET", "/v1/models", key.Secret, "", nil, 200)["data"].([]any)) != 0 {
		t.Fatal("delisted pool visible")
	}
	p.previewAndApply(t, "pool.setAuthorization", gin.H{"pool_id": pool, "buyer_id": oem.space, "expected_version": 1, "enabled": false, "effective_at": now.Add(10 * time.Minute)})
	advance()
	oem.call(t, "pool.get", sale, 404)
	del := gin.H{"connection_id": id}
	del["confirmation_token"] = p.ok(t, "supplier.previewDelete", del)["confirmation_token"]
	p.ok(t, "supplier.delete", del)
	p.call(t, "supplierModel.get", gin.H{"supplier_model_id": upstream}, 404)
	if calls.Load() != 2 || len(call("GET", "/v1/usage", key.Secret, "", nil, 200)["items"].([]any)) != 1 {
		t.Fatal("cleanup changed request history")
	}
}

func checkLaunchedRequestExport(t *testing.T, f *testApp, p, oem, other, restricted opsClient, buyer, charged string) {
	t.Helper()
	now := time.Now().UTC()
	q := gin.H{"kind": "requests", "from": now.Add(-time.Hour), "to": now.Add(time.Minute)}
	local := gin.H{"kind": "requests", "from": q["from"], "to": q["to"], "filter": gin.H{"subject_id": oem.space}}
	outside := gin.H{"kind": "requests", "from": q["from"], "to": q["to"], "filter": gin.H{"subject_id": other.space}}
	for _, item := range []struct {
		c     opsClient
		query gin.H
		scope string
		count int
	}{
		{p, q, "platform", 1}, {p, local, "subject", 1}, {p, outside, "subject", 0}, {restricted, q, "self", 0}, {oem, q, "self", 1}, {other, q, "self", 0},
	} {
		got := item.c.ok(t, "export.preview", item.query)
		if got["request_scope"] != item.scope || got["record_count"] != float64(item.count) || got["request_count"] != got["record_count"] || got["row_count"] != float64(item.count) || got["can_export"] != (item.count > 0) {
			t.Fatal("incorrect request scope", got)
		}
	}
	for _, method := range []string{"export.preview", "export.create"} {
		restricted.call(t, method, local, 403)
		other.call(t, method, local, 403)
		oem.call(t, method, outside, 403)
		p.call(t, method, gin.H{"kind": "requests", "from": q["from"], "to": q["to"], "filter": gin.H{"provider": "unsupported"}}, 400)
	}
	request := opsFind(t, p.ok(t, "request.list", nil), "customer_id", buyer)
	if request["operator_id"] != oem.space || request["net_charged_atg"] != charged {
		t.Fatal("audit mismatch")
	}
	key := uuid.NewString()
	global := p.call(t, "export.create", q, 200, key)
	single := p.ok(t, "export.create", local)
	own := oem.ok(t, "export.create", q)
	jobs, e := f.a.Operations.RunExports(t.Context(), 6)
	if e != nil || len(jobs) != 3 {
		t.Fatal("generation", e)
	}
	for _, item := range []struct {
		c     opsClient
		job   map[string]any
		scope string
	}{{p, global, "platform"}, {p, single, "subject"}, {oem, own, "self"}} {
		arg := gin.H{"export_id": item.job["export_id"]}
		meta := item.c.ok(t, "export.get", arg)
		if meta["state"] != "ready" || meta["row_count"] != float64(1) || meta["request_scope"] != item.scope || item.job["request_scope"] != item.scope {
			t.Fatal("task metadata", meta)
		}
		file := item.c.ok(t, "export.download", arg)["bytes"].([]byte)
		digest := sha256.Sum256(file)
		if meta["sha256"] != hex.EncodeToString(digest[:]) {
			t.Fatal("CSV checksum")
		}
		rows, e := csv.NewReader(bytes.NewReader(file)).ReadAll()
		if e != nil || len(rows) != 2 || rows[1][2] != oem.space || rows[1][4] != buyer || rows[1][10] != charged || rows[1][len(rows[1])-1] != request["id"] {
			t.Fatal("download differs from audit", rows, e)
		}
		if (rows[1][3] == "Synthetic user") != (item.scope == "self") {
			t.Fatal("customer label scope")
		}
	}
	// Remove the request grant without replacing the operator key. Even a
	// receipt replay, the history list and an already queued job reauthorize.
	p.ok(t, "export.create", local)
	f.opsSQL(t, `UPDATE portal_operation_keys SET methods=methods-'request.list',version=version+1 WHERE id=?`, p.id)
	p.call(t, "export.create", q, 403, key)
	arg := gin.H{"export_id": global["export_id"]}
	p.call(t, "export.get", arg, 403)
	p.call(t, "export.download", arg, 403)
	if item := opsFind(t, p.ok(t, "export.list", nil), "id", global["export_id"]); item["state"] != "forbidden" || item["request_scope"] != nil || item["sha256"] != nil {
		t.Fatal("history scope")
	}
	jobs, e = f.a.Operations.RunExports(t.Context(), 6)
	if e != nil || len(jobs) != 1 || jobs[0].ErrorCode != "forbidden" {
		t.Fatal("worker grant check", e)
	}
}
