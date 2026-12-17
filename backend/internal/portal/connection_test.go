package portal

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestPostgresSupplierConnectionDirectoryAndVerification(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	platform := f.a.Installation.OperatorID
	base := "/v1/operators/" + platform + "/supplier-connections"
	const secret = "synthetic-supplier-key"
	verifyKey := uuid.NewString()
	var listings, probes atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "Bearer "+secret {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/v1/models":
			listings.Add(1)
			if req.Method != http.MethodGet {
				t.Error("model discovery sent a mutation")
			}
			if req.URL.Query().Get("after") == "second & token" {
				fmt.Fprint(w, `{"data":[{"id":"vendor/embedding-line"}]}`)
			} else {
				fmt.Fprintf(w, `{"data":[{"id":"vendor/chat-line","supported_operations":["chat"]},{"id":%q}],"has_more":true,"last_id":"second & token"}`, secret)
			}
		case "/v1/chat/completions":
			probes.Add(1)
			var state string
			if err := f.a.DB.Raw("SELECT response->>'state' FROM portal_commands WHERE business_key=?", verifyKey).Scan(&state).Error; err != nil || state != "pending" {
				t.Errorf("paid probe dispatched before its durable idempotency reservation: %q %v", state, err)
			}
			var body struct {
				Model string `json:"model"`
				Max   int    `json:"max_tokens"`
			}
			if req.Method != http.MethodPost || json.NewDecoder(req.Body).Decode(&body) != nil || body.Model != "vendor/chat-line" || body.Max != 16 {
				t.Error("the probe did not select the exact upstream model with a small output limit")
			}
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}]}`)
		case "/v1/images/generations":
			probes.Add(1)
			fmt.Fprint(w, `{"data":[{"b64_json":"c3ludGhldGlj"}]}`)
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(upstream.Close)

	save := func(in map[string]any) (int, map[string]any) {
		t.Helper()
		status, out, _ := f.call(t, http.MethodPost, base, in, "")
		return status, out
	}
	status, out := save(map[string]any{"name": "Test supplier", "base_url": upstream.URL + "/v1", "api_key": secret, "adapter": "openai"})
	mustOK(t, status, out)
	if strings.Contains(fmt.Sprint(out), secret) || listings.Load()+probes.Load() != 0 {
		t.Fatal("saving returned the key or contacted the supplier")
	}
	id := out["id"].(string)
	connURL := base + "/" + id
	request := func(action string, input any, key string) (int, map[string]any) {
		t.Helper()
		status, out, _ := f.call(t, http.MethodPost, connURL+"/"+action, input, key)
		if strings.Contains(fmt.Sprint(out), secret) {
			t.Fatal("the upstream response leaked the supplier key")
		}
		return status, out
	}
	discoveryKey := uuid.NewString()
	status, out = request("discover", struct{}{}, discoveryKey)
	mustOK(t, status, out)
	if out["discovery_status"] != "discovered" || len(out["items"].([]any)) != 2 || listings.Load() != 2 || probes.Load() != 0 {
		t.Fatal("directory discovery did not leave verification unattempted", out)
	}
	chat := out["items"].([]any)[0].(map[string]any)
	if chat["model"] != "vendor/chat-line" || chat["verification_status"] != nil || chat["capability_source"] != "supplier" {
		t.Fatal("advertised operations were not retained as unverified metadata", chat)
	}
	status, out = request("discover", struct{}{}, discoveryKey)
	mustOK(t, status, out)
	if listings.Load() != 2 {
		t.Fatal("retry sent a new directory lookup")
	}
	var persistedBytes int
	if err := f.a.DB.Raw("SELECT octet_length(response::text) FROM portal_commands WHERE business_key=?", discoveryKey).Scan(&persistedBytes).Error; err != nil ||
		persistedBytes == 0 || persistedBytes > 200 {
		t.Fatal("directory command should store a small idempotency receipt", persistedBytes, err)
	}

	modelID := chat["id"].(string)
	verify := map[string]any{"model_id": modelID, "operation": "chat"}
	status, out = request("verify", verify, verifyKey)
	mustOK(t, status, out)
	if out["verification_status"] != "verified" || out["verified_operation"] != "chat" || probes.Load() != 1 {
		t.Fatal("missing exact chat proof", out)
	}
	status, out = request("verify", verify, verifyKey)
	mustOK(t, status, out)
	if probes.Load() != 1 {
		t.Fatal("retry generated a second billable request")
	}
	image := map[string]any{"model_id": modelID, "operation": "image_generation"}
	status, out = request("verify", image, "")
	if status != http.StatusBadRequest || probes.Load() != 1 {
		t.Fatal("media probe did not require confirmation", out)
	}
	image["allow_media"] = true
	status, out = request("verify", image, "")
	mustOK(t, status, out)
	if out["verified_operation"] != "image_generation" || len(out["verifications"].([]any)) != 2 || probes.Load() != 2 {
		t.Fatal("distinct operation proofs were not retained", out)
	}

	status, out = request("models", map[string]any{"models": "vendor/chat-line\nvendor/another-line"}, "")
	mustOK(t, status, out)
	if probes.Load() != 2 || len(out["items"].([]any)) != 3 {
		t.Fatal("manual IDs did not supplement the directory", out)
	}
	status, out = save(map[string]any{"id": id, "expected_version": 1, "name": "Test supplier", "base_url": upstream.URL + "/different", "api_key": "replacement-key", "adapter": "openai"})
	if status != http.StatusConflict {
		t.Fatal("rotation changed the key destination", out)
	}
	status, out = save(map[string]any{"id": id, "expected_version": 1, "name": "Test supplier", "base_url": upstream.URL + "/v1", "api_key": "replacement-key", "adapter": "openai"})
	mustOK(t, status, out)
	status, out = request("verify", verify, verifyKey)
	mustOK(t, status, out)
	if out["verification_status"] != nil || probes.Load() != 2 {
		t.Fatal("replay reused proof from the prior key version", out)
	}
	status, out = request("discover", struct{}{}, "")
	mustOK(t, status, out)
	if out["discovery_status"] != "unauthorized" || len(out["items"].([]any)) != 2 {
		t.Fatal("wrong key or missing vendor directory lost the manually entered IDs", out)
	}
}

func TestPostgresSupplierConnectionIncludesExistingRoutesAndRejectsRebinding(t *testing.T) {
	f := setupPortal(t)
	ctx, cat, platform := t.Context(), f.a.Catalog, f.a.Installation.OperatorID
	if _, err := cat.SaveCredential(ctx, platform, "existing-key", "existing-provider", "Existing supplier", "synthetic-key", true, 0); err != nil {
		t.Fatal(err)
	}
	model := catalog.SupplierModel{ID: "existing-model", CredentialID: "existing-key", Provider: "openai", Model: "custom/model",
		BaseURL: "http://127.0.0.1:19821/v1", Enabled: true, Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}
	if err := cat.SaveSupplierModel(ctx, platform, model, 0); err != nil {
		t.Fatal(err)
	}
	if err := cat.SavePublicModel(ctx, platform, catalog.PublicModel{ID: "already-public", Capabilities: model.Capabilities}, 0); err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveRouteConfiguration(ctx, platform, catalog.RouteConfiguration{PublicModelID: "already-public",
		Bindings: []catalog.RouteBinding{{SupplierModelID: model.ID, Enabled: true}}}, 0); err != nil {
		t.Fatal(err)
	}
	conn, rows, err := cat.SupplierConnectionInventory(ctx, platform, "existing-key")
	if err != nil || len(rows) != 1 || rows[0].PublicModelID != "already-public" || rows[0].Source != "legacy" ||
		!conn.Legacy || conn.BaseURL != model.BaseURL || conn.Adapter != model.Provider {
		t.Fatal(conn, rows, err)
	}
	if _, err = cat.SaveSupplierConnection(ctx, platform, catalog.SupplierConnectionInput{CredentialID: "existing-key",
		Name: conn.Name, Adapter: conn.Adapter, BaseURL: conn.BaseURL}); err != nil {
		t.Fatal(err)
	}
	model.BaseURL = "http://127.0.0.1:19822/v1"
	if err := cat.SaveSupplierModel(ctx, platform, model, 1); !errors.Is(err, catalog.ErrSupplierConnectionEndpoint) {
		t.Fatal("legacy supplier edit changed the managed key destination", err)
	}
}

func TestSupplierNativeDirectoriesAndRedirectPolicy(t *testing.T) {
	const secret = "synthetic-provider-token"
	for _, tc := range []struct {
		adapter, base, auth, response, id, runtime string
		operation                                  modelruntime.Operation
	}{
		{"anthropic", "/v1", "X-Api-Key", `{"data":[{"id":"claude-fixture"}]}`, "claude-fixture", "claude-fixture", modelruntime.Chat},
		{"gemini", "/v1beta", "X-Goog-Api-Key", `{"models":[{"name":"models/gemini-fixture","supportedGenerationMethods":["batchEmbedContents"]}]}`, "models/gemini-fixture", "gemini-fixture", modelruntime.Embedding},
		{"elevenlabs", "/v1", "Xi-Api-Key", `[{"model_id":"voice-fixture","can_do_text_to_speech":true}]`, "voice-fixture", "voice-fixture", modelruntime.Speech},
	} {
		t.Run(tc.adapter, func(t *testing.T) {
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				t.Error("supplier client followed a redirect")
				http.Error(w, "unexpected request", http.StatusForbidden)
			}))
			t.Cleanup(target.Close)
			var redirect atomic.Bool
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if redirect.Load() {
					http.Redirect(w, req, target.URL, http.StatusTemporaryRedirect)
					return
				}
				if req.Header.Get(tc.auth) != secret || req.URL.Path != tc.base+"/models" || strings.Contains(req.URL.RawQuery, secret) {
					t.Error("native directory used the wrong path or authentication")
				}
				fmt.Fprint(w, tc.response)
			}))
			t.Cleanup(provider.Close)
			app := &Application{Config: Config{TestLoopback: true}}
			client, err := app.supplierConnectionClient(t.Context(), catalog.SupplierConnection{BaseURL: provider.URL + tc.base, Adapter: tc.adapter}, secret)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.client.CloseIdleConnections)
			items, result := client.discover(t.Context())
			if result.status != "discovered" || result.httpStatus != 200 || len(items) != 1 || items[0].SourceModel != tc.id || items[0].Model != tc.runtime ||
				!slices.ContainsFunc(items[0].Capabilities, func(c modelruntime.Capability) bool { return c.Operation == tc.operation }) {
				t.Fatalf("unexpected %s directory: %+v %+v", tc.adapter, result, items)
			}
			redirect.Store(true)
			if _, result := client.discover(t.Context()); result.status != "failed" || result.code != "http_error" {
				t.Fatal("redirect did not fail closed", result)
			}
		})
	}
}
