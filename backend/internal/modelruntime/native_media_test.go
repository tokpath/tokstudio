package modelruntime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNativeEmbeddingInputAndSupplierModel(t *testing.T) {
	sdk := newTestRuntime(t)
	capability := Capability{Operation: Embedding, BillableBounds: map[string]string{"input": "100"},
		UsageRules: []UsageRule{{Component: "input", Unit: "token", Path: "/prompt_tokens"}}}
	for _, tc := range []struct {
		name, input, want string
	}{
		{"native array", `["hello"]`, `["hello"]`},
		{"converted content parts", `[[{"type":"text","text":"hello"}]]`, `"hello"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Model string
					Input json.RawMessage
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "upstream-exact-model" || string(body.Input) != tc.want {
					t.Errorf("upstream model=%q input=%s err=%v", body.Model, body.Input, err)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"object":"list","model":"upstream-exact-model","data":[{"object":"embedding","index":0,"embedding":[0.4]}],"usage":{"prompt_tokens":2,"total_tokens":2}}`)
			}))
			defer server.Close()
			input, err := DecodeProtocol("request", Embedding, []byte(`{"model":"public-model","input":`+tc.input+`}`))
			if err != nil {
				t.Fatal(err)
			}
			result, err := sdk.Execute(context.Background(), testAttempt(server.URL, capability), input, nil)
			if err != nil || !result.Usage.Reliable || result.State != "completed" {
				t.Fatalf("embedding state=%q reliable=%t err=%v", result.State, result.Usage.Reliable, err)
			}
		})
	}
}
