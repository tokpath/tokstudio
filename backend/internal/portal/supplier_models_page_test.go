package portal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/subscriptionauth"
)

func TestPostgresSupplierModelListShowsEffectiveAddressesAndMaskedKeys(t *testing.T) {
	f := setupPortal(t)
	ctx, cat, operator := t.Context(), f.a.Catalog, f.a.Installation.OperatorID
	const legacyKey = "old1-synthetic-supplier-example-tail"
	const rotatedKey = "new2-synthetic-supplier-example-last"
	const batchKey = "live-synthetic-batch-example-0628"
	for _, key := range []struct{ id, secret string }{{"legacy-key", legacyKey}, {"short-key", "tiny"}} {
		if _, err := cat.SaveCredential(ctx, operator, key.id, key.id, "Supplier "+key.id, key.secret, true, 0); err != nil {
			t.Fatal(err)
		}
	}
	chat := []modelruntime.Capability{{Operation: modelruntime.Chat}}
	speech := []modelruntime.Capability{{Operation: modelruntime.Speech}}
	defaults := map[string]string{
		"openai": "https://api.openai.com/v1", "anthropic": "https://api.anthropic.com/v1",
		"gemini": "https://generativelanguage.googleapis.com/v1beta", "openrouter": "https://openrouter.ai/api/v1", "elevenlabs": "https://api.elevenlabs.io/v1",
	}
	for provider := range defaults {
		capabilities := chat
		if provider == "elevenlabs" {
			capabilities = speech
		}
		if err := cat.SaveSupplierModel(ctx, operator, catalog.SupplierModel{ID: "default-" + provider,
			CredentialID: "legacy-key", Provider: provider, Model: "default-" + provider, Capabilities: capabilities}, 0); err != nil {
			t.Fatal(err)
		}
	}
	privatePath := "https://legacy.example.test/api-key/" + legacyKey + "/v1"
	if err := cat.SaveSupplierModel(ctx, operator, catalog.SupplierModel{ID: "private-base", CredentialID: "legacy-key",
		Provider: "openai", Model: "private-base", BaseURL: privatePath, Capabilities: chat}, 0); err != nil {
		t.Fatal(err)
	}
	batch, err := cat.SaveSupplierModelBatch(ctx, operator, catalog.SupplierModelBatchOptions{
		Name: "Compatible Gateway", BaseURL: "https://gateway.example.test/proxy", APIKey: batchKey, Adapter: "openai",
		Models: []catalog.SupplierModel{{Provider: "openai", Model: "openai-custom", Capabilities: chat},
			{Provider: "gemini", Model: "gemini-custom", Capabilities: chat}, {Provider: "anthropic", Model: "wrong-origin", Capabilities: chat}},
	})
	if err != nil {
		t.Fatal(err)
	}
	const mismatched = "https://other.example.test/proxy/v1"
	if err := f.a.DB.Exec(`UPDATE tokenhub_supplier_models SET definition=jsonb_set(definition,'{base_url}',to_jsonb(?::text)) WHERE id=?`,
		mismatched, batch.Items[2].ID).Error; err != nil {
		t.Fatal(err)
	}
	path := "/v1/operators/" + operator + "/providers"
	if status, _, _ := f.call(t, http.MethodGet, path, nil, ""); status != http.StatusUnauthorized {
		t.Fatalf("anonymous request received status %d", status)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	read := func() map[string]map[string]any {
		t.Helper()
		status, page, _ := f.call(t, http.MethodGet, path, nil, "")
		mustOK(t, status, page)
		raw, _ := json.Marshal(page)
		for _, private := range []string{legacyKey, rotatedKey, batchKey, "ciphertext"} {
			if strings.Contains(string(raw), private) {
				t.Fatal("supplier list returned secret material")
			}
		}
		rows := make(map[string]map[string]any)
		for _, raw := range page["items"].([]any) {
			row := raw.(map[string]any)
			rows[row["id"].(string)] = row["values"].(map[string]any)
		}
		return rows
	}
	rows := read()
	for provider, base := range defaults {
		name := "default-" + provider
		if row := rows[name]; row["effective_base_url"] != base || row["key_preview"] != "old1••••tail" || row["base_url"] != nil {
			t.Errorf("unexpected listing for %s: %+v", name, row)
		}
	}
	for i, base := range []string{"https://gateway.example.test/proxy/v1", "https://gateway.example.test/proxy/v1beta", mismatched} {
		if row := rows[batch.Items[i].ID]; row["effective_base_url"] != base || row["key_preview"] != "live••••0628" || (row["credential_mismatch"] == true) != (i == 2) {
			t.Errorf("unexpected listing for batch item %d: %+v", i, row)
		}
	}
	if rows[batch.ConnectionID]["key_preview"] != "live••••0628" || rows["short-key"]["key_preview"] != "••••" {
		t.Fatal("credential rows did not show the expected masks")
	}
	row := rows["private-base"]
	if row["base_url"] != nil || row["effective_base_url"] != nil || row["keep_base_url"] != true {
		t.Fatal("supplier list returned the secret-bearing address")
	}
	row["enabled"] = true
	status, out, _ := f.call(t, http.MethodPost, path, map[string]any{"configuration": map[string]any{"supplier_model": row, "expected_version": 1}}, "")
	mustOK(t, status, out)
	if model, err := cat.SupplierModel(ctx, "private-base"); err != nil || model.BaseURL != privatePath || !model.Enabled {
		t.Fatal("editing the model changed its saved address", err)
	}
	if _, err := cat.SaveCredential(ctx, operator, "legacy-key", "legacy-key", "Supplier legacy-key", rotatedKey, true, 1); err != nil {
		t.Fatal(err)
	}
	rows = read()
	if rows["legacy-key"]["key_preview"] != "new2••••last" || rows["default-openai"]["key_preview"] != "new2••••last" {
		t.Fatal("the rotated key did not update both tables")
	}
	status, refs, _ := f.call(t, http.MethodGet, "/v1/operators/"+operator+"/references/credentials", nil, "")
	mustOK(t, status, refs)
	if raw, _ := json.Marshal(refs); strings.Contains(string(raw), "key_preview") || strings.Contains(string(raw), rotatedKey) {
		t.Fatal("credential selector received key material")
	}
	child, err := f.a.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: f.a.Installation.OwnerStaffID,
		ParentOperatorID: operator, Kind: organization.Channel, Name: "Channel", LegalName: "Channel"})
	if err != nil {
		t.Fatal(err)
	}
	if status, _, _ := f.call(t, http.MethodGet, "/v1/operators/"+child.Operator.ID+"/providers", nil, ""); status != http.StatusForbidden {
		t.Fatalf("channel supplier list received status %d", status)
	}
}

