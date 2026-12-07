package portal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestPostgresSupplierModelDirectoryFiltersOneLocalSnapshot(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	endpoint := "/v1/operators/" + f.a.Installation.OperatorID + "/supplier-model-directory"
	read := func(query string) supplierModelDirectoryResponse {
		t.Helper()
		status, page, _ := f.call(t, http.MethodGet, endpoint+query, nil, "")
		mustOK(t, status, page)
		raw, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		var directory supplierModelDirectoryResponse
		if err = json.Unmarshal(raw, &directory); err != nil {
			t.Fatal(err)
		}
		return directory
	}
	if empty := read(""); empty.Source != "models.dev" || empty.SourceURL == "" ||
		empty.Companies == nil || empty.Items == nil || len(empty.Items) != 0 {
		t.Fatal(empty)
	}
	var calls atomic.Int64
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{
			"openai":{"name":"OpenAI","models":{"shared-chat":{"name":"Shared Chat","modalities":{"input":["text"],"output":["text"]},"cost":{"input":2,"output":5}}}},
			"anthropic":{"name":"Anthropic","models":{"shared-chat":{"name":"Shared Chat","aliases":["anthropic-fixture"],"modalities":{"input":["text","image"],"output":["text"]},"cost":{"input":3}}}},
			"router":{"name":"Router","models":{"openai/fixture-relay":{"canonical_model_id":"openai/shared-chat"}}}
		}`)
	}))
	t.Cleanup(source.Close)
	f.a.ModelPricing.TestDirectorySourceURL = source.URL
	if err := f.a.ModelPricing.RunDirectorySync(t.Context()); err != nil {
		t.Fatal(err)
	}
	all := read("?q=shared-chat&provider=openai&provider=anthropic")
	if len(all.Companies) != 2 || len(all.Items) != 2 || all.Items[0].Provider == all.Items[1].Provider {
		t.Fatal(all)
	}
	one := read("?provider=anthropic&q=anthropic-fixture")
	if len(one.Companies) != 2 || len(one.Items) != 1 {
		t.Fatal(one)
	}
	offer := one.Items[0]
	if offer.ID != "shared-chat" || offer.Adapter != "anthropic" || len(offer.Operations) != 1 ||
		offer.Operations[0] != "chat" || offer.Pricing.Base["input"].String() != "3" || offer.Version == "" || offer.SyncedAt.IsZero() {
		t.Fatal(offer)
	}
	relay := read("?q=fixture-relay")
	if len(relay.Items) != 1 || relay.Items[0].Provider != "openai" || calls.Load() != 1 {
		t.Fatal(relay, calls.Load())
	}
}
