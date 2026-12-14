package ledger

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"gorm.io/gorm"
)

func TestPostgresSubAtomCarryAndRollback(t *testing.T) {
	s, _, a, _ := fixture(t)
	ctx := context.Background()
	fee, _ := new(big.Rat).SetString("0.00000000000000000001")
	posted := Zero()
	for i := 0; i < 100; i++ {
		var amount Decimal
		e := s.Transaction(ctx, func(tx *gorm.DB) error {
			var e error
			amount, e = s.AccumulateCharge(ctx, tx, a.ID, "usage", fee)
			return e
		})
		if e != nil {
			t.Fatal(e)
		}
		posted = posted.Add(amount)
	}
	if posted.String() != "0.000000000000000001" {
		t.Fatalf("micro fees lost: %s", posted)
	}
	sentinel := errors.New("rollback")
	if e := s.Transaction(ctx, func(tx *gorm.DB) error {
		if _, e := s.AccumulateCharge(ctx, tx, a.ID, "usage", big.NewRat(1, 1)); e != nil {
			return e
		}
		return sentinel
	}); !errors.Is(e, sentinel) {
		t.Fatal(e)
	}
	var result Decimal
	if e := s.Transaction(ctx, func(tx *gorm.DB) error {
		var e error
		result, e = s.AccumulateCharge(ctx, tx, a.ID, "usage", big.NewRat(1, 1))
		return e
	}); e != nil || result.String() != "1" {
		t.Fatalf("rollback consumed carry: %s %v", result, e)
	}
}
