package ledger

import (
	"errors"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"testing"
	"time"
)

func TestConsentCannotBeInferredFromAnOrdinaryWallet(t *testing.T) {
	s, ctx := New(testDB(t)), t.Context()
	op := uuid.NewString()
	for _, kind := range []string{"manual_gift", "paid", "commission"} {
		customer := uuid.NewString()
		now := time.Now()
		_, err := s.IssueCredit(ctx, nil, CreditInput{OperatorID: op, CustomerID: customer, BusinessKey: kind, Kind: kind, Amount: FromInt64(20), ActorID: op, Reason: "closure"})
		if err != nil {
			t.Fatal(err)
		}
		closeGifts := func(tx *gorm.DB) error {
			return s.CancelClosureGifts(ctx, tx, op, customer, customer, op, "confirmed", now)
		}
		waive := func(tx *gorm.DB) error {
			return s.WaiveCustomerCredits(ctx, tx, op, customer, customer, customer, "waive balance", now)
		}
		if kind != "manual_gift" {
			if err = s.db.Transaction(closeGifts); !errors.Is(err, ErrScope) {
				t.Fatal(kind, err)
			}
			h, err := s.ReserveCredits(ctx, nil, CreditReservation{op, customer, customer, FromInt64(10), now, now.Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			if err = s.db.Transaction(waive); !errors.Is(err, ErrHoldState) {
				t.Fatal(kind, err)
			}
			if _, err = s.Release(ctx, nil, op, h.ID, "unused"); err != nil {
				t.Fatal(err)
			}
			if err = s.db.Transaction(waive); err != nil {
				t.Fatal(err)
			}
		} else if err = s.db.Transaction(closeGifts); err != nil {
			t.Fatal(err)
		}
		wallet, err := s.FindAccount(ctx, nil, op, customer, OrdinaryATGAccountPurpose)
		if err != nil || !wallet.Balance.IsZero() || s.Reconcile(ctx, nil, wallet.ID) != nil {
			t.Fatal(wallet, err)
		}
	}
}
