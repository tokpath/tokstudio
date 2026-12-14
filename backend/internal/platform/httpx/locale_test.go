package httpx

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequestLocaleMatchesInterfaceSelection(t *testing.T) {
	for _, test := range []struct{ cookie, accept, want string }{
		{"en", "ja-JP,zh;q=0.9", "en"},
		{"ru-RU", "ja-JP,en;q=0.9", "ru"},
		{"hi-IN", "th-TH,en;q=0.9", "hi"},
		{"MS_my", "hi-IN,en;q=0.9", "ms"},
		{"th-TH", "ms-MY,en;q=0.9", "th"},
		{"", "hi-IN;q=0.9,ms-MY;q=0.8,th-TH;q=0.7", "hi"},
		{"invalid", "ms;q=0.6,th;q=0.9,en;q=0.3", "th"},
		{"", "ru-RU;q=0.9,en;q=0.2", "ru"},
		{"", "ru;q=NaN,ja;q=0.5", "ja"},
		{"ja", "en-US,en;q=0.9", "ja"},
		{"zh", "en-US", "zh"},
		{"", "zh;q=0,en-US;q=0.8,ja;q=0.5", "en"},
		{"auto", "en;q=0.2,ja-JP;q=0.9", "ja"},
		{"fr", "fr-FR,en;q=0.7", "en"},
		{"", "ja;q=0,en;q=bad", "zh"},
		{"", "", "zh"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Accept-Language", test.accept)
		if test.cookie != "" {
			req.AddCookie(&http.Cookie{Name: "NEXT_LOCALE", Value: test.cookie})
		}
		if got := RequestLocale(req); got != test.want {
			t.Fatalf("cookie=%q accept=%q: got %s, want %s", test.cookie, test.accept, got, test.want)
		}
	}
}

func TestCatalogsContainEverySupportedLanguage(t *testing.T) {
	for source, translations := range uiCatalog {
		for index, text := range translations {
			if strings.TrimSpace(text) == "" {
				t.Fatalf("missing UI translation %d: %s", index, source)
			}
		}
	}
	for _, catalog := range []map[string][6]string{errorCatalog.Codes, errorCatalog.Messages} {
		for source, translations := range catalog {
			for index, text := range translations {
				if strings.TrimSpace(text) == "" {
					t.Fatalf("missing error translation %d: %s", index, source)
				}
			}
		}
	}
}

func TestNewErrorMessagesUseLocalizedCodeFallback(t *testing.T) {
	for index, locale := range []string{"en", "ja", "ru", "hi", "ms", "th"} {
		if got := LocalizedErrorMessage(locale, "insufficient_balance", "新的中文余额提示"); got != errorCatalog.Codes["insufficient_balance"][index] {
			t.Fatal("untranslated error escaped the localized fallback")
		}
	}
	if got := LocalizedErrorMessage("zh", "insufficient_balance", "原始提示"); got != "原始提示" {
		t.Fatal("Chinese error text changed")
	}
}

func TestClosureRequirementsTranslatePaymentAndCommission(t *testing.T) {
	for _, locale := range []string{"zh", "en", "ja", "ru", "hi", "ms", "th"} {
		const payment = "请先处理未完成的购买和异常收款。"
		const commission = "佣金须先转余额或完成提现。"
		text := LocalizedErrorMessage(locale, "unmet_requirements", "仍有未满足事项："+payment+"；"+commission)
		want := LocalizedText(locale, "仍有未满足事项：") + LocalizedText(locale, payment) + "\n" + LocalizedText(locale, commission)
		if text != want || locale != "zh" && (strings.Contains(text, payment) || strings.Contains(text, commission)) {
			t.Fatalf("locale %s lost an active requirement: %q", locale, text)
		}
	}
}
