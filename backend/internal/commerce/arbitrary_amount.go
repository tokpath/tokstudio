package commerce

import (
	"math/big"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"golang.org/x/text/currency"
)

func purchaseMinorScale(code string) (*big.Int, error) {
	unit, err := currency.ParseISO(code)
	if err != nil || code == "XXX" || code == "XTS" {
		return nil, ErrInvalidInput
	}
	digits, _ := currency.Standard.Rounding(unit)
	if digits < 0 || digits > ledger.Scale {
		return nil, ErrInvalidInput
	}
	return new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(digits)), nil), nil
}

// ArbitraryPurchaseATG validates representable settlement principal before
// calculating the purchased ATG at the current monetary ratio.
func ArbitraryPurchaseATG(base ledger.MonetarySnapshot, amount ledger.Decimal) (ledger.Decimal, error) {
	scale, err := purchaseMinorScale(base.Currency)
	if err != nil {
		return ledger.Zero(), err
	}
	if new(big.Rat).Mul(amount.Rat(), new(big.Rat).SetInt(scale)).IsInt() {
		paid, _, err := base.PurchasedATG(amount)
		if err == nil {
			return paid, nil
		}
	}
	return ledger.Zero(), ErrInvalidInput
}

// MinimumArbitraryPurchaseATG uses the smallest legal monetary amount that
// buys at least one ledger atom, including when one currency unit is tiny.
func MinimumArbitraryPurchaseATG(base ledger.MonetarySnapshot) (ledger.Decimal, error) {
	scale, err := purchaseMinorScale(base.Currency)
	if err != nil || base.AtgPerUnit.Sign() <= 0 || !base.AtgPerUnit.Valid() {
		return ledger.Zero(), ErrInvalidInput
	}
	atom := ledger.MustDecimal("0.000000000000000001").Rat()
	exact := new(big.Rat).Quo(atom, base.AtgPerUnit.Rat())
	exact.Mul(exact, new(big.Rat).SetInt(scale))
	units, remainder := new(big.Int), new(big.Int)
	units.QuoRem(exact.Num(), exact.Denom(), remainder)
	if remainder.Sign() > 0 {
		units.Add(units, big.NewInt(1))
	}
	amount, _ := ledger.Quantize(new(big.Rat).SetFrac(units, scale))
	return ArbitraryPurchaseATG(base, amount)
}
