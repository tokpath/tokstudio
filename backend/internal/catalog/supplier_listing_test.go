package catalog

import "testing"

func TestSupplierURLForDisplayRemovesAuthentication(t *testing.T) {
	for _, sample := range []struct{ address, key, want string }{
		{"https://user:password@gateway.example.test/proxy/v1?api_key=hidden#private", "", "https://gateway.example.test/proxy/v1"},
		{"https://gateway.example.test/proxy/synthetic-secret/v1", "synthetic-secret", ""},
		{"https://gateway.example.test/proxy/%73ynthetic-secret/v1", "synthetic-secret", ""},
		{"https://gateway.example.test/proxy/key/previous-value/v1", "", ""},
		{"https://gateway.example.test/proxy/v1;token=previous-value", "", ""},
		{"https://gateway.example.test/proxy/tiny/v1", "tiny", ""},
		{"https://gateway.example.test/legitimate-prefix/v1beta", "missing", "https://gateway.example.test/legitimate-prefix/v1beta"},
	} {
		if got := supplierURLForDisplay(sample.address, sample.key); got != sample.want {
			t.Errorf("supplier address display = %q, want %q", got, sample.want)
		}
	}
}
