package portal

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tidwall/gjson"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

func TestUnsupportedConversionReportsParameterOnly(t *testing.T) {
	input, err := modelruntime.DecodeProtocol("input", modelruntime.Messages, []byte(`{"model":"public","messages":[{"role":"user","content":"hello"}],"max_tokens":20,"unsupported_beta":"do_not_echo"}`))
	if err != nil {
		t.Fatal(err)
	}
	projected, err := modelruntime.MessagesForOperation(input, modelruntime.Chat)
	if err != nil || projected.SupportsProtocolFor("openai") || !projected.SupportsProtocolFor("anthropic") {
		t.Fatal("unsafe projection", err)
	}
	for _, messages := range []bool{true, false} {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest("POST", "/v1/messages", nil)
		c.Set(messagesModelAPI, messages)
		handleError(c, projected.ConversionError())
		got := rec.Body.String()
		if rec.Code != 400 || !strings.Contains(got, "[unsupported_beta]") || strings.Contains(got, "do_not_echo") || (!messages && gjson.Get(got, "error.param").String() != "unsupported_beta") {
			t.Fatal(got)
		}
	}
}

// Use the call names from the incidents only in these fixtures. All traffic
// stays on loopback. The prices are intentionally simple, independent of
// the live directory: 6 per picture and 0.001 per measured text token.
func (f *testApp) incidentModel(t *testing.T, alias, origin string, media bool) {
	t.Helper()
	ctx, c, owner := t.Context(), f.a.Catalog, f.a.Installation.OperatorID
	ops := []modelruntime.Operation{modelruntime.Chat}
	profile := modelruntime.DefaultBilling(modelruntime.Chat)
	if media {
		ops = []modelruntime.Operation{modelruntime.Image, modelruntime.ImageEdit}
		profile = modelruntime.BillingProfile{
			Input:  []modelruntime.BillingItem{{Modality: "text", Template: "tokens"}, {Modality: "image", Template: "images"}},
			Output: []modelruntime.BillingItem{{Modality: "image", Template: "images"}, {Modality: "text", Template: "tokens"}},
		}
	}
	m := catalog.PublicModel{ID: alias, Identity: alias, CallName: alias, PoolID: catalog.DefaultModelPoolID, Forwarding: catalog.ForwardDirect, Billing: map[modelruntime.Operation]modelruntime.BillingProfile{}}
	endpoints := map[modelruntime.Operation]string{}
	for _, op := range ops {
		m.Capabilities = append(m.Capabilities, profile.Capability(op, false))
		m.Billing[op] = profile
		endpoints[op] = origin + map[modelruntime.Operation]string{modelruntime.Chat: "/v1/chat/completions", modelruntime.Image: "/v1/images/generations", modelruntime.ImageEdit: "/v1/images/edits"}[op]
	}
	if err := c.SavePublicModel(ctx, owner, m, 0); err != nil {
		t.Fatal(err)
	}
	provider, credential := uuid.NewString(), uuid.NewString()
	if _, err := c.SaveCredential(ctx, owner, credential, provider, "Synthetic "+alias, "fixture-provider-key", true, 0); err != nil {
		t.Fatal(err)
	}
	if err := c.SaveUpstream(ctx, owner, catalog.UpstreamModel{
		ID: uuid.NewString(), PublicModelID: alias, Identity: alias, ProviderID: provider, Provider: "openai", Model: "wire-" + alias,
		CredentialID: credential, Endpoints: endpoints, ProviderBaseURL: origin + "/v1", Capabilities: m.Capabilities, Enabled: true, Healthy: true,
	}, 0); err != nil {
		t.Fatal(err)
	}
	if err := c.SetPublicModelEnabled(ctx, owner, alias, true, 1); err != nil {
		t.Fatal(err)
	}
	if err := c.SetListing(ctx, owner, alias, true, 0); err != nil {
		t.Fatal(err)
	}
	rule := catalog.PriceRule{Mode: "manual"}
	for _, meter := range profile.Components(ops[0]) {
		amount := "0.001"
		if meter.Unit == "image" {
			amount = "6"
		}
		rule.Components = append(rule.Components, catalog.ComponentRate{Key: meter.Key, Unit: meter.Unit, Rate: amount, Per: "1"})
	}
	if err := c.PublishPrice(ctx, owner, catalog.PriceVersion{ID: uuid.NewString(), Scope: catalog.PriceScope{Kind: "retail", SellerID: owner}, ModelID: alias, Layer: "regular", EffectiveAt: time.Now().Add(-time.Hour), Published: true, NoticeID: "synthetic", Rule: rule}); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresIncidentWireAndBilling(t *testing.T) {
	f := setupPortal(t)
	var received atomic.Int32
	const function = `{"id":"local-1","type":"function","function":{"name":"clock","arguments":"{}"}}`
	const picture = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	// A supplier URL must resolve to an actual picture. A broken link is
	// never passed through to a customer or counted as a delivered image.
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Api-Key") != "" {
			t.Error("credential forwarded to media host")
		}
		if r.URL.Path != "/one.png" {
			http.NotFound(w, r)
			return
		}
		raw, _ := base64.StdEncoding.DecodeString(picture)
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(raw)
	}))
	t.Cleanup(cdn.Close)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		raw, err := io.ReadAll(r.Body)
		if err != nil || r.Header.Get("Authorization") != "Bearer fixture-provider-key" || !strings.HasPrefix(gjson.GetBytes(raw, "model").Str, "wire-") {
			t.Error("unexpected upstream identity")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/chat/completions":
			if gjson.GetBytes(raw, "tools.0.function.parameters.required").Raw != "[]" || !gjson.GetBytes(raw, "vendor_flag.keep").Bool() {
				t.Error("function schema or vendor flag lost")
			}
			if gjson.GetBytes(raw, "messages.#").Int() == 1 {
				fmt.Fprintf(w, `{"id":"chat-1","choices":[{"message":{"role":"assistant","content":null,"tool_calls":[%s]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":12,"completion_tokens":5,"total_tokens":17}}`, function)
			} else {
				if gjson.GetBytes(raw, "messages.2.tool_call_id").Str != "local-1" || gjson.GetBytes(raw, "messages.2.content").Str != "09:00" || gjson.GetBytes(raw, "messages.1.tool_calls.0.id").Str != "local-1" {
					t.Error("incomplete tool result")
				}
				fmt.Fprint(w, `{"id":"chat-2","choices":[{"message":{"role":"assistant","content":"09:00"},"finish_reason":"stop"}],"usage":{"prompt_tokens":20,"completion_tokens":3,"total_tokens":23}}`)
			}
		case "/v1/images/generations", "/v1/images/edits":
			switch gjson.GetBytes(raw, "prompt").Str {
			case "link":
				fmt.Fprintf(w, `{"data":[{"url":%q}]}`, cdn.URL+"/one.png")
			case "missing":
				fmt.Fprintf(w, `{"data":[{"url":%q}]}`, cdn.URL+"/missing.png")
			case "base64":
				fmt.Fprintf(w, `{"data":[{"b64_json":%q}]}`, picture)
			case "edit":
				if r.URL.Path != "/v1/images/edits" || gjson.GetBytes(raw, "images.0.image").Str != picture {
					t.Error("image not forwarded")
				}
				fmt.Fprintf(w, `{"data":[{"b64_json":%q}],"usage":{"input_tokens":310,"input_tokens_details":{"image_tokens":300,"text_tokens":10},"output_tokens":801,"output_tokens_details":{"image_tokens":800,"text_tokens":1},"total_tokens":1111}}`, picture)
			case "failed":
				w.WriteHeader(502)
				fmt.Fprint(w, `{"error":{"message":"synthetic failure"}}`)
			default:
				t.Error("unexpected prompt")
			}
		default:
			t.Error("wrong supplier path", r.URL.Path)
		}
	}))
	defer server.Close()
	textModels := []string{"gpt-5.6-sol", "claude-sonnet-5-5", "gpt-5.6-terra", "gpt-6.2-sol"}
	images := []string{"gpt-image-2", "gpt-image-2.5", "gpt-image-2.5-flare", "gpt-image-2.5-sunburst", "gpt-image-2.6", "gpt-image-2.6-flare", "gpt-image-2.6-sunburst"}
	for _, alias := range textModels {
		f.incidentModel(t, alias, server.URL, false)
	}
	for _, alias := range images {
		f.incidentModel(t, alias, server.URL, true)
	}
	customer, secret := f.modelTaskClient(t, "usage-replay@example.test")
	op := f.a.Installation.OperatorID
	if _, err := f.a.Ledger.IssueCredit(t.Context(), nil, ledger.CreditInput{ActorID: f.a.Installation.OwnerStaffID, OperatorID: op, CustomerID: customer, BusinessKey: uuid.NewString(), SourceID: uuid.NewString(), Amount: ledger.FromInt64(1000), Kind: "manual_gift", Reason: "synthetic regression"}); err != nil {
		t.Fatal(err)
	}
	key, err := f.a.Usage.AuthenticateKey(t.Context(), f.a.Installation.BrandID, secret)
	if err != nil {
		t.Fatal(err)
	}
	balance := func(t *testing.T) ledger.Decimal {
		assets, e := f.a.Ledger.CustomerAssetSummary(t.Context(), nil, op, customer, time.Now())
		if e != nil || assets.HeldATG.Sign() != 0 {
			t.Fatal("customer held", assets.HeldATG, e)
		}
		return assets.AvailableATG
	}
	initial := balance(t)
	var spent ledger.Decimal
	call := func(t *testing.T, path string, body map[string]any, wantCharge string, status int) []byte {
		t.Helper()
		wire, _ := json.Marshal(body)
		id := uuid.NewString()
		before := received.Load()
		req, e := http.NewRequestWithContext(t.Context(), "POST", f.server.URL+path, bytes.NewReader(wire))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+secret)
		req.Header.Set("Idempotency-Key", id)
		res, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		reply, e := io.ReadAll(res.Body)
		if e != nil || res.StatusCode != status || received.Load() != before+1 {
			t.Fatalf("http %d, calls=%d (%s), %v", res.StatusCode, received.Load()-before, reply, e)
		}
		var row usage.Request
		if e = f.a.DB.Where("id=?", res.Header.Get("X-TokenHub-Request-ID")).Take(&row).Error; e != nil {
			t.Fatal(e)
		}
		desired := "completed"
		if status != 200 {
			desired = "failed"
		}
		charge := ledger.MustDecimal(wantCharge)
		if row.Status != desired || row.ChargedATG.Cmp(charge) != 0 || row.CompletedAt == nil || row.KeyID != key.ID {
			t.Fatalf("request %s %s cost %s, want %s", row.Status, row.Reason, row.ChargedATG, charge)
		}
		spent = spent.Add(charge)
		budget, e := f.a.Usage.KeyBudget(t.Context(), nil, key, time.Time{})
		if e != nil || budget.HeldATG.Sign() != 0 || budget.SpentATG.Cmp(spent) != 0 || balance(t).Cmp(initial.Sub(spent)) != 0 {
			t.Fatalf("spent=%s key=%+v %v", spent, budget, e)
		}
		t.Logf("op=%s state=%s reserved=%s charged=%s account+key held=0 reason=%s", row.Operation, row.Status, row.EstimateATG, row.ChargedATG, row.Reason)
		return reply
	}
	for _, alias := range textModels {
		t.Run(alias, func(t *testing.T) {
			messages := []any{map[string]any{"role": "user", "content": "use clock"}}
			body := map[string]any{"model": alias, "messages": messages, "vendor_flag": map[string]bool{"keep": true}, "max_tokens": 64,
				"tools": json.RawMessage(`[{"type":"function","function":{"name":"clock","parameters":{"type":"object","properties":{},"required":[]}}}]`)}
			first := call(t, "/v1/chat/completions", body, "0.017", 200)
			response := gjson.GetBytes(first, "choices.0.message")
			if response.Get("tool_calls.0.id").Str != "local-1" {
				t.Fatal("missing tool call")
			}
			body["messages"] = append(messages, json.RawMessage(response.Raw), map[string]any{"role": "tool", "tool_call_id": "local-1", "content": "09:00"})
			second := call(t, "/v1/chat/completions", body, "0.023", 200)
			if gjson.GetBytes(second, "choices.0.message.content").Str != "09:00" {
				t.Fatal("missing final response")
			}
		})
	}
	for _, alias := range images {
		t.Run(alias, func(t *testing.T) {
			body := map[string]any{"model": alias, "prompt": "link", "n": 2}
			linked := call(t, "/v1/images/generations", body, "6", 200)
			if gjson.GetBytes(linked, "data.0.b64_json").Str != picture || bytes.Contains(linked, []byte(cdn.URL)) {
				t.Fatal("upstream link was not replaced by a usable picture")
			}
			if alias == images[0] {
				body["prompt"] = "missing"
				missing := call(t, "/v1/images/generations", body, "0", 502)
				if bytes.Contains(missing, []byte(cdn.URL)) {
					t.Fatal("upstream link leaked on failure")
				}
			}
			body["prompt"] = "base64"
			call(t, "/v1/images/generations", body, "6", 200)
			body["prompt"] = "edit"
			body["images"] = []map[string]string{{"image": picture}}
			call(t, "/v1/images/edits", body, "12.011", 200)
			delete(body, "images")
			body["prompt"] = "failed"
			call(t, "/v1/images/generations", body, "0", 502)
		})
	}
	if received.Load() != 37 || spent.Cmp(ledger.MustDecimal("168.237")) != 0 {
		t.Fatalf("calls=%d charged=%s", received.Load(), spent)
	}
}
