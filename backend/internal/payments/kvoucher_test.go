package payments

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
)

type kvReply string

func (k kvReply) RoundTrip(r *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(k))), Header: http.Header{}}, nil
}
func kvWithReply(raw string) *KVoucher {
	return &KVoucher{HTTP: &Transport{Client: &http.Client{Transport: kvReply(raw)}}}
}

func TestKVoucherPublishedSignatures(t *testing.T) {
	if kvSign("fixture-key", []byte("1700000000GET/api/kv/merchant/v1/webhooks?page=1&per_page=100")) != "4b8a29f4ef358129fbd0e926dc03e938a274a849c27c8c57ad57afe8386c8249" {
		t.Fatal("request signature changed")
	}
	raw := []byte(`{"event_id":"evt-raw", "event":"order.payment_verified","data":{"id":51,"metadata":{"order_ref":"local-order","quantity":1,"paid":true}}}` + "\n")
	h := http.Header{}
	h.Set("X-KVoucher-Signature", "sha256=7f9aadbe677ad3fe0463d4d618645a47d3fb055cd307bd4c1353c395870685c6")
	event, err := ReadKVEvent("fixture-key", h, raw)
	if err != nil || event.Data.ID.String() != "51" || event.Data.Metadata.Reference != "local-order" {
		t.Fatal(event, err)
	}
	if _, err = ReadKVEvent("fixture-key", h, raw[:len(raw)-1]); err == nil {
		t.Fatal("unsigned change accepted")
	}
	if _, err = ReadKVEvent("wrong", h, raw); err == nil {
		t.Fatal("wrong operator")
	}
}

func TestKVoucherFormPreservesSignedBytesAndRestrictsTarget(t *testing.T) {
	const raw = `{"ok":true,"data":{"payment":{"action":"https://api.gkash.my/api/paymentform.aspx","method":"POST","fields":{"v_amount":8.30,"v_currency":"MYR","v_cartid":"ABC","signature":"token"}}}}`
	f, err := kvWithReply(raw).SignForm(t.Context(), KVCredentials{}, "1")
	if err != nil || f.Fields["v_amount"] != "8.30" || f.Gross.String() != "8.3" || f.CartHash == "" {
		t.Fatal(f, err)
	}
	for _, bad := range [][2]string{
		{"api.gkash.my", "api.gkash.my.evil.test"}, {"api.gkash.my", "me@api.gkash.my"}, {"api.gkash.my", "api-staging.pay.asia"},
		{"https:", "http:"}, {"POST", "GET"}, {"8.30", "8.301"}, {"MYR", "USD"}, {"v_cartid", "id"}, {"signature", "typo"}, {"\"signature\":", "\"V_AMOUNT\":1,\"signature\":"},
	} {
		if _, err = kvWithReply(strings.Replace(raw, bad[0], bad[1], 1)).SignForm(t.Context(), KVCredentials{}, "1"); err == nil {
			t.Error("accepted", bad)
		}
	}
}
func TestKVoucherAccountModeAndGrossEvidence(t *testing.T) {
	account, err := kvWithReply(`{"ok":true,"data":{"merchant_id":10,"currency":"MYR","api_key_scope":"full","is_test_mode":false}}`).Account(t.Context(), KVCredentials{})
	if err != nil || account != "10" {
		t.Fatal(account, err)
	}
	for _, raw := range []string{
		`{"ok":true,"data":{"merchant_id":10,"currency":"USD","api_key_scope":"full","is_test_mode":false}}`,
		`{"ok":true,"data":{"merchant_id":10,"currency":"MYR","api_key_scope":"full"}}`,
		`{"ok":true,"data":{"merchant_id":10,"currency":"MYR","api_key_scope":"full","is_test_mode":true}}`,
		`{"ok":true,"data":{"merchant_id":10,"currency":"MYR","api_key_scope":"read","is_test_mode":false}}`,
	} {
		if _, err := kvWithReply(raw).Account(t.Context(), KVCredentials{}); err != ErrKVAccount {
			t.Fatal(err)
		}
	}
	o := KVOrder{Subtotal: "41.50", Fees: "1.91", Total: "43.41", Status: "payment_verified", PaymentRef: "token"}
	face, gross := ledger.MustDecimal("41.5"), ledger.MustDecimal("43.41")
	if !o.MatchesPayment(face, gross, o.ReferenceHash()) || o.MatchesPayment(face, face, "") || o.MatchesPayment(face, gross, "wrong") {
		t.Fatal("gross verification failed")
	}
	o.Fees = "1.90"
	if o.MatchesPayment(face, gross, "") {
		t.Fatal("bad fee")
	}
}
