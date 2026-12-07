package catalog

import "testing"

func TestNormalizeSupplierConnectionAPIBaseURL(t *testing.T) {
	for adapter, prefix := range map[string]string{
		"openai": "/v1", "anthropic": "/v1", "gemini": "/v1beta", "elevenlabs": "/v1", "openrouter": "/api/v1",
	} {
		t.Run(adapter, func(t *testing.T) {
			for input, want := range map[string]string{
				"relay.example.test":                         "https://relay.example.test" + prefix,
				"https://relay.example.test/gateway/":        "https://relay.example.test/gateway" + prefix,
				"https://relay.example.test/gateway/v1/":     "https://relay.example.test/gateway/v1",
				"https://relay.example.test/gateway/v2beta1": "https://relay.example.test/gateway/v2beta1",
			} {
				got, selected, err := NormalizeSupplierConnectionURL(input, adapter)
				if err != nil || selected != adapter || got != want {
					t.Errorf("normalize(%q): got %q %q %v, want %q", input, got, selected, err, want)
				}
				if again, _, err := NormalizeSupplierConnectionURL(got, adapter); err != nil || again != got {
					t.Errorf("normalization changed its own result: %q %v", again, err)
				}
			}
		})
	}
	got, _, err := NormalizeSupplierConnectionURL("https://relay.example.test/gateway/api/", "openrouter")
	if err != nil || got != "https://relay.example.test/gateway/api/v1" {
		t.Fatalf("OpenRouter prefix added a duplicate API segment: %q %v", got, err)
	}
	compatibility := "https://generativelanguage.googleapis.com/v1beta/openai"
	if got, _, err := NormalizeSupplierConnectionURL(compatibility, "openai"); err != nil || got != compatibility {
		t.Fatalf("Gemini compatibility base added a second version: %q %v", got, err)
	}
}