func TestPostgresSupplierModelListShowsPoolInferenceBasesWithoutAuthorization(t *testing.T) {
	f := setupPortal(t)
	ctx, operator := t.Context(), f.a.Installation.OperatorID
	connection := subscriptionauth.Connection{
		AuthorizationURL: "https://authorize.example.test/authorize?nonce=auth-private",
		TokenURL:         "https://tokens.example.test/refresh", ClientSecret: "client-private", ClientID: "client-private-id",
		InferenceURL: "https://messages.example.test/gateway/v1/messages?key=inference-private",
	}
	f.a.Catalog.SubscriptionConnections = subscriptionauth.Connections{subscriptionauth.Claude: connection}
	cat := f.a.Catalog
	pool, err := cat.SaveSubscriptionPool(ctx, operator, catalog.SubscriptionPoolInput{Name: "Claude Pool", Kind: subscriptionauth.Claude, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cat.SaveSubscriptionAccount(ctx, operator, catalog.SubscriptionAccountInput{PoolID: pool, Name: "Native account", Credential: "sk-ant-oat-native-private", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	_, err = cat.SaveAuthorizedSubscriptionAccount(ctx, operator, subscriptionauth.Claude, catalog.SubscriptionAccountInput{PoolID: pool, Name: "OAuth account", Enabled: true}, subscriptionauth.Credential{
		Connection: connection.Fingerprint(), AccountID: "oauth-account-private", AccessToken: "oauth-access-private", RefreshToken: "oauth-refresh-private", ExpiresAt: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.DB.Exec(`INSERT INTO model_pricing_rows (id,provider,model,mode,definition)
		VALUES ('claude-test','anthropic','claude-test','chat','{"max_input_tokens":32768,"max_output_tokens":2048}'::jsonb)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := cat.SaveSupplierModel(ctx, operator, catalog.SupplierModel{ID: "pool-model", Model: "claude-test", Provider: "anthropic", CredentialID: pool,
		Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}}}, 0); err != nil {
		t.Fatal(err)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	status, page, _ := f.call(t, http.MethodGet, "/v1/operators/"+operator+"/providers", nil, "")
	mustOK(t, status, page)
	items := page["items"].([]any)
	if len(items) != 1 {
		t.Fatal("pool should only appear through its supplier model")
	}
	row := items[0].(map[string]any)["values"].(map[string]any)
	if row["effective_base_url"] != "https://api.anthropic.com/v1\nhttps://messages.example.test/gateway/v1" || row["subscription_kind"] != "claude" || row["key_preview"] != nil {
		t.Fatal("supplier list did not show the pool's inference bases")
	}
	if raw, _ := json.Marshal(page); strings.Contains(string(raw), "-private") || strings.Contains(string(raw), "tokens.example.test") || strings.Contains(string(raw), "authorize.example.test") {
		t.Fatal("supplier list disclosed private OAuth details")
	}
}

func TestPostgresSupplierModelListSortsWholeFilteredScopeBeforePaging(t *testing.T) {
	f := setupPortal(t)
	ctx, cat := t.Context(), f.a.Catalog
	operator := f.a.Installation.OperatorID
	protocols := []string{"openai", "anthropic", "gemini"}
	names := []string{"Zebra supplier", "Delta supplier", "Alpha supplier"}
	credentials := make([]string, len(names))
	for i, name := range names {
		credentials[i] = uuid.NewString()
		if _, err := cat.SaveCredential(ctx, operator, credentials[i], uuid.NewString(), name, "synthetic-secret", true, 0); err != nil {
			t.Fatal(err)
		}
	}
	type fixture struct{ ID, Model, Supplier, Protocol string }
	rows := make([]fixture, 0, workspacePageSize+5)
	for i := workspacePageSize + 4; i >= 0; i-- {
		index := i % len(names)
		// Repeated labels straddle the page boundary for both supplier and
		// protocol order. A duplicate model also needs the stable ID tie-breaker.
		row := fixture{uuid.NewString(), fmt.Sprintf("sortmodel-%02d", i/2), names[index], protocols[index]}
		if err := cat.SaveSupplierModel(ctx, operator, catalog.SupplierModel{
			ID: row.ID, CredentialID: credentials[index], Provider: row.Protocol, Model: row.Model, Enabled: true,
			Capabilities: []modelruntime.Capability{{Operation: modelruntime.Chat}},
		}, 0); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row)
	}
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	path := "/v1/operators/" + operator + "/providers"
	filters := url.Values{"q": {"sortmodel-"}}
	read := func(t *testing.T, params url.Values) ([]string, string) {
		t.Helper()
		status, page, _ := f.call(t, http.MethodGet, path+"?"+params.Encode(), nil, "")
		mustOK(t, status, page)
		ids := []string{}
		for _, raw := range page["items"].([]any) {
			item := raw.(map[string]any)
			vals := item["values"].(map[string]any)
			if vals["record_kind"] == "supplier_model" {
				ids = append(ids, item["id"].(string))
			}
		}
		next, _ := page["next_cursor"].(string)
		return ids, next
	}
	for _, key := range []string{"name", "supplier_name", "provider", "model"} {
		for _, direction := range []string{"asc", "desc"} {
			t.Run(key+"-"+direction, func(t *testing.T) {
				query := url.Values{"q": filters["q"]}
				// The first case exercises the default API ordering too.
				if key != "name" || direction != "asc" {
					query.Set("sort", key)
					query.Set("direction", direction)
				}
				first, next := read(t, query)
				if len(first) != workspacePageSize || next == "" {
					t.Fatalf("first page has %d records, cursor %q", len(first), next)
				}
				query.Set("cursor", next)
				last, final := read(t, query)
				if len(last) != len(rows)-workspacePageSize || final != "" {
					t.Fatalf("last page has %d records, cursor %q", len(last), final)
				}
				want := slices.Clone(rows)
				value := func(row fixture) string {
					switch key {
					case "supplier_name":
						return row.Supplier
					case "provider":
						return row.Protocol
					default:
						return row.Model
					}
				}
				slices.SortFunc(want, func(a, b fixture) int {
					order := strings.Compare(value(a), value(b))
					if order == 0 {
						return strings.Compare(a.ID, b.ID)
					}
					if direction == "desc" {
						return -order
					}
					return order
				})
				for i, id := range append(first, last...) {
					if id != want[i].ID {
						t.Fatalf("record %d got %s, want %s", i, id, want[i].ID)
					}
				}
				query.Set("q", "another search")
				if status, _, _ := f.call(t, http.MethodGet, path+"?"+query.Encode(), nil, ""); status != http.StatusBadRequest {
					t.Fatalf("cursor accepted for a different filter: %d", status)
				}
			})
		}
	}
}
