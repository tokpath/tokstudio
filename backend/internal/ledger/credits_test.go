package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type walletTrace struct {
	logger.Interface
	statements []string
}

func (w *walletTrace) Trace(_ context.Context, _ time.Time, f func() (string, int64), _ error) {
	stmt, _ := f()
	w.statements = append(w.statements, stmt)
}
func TestOrdinaryWalletAccessIndependentOfPurchases(t *testing.T) {
	op, customer := uuid.NewString(), uuid.NewString()
	s, ctx := New(testDB(t)), t.Context()
	add := func(tx *gorm.DB, i int, kind string, amount int64) error {
		id := fmt.Sprintf("fact-%d", i)
		in := CreditInput{OperatorID: op, CustomerID: customer, Kind: kind, BusinessKey: id, SourceID: id, Amount: FromInt64(amount), ActorID: op, Reason: "wallet fixture"}
		_, err := s.IssueCredit(ctx, tx, in)
		return err
	}
	if err := add(nil, 0, "registration_gift", 50); err != nil {
		t.Fatal(err)
	}
	measure := func(i int, stringTotal string) int {
		trace := &walletTrace{Interface: logger.Discard}
		db := s.db.Session(&gorm.Session{Logger: trace})
		service := New(db)
		at := time.Now().UTC().Truncate(time.Microsecond)
		key := fmt.Sprintf("usage:%d", i)
		r := CreditReservation{op, customer, key, FromInt64(5), at, at.Add(time.Minute)}
		h, err := service.ReserveCredits(ctx, nil, r)
		if err != nil {
			t.Fatal(err)
		}
		actual := FromInt64(8)
		charged, err := service.SettleCredits(ctx, nil, op, customer, h.ID, key, actual, at)
		if err != nil || charged.Debited.String() != "8" || charged.Shortfall.Sign() != 0 {
			t.Fatal(charged, err)
		}
		n := len(trace.statements)
		for _, stmt := range trace.statements {
			if strings.Contains(stmt, "ledger_grant") || strings.Contains(stmt, "ledger_credit_results") {
				t.Fatal("old query", stmt)
			}
		}
		t.Logf("funding sources=%d reserve+settle SQL=%d debited=8 held=0", i, n)
		again, err := s.SettleCredits(ctx, nil, op, customer, h.ID, key, actual, at)
		if err != nil || *again.JournalID != *charged.JournalID {
			t.Fatal(again, err)
		}
		if _, err = s.SettleCredits(ctx, nil, op, customer, h.ID, key, FromInt64(7), at); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
		a, err := s.FindAccount(ctx, nil, op, customer, OrdinaryATGAccountPurpose)
		if err != nil || a.Held.Sign() != 0 || a.Balance.String() != stringTotal || s.Reconcile(ctx, nil, a.ID) != nil {
			t.Fatal(a, err)
		}
		return n
	}
	first := measure(1, "42")
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		for i := 1; i <= 1000; i++ {
			if err := add(tx, i, "paid", 1); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if after := measure(1001, "1034"); after != first {
		t.Fatalf("query count grew: %d vs %d", first, after)
	}
	var n int64
	if err := s.db.Model(&Account{}).Where("owner_id=?", customer).Count(&n).Error; err != nil || n != 1 {
		t.Fatal(err, n)
	}
	var plan []string
	if err := s.db.Raw("EXPLAIN (ANALYZE,COSTS OFF,TIMING OFF) SELECT id FROM ledger_accounts WHERE operator_id=? AND owner_id=? AND unit='ATG' AND purpose IN (?,?)", op, customer, OrdinaryATGAccountPurpose, ExternalATGAccountPurpose).Scan(&plan).Error; err != nil {
		t.Fatal(err)
	}
	t.Log(strings.Join(plan, " "))
}
func TestWalletOriginsAndShortfalls(t *testing.T) {
	s, ctx := New(testDB(t)), t.Context()
	op, customer := uuid.NewString(), uuid.NewString()
	for i, kind := range []string{"registration_gift", "paid", "paid", "compensation", "commission"} {
		in := CreditInput{OperatorID: op, CustomerID: customer, Kind: kind, Amount: FromInt64([]int64{50, 100, 200, 30, 20}[i]), ActorID: op, BusinessKey: fmt.Sprint(i), Reason: "customer sale"}
		for range 2 {
			if _, err := s.IssueCredit(ctx, nil, in); err != nil {
				t.Fatal(err)
			}
		}
		in.Amount = FromInt64(1)
		if _, err := s.IssueCredit(ctx, nil, in); !errors.Is(err, ErrConflict) {
			t.Fatal(err)
		}
	}
	a, err := s.CustomerAssetSummary(ctx, nil, op, customer, time.Time{})
	if err != nil || a.OrdinaryRemainingATG.String() != "400" {
		t.Fatal(a, err)
	}
	rows, err := s.CreditMovements(ctx, nil, customer, nil, "", MovementFilter{}, 6)
	if err != nil || len(rows) != 5 {
		t.Fatal(rows, err)
	}
	at := time.Now().UTC()
	for _, amount := range []int64{394, 5} {
		key := fmt.Sprint(amount)
		h, err := s.ReserveCredits(ctx, nil, CreditReservation{op, customer, key, FromInt64(amount), at, at.Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		actual := amount
		if amount == 5 {
			actual = 8
		}
		for range 2 {
			result, err := s.SettleCredits(ctx, nil, op, customer, h.ID, key, FromInt64(actual), at)
			if err != nil || amount == 5 && (result.Shortfall.String() != "2" || result.Debited.String() != "6") {
				t.Fatal(result, err)
			}
			t.Log(key, result.Debited, result.Shortfall)
		}
	}
}
