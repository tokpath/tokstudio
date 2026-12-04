package commerce

import (
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
)

func TestArbitraryPurchaseCurrencyUnitsAndATGPrecision(t *testing.T) {
	for _, tc := range []struct {
		currency, amount, ratio, paid, minimum string
	}{
		{"CNY", "12.34", "10.123456789123456789", "124.923456777783456776", "0.101234567891234567"},
		{"JPY", "1", "2", "2", "2"},
		{"JPY", "1.01", "2", "", "2"},
		{"USD", "0.01", "0.000000000000000001", "", "0.000000000000000001"},
		{"USD", "0", "2", "", "0.02"},
	} {
		t.Run(tc.currency+"/"+tc.amount+"/"+tc.ratio, func(t *testing.T) {
			base := ledger.MonetarySnapshot{Currency: tc.currency, AtgPerUnit: ledger.MustDecimal(tc.ratio), Version: 1}
			paid, err := ArbitraryPurchaseATG(base, ledger.MustDecimal(tc.amount))
			if tc.paid == "" {
				if err == nil {
					t.Fatal("invalid amount accepted")
				}
			} else if err != nil || paid.String() != tc.paid {
				t.Fatalf("paid = %s, err = %v", paid, err)
			}
			minimum, err := MinimumArbitraryPurchaseATG(base)
			if err != nil || minimum.String() != tc.minimum {
				t.Fatalf("minimum = %s, err = %v", minimum, err)
			}
		})
	}
}
