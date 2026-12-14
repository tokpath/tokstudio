package ledger

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

func walletTestChange(ctx context.Context, s *Service, op, customer, transaction, signature string, delta Decimal, at time.Time) (ExternalWalletEntry, error) {
	var entry ExternalWalletEntry
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		existing, found, err := s.ReplayExternalWallet(ctx, tx, op, transaction, signature)
		if err != nil || found {
			entry = existing
			return err
		}
		entry, err = s.ChangeExternalWallet(ctx, tx, ExternalWalletChange{
			OperatorID: op, CustomerID: customer, ActorID: op, TransactionID: transaction,
			Fingerprint: signature, Delta: delta, At: at,
		})
		return err
	})
	return entry, err
}

func seedWalletStock(t *testing.T, s *Service, op string) {
	t.Helper()
	err := s.within(t.Context(), nil, func(tx *gorm.DB) error {
		_, err := s.MoveStock(t.Context(), tx, op, op, "opening", "receipt", uuid.NewString(), "", FromInt64(400))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
func TestPostgresExternalWalletReplaysAcrossMonthsAndRacesWithModelHold(t *testing.T) {
	ctx := context.Background()
	s := New(testDB(t))
	op, customer := uuid.NewString(), uuid.NewString()
	seedWalletStock(t, s, op)
	nov := time.Date(2025, 11, 30, 23, 59, 59, 0, time.UTC)
	dec := nov.Add(2 * time.Second)
	type response struct {
		entry ExternalWalletEntry
		err   error
	}
	start := make(chan struct{})
	results := make(chan response, 2)
	for range 2 {
		go func() {
			<-start
			entry, err := walletTestChange(ctx, s, op, customer, "external-credit-1", "original", FromInt64(200), nov)
			results <- response{entry, err}
		}()
	}
	close(start)
	first, replay := <-results, <-results
	if first.err != nil || replay.err != nil || first.entry.EntryID != replay.entry.EntryID || first.entry.After.BalanceATG.String() != "200" {
		t.Fatalf("credit replay: %+v / %+v", first, replay)
	}
	if _, err := walletTestChange(ctx, s, op, customer, "external-credit-2", "next", FromInt64(200), dec); err != nil {
		t.Fatal(err)
	}
	if entry, err := walletTestChange(ctx, s, op, customer, "external-credit-1", "original", FromInt64(200), dec); err != nil || entry.EntryID != first.entry.EntryID || entry.After.BalanceATG.String() != "200" {
		t.Fatalf("changed historical snapshot: %+v, %v", entry, err)
	}
	if _, err := walletTestChange(ctx, s, op, uuid.NewString(), "external-credit-1", "different customer", FromInt64(200), dec); !errors.Is(err, ErrConflict) {
		t.Fatalf("operator transaction number was reused: %v", err)
	}
	if _, err := s.GetExternalWalletEntry(ctx, uuid.NewString(), "", first.entry.EntryID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("another operator saw this entry: %v", err)
	}
	rows, err := s.ListExternalWalletEntries(ctx, op, customer, nov, dec.Add(time.Second), time.Time{}, "", 3)
	if err != nil || len(rows) != 2 || rows[1].EntryID != first.entry.EntryID {
		t.Fatalf("cross-month entries: %+v, %v", rows, err)
	}
	var accounts int64
	if err := s.db.Model(&Account{}).Where("operator_id=? AND owner_id=? AND purpose=?", op, customer, ExternalATGAccountPurpose).Count(&accounts).Error; err != nil || accounts != 1 {
		t.Fatalf("wallet account count = %d, %v", accounts, err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	start = make(chan struct{})
	debits := make(chan error, 1)
	reservations := make(chan error, 1)
	go func() {
		<-start
		_, err := walletTestChange(ctx, s, op, customer, "racing-debit", "minus-350", FromInt64(-350), at)
		debits <- err
	}()
	go func() {
		<-start
		_, err := s.ReserveCredits(ctx, nil, CreditReservation{OperatorID: op, CustomerID: customer, BusinessKey: "racing-model", Estimate: FromInt64(350), At: at, ExpiresAt: at.Add(time.Hour)})
		reservations <- err
	}()
	close(start)
	debitErr, holdErr := <-debits, <-reservations
	if debitErr == nil {
		if !errors.Is(holdErr, ErrInsufficient) {
			t.Fatalf("debit won but reservation returned %v", holdErr)
		}
	} else {
		var insufficient *ExternalWalletInsufficient
		if holdErr != nil || !errors.As(debitErr, &insufficient) || insufficient.AvailableATG.String() != "50" {
			t.Fatalf("reservation won but debit returned %v, model error %v", debitErr, holdErr)
		}
	}
	if balance, err := s.ExternalWalletBalance(ctx, nil, op, customer); err != nil || balance.AvailableATG.String() != "50" {
		t.Fatalf("racing wallet balance: %+v, %v", balance, err)
	}
}

func TestPostgresExternalWalletFundsMixedUsageAndMovesOnTakeover(t *testing.T) {
	ctx := context.Background()
	s := New(testDB(t))
	op, customer, next, request := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	seedWalletStock(t, s, op)
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, amount := range []string{"1", "5"} {
		if _, err := s.IssueCredit(ctx, nil, CreditInput{OperatorID: op, CustomerID: customer, BusinessKey: amount, ActorID: op, Reason: "test", Kind: "manual_gift", Amount: MustDecimal(amount)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := walletTestChange(ctx, s, op, customer, "credit", "two", FromInt64(2), at); err != nil {
		t.Fatal(err)
	}
	reservation := CreditReservation{OperatorID: op, CustomerID: customer, BusinessKey: "usage:" + request, Estimate: FromInt64(2), At: at, ExpiresAt: at.Add(time.Minute)}
	hold, err := s.ReserveCredits(ctx, nil, reservation)
	if err != nil {
		t.Fatal(err)
	}
	if replay, err := s.ReserveCredits(ctx, nil, reservation); err != nil || replay.ID != hold.ID {
		t.Fatalf("replayed reservation omitted external allocation: %+v, %v", replay, err)
	}
	if balance, err := s.ExternalWalletBalance(ctx, nil, op, customer); err != nil || balance.HeldATG.String() != "2" {
		t.Fatalf("external hold was not first: %+v, %v", balance, err)
	}
	var debit ExternalWalletEntry
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		settled, err := s.SettleCredits(ctx, tx, op, customer, hold.ID, "consumption:"+request, MustDecimal("2.75"), at)
		if err != nil {
			return err
		}
		if settled.Debited.String() != "2.75" || settled.ExternalDebited == nil || settled.ExternalDebited.String() != "2" || settled.OrdinaryDebited().String() != "0.75" {
			t.Fatalf("mixed settlement used the wrong sources: %+v", settled)
		}
		debit, err = s.RecordExternalModelUsage(ctx, tx, op, customer, request, *settled.JournalID, *settled.ExternalDebited, at)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !debit.After.BalanceATG.IsZero() || !debit.After.HeldATG.IsZero() {
		t.Fatalf("settlement snapshot: %+v", debit)
	}
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		_, err := s.TransferCustomerAssets(ctx, tx, CustomerTransfer{
			FromOperatorID: op, ToOperatorID: next, TakeoverID: uuid.NewString(), CustomerID: customer,
			ActorID: next, Evidence: "channel takeover", At: at,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetExternalWalletEntry(ctx, next, "", debit.EntryID); !errors.Is(err, gorm.ErrRecordNotFound) {
		t.Fatalf("recipient could read original operator's wallet entry: %v", err)
	}
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		entry, err := s.ReverseExternalUsage(ctx, tx, next, customer, request, debit.EntryID, uuid.NewString(), next, "verified overcharge", MustDecimal("0.5"), at)
		if err == nil && (entry.Type != "correction" || entry.After.BalanceATG.String() != "0.5") {
			t.Fatalf("correction did not restore transferred pool: %+v", entry)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	incoming, err := s.CreditMovements(ctx, nil, customer, nil, "", MovementFilter{Direction: "in", Wallet: "external_atg"}, 10)
	if err != nil || len(incoming) < 2 || incoming[0].Kind != "external_usage_reversal" || incoming[0].RequestID != request || incoming[0].Amount.String() != "0.5" {
		t.Fatal(err, incoming)
	}
	outside, err := s.CreditMovements(ctx, nil, uuid.NewString(), nil, "", MovementFilter{EntryID: incoming[0].ID}, 1)
	if err != nil || len(outside) > 0 {
		t.Fatal("wallet detail leaked", err)
	}
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		return s.CancelClosureGifts(ctx, tx, next, customer, "closing", customer, "formal close", at)
	}); !errors.Is(err, ErrScope) {
		t.Fatalf("formal closure discarded external balance: %v", err)
	}
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		return s.WaiveCustomerCredits(ctx, tx, next, customer, "explicit-waiver", customer, "waive all ATG", at)
	}); err != nil {
		t.Fatal(err)
	}
	if balance, err := s.ExternalWalletBalance(ctx, nil, next, customer); err != nil || !balance.BalanceATG.IsZero() {
		t.Fatalf("explicit waiver failed: %+v, %v", balance, err)
	}
}

func TestTwoWalletBoundaries(t *testing.T) {
	for _, mode := range []string{"call", "debit"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			s := New(testDB(t))
			op, customer := uuid.NewString(), uuid.NewString()
			seedWalletStock(t, s, op)
			at := time.Now().UTC().Truncate(time.Microsecond)
			if _, err := s.IssueCredit(ctx, nil, CreditInput{OperatorID: op, CustomerID: customer, Kind: "paid", Amount: FromInt64(200), ActorID: op, BusinessKey: "purchase", Reason: "purchase"}); err != nil {
				t.Fatal(err)
			}
			if _, err := walletTestChange(ctx, s, op, customer, "issue", "issued", FromInt64(400), at); err != nil {
				t.Fatal(err)
			}
			amount := int64(450)
			if mode == "debit" {
				amount = 50
			}
			h, err := s.ReserveCredits(ctx, nil, CreditReservation{op, customer, "usage:test", FromInt64(amount), at, at.Add(time.Minute)})
			if err != nil {
				t.Fatal(err)
			}
			check := func(total, held, stock, ordinary int64) {
				t.Helper()
				e, err := s.ExternalWalletBalance(ctx, nil, op, customer)
				if err != nil || e.BalanceATG.Cmp(FromInt64(total)) != 0 || e.HeldATG.Cmp(FromInt64(held)) != 0 {
					t.Fatal(e, err)
				}
				a, err := s.FindAccount(ctx, nil, op, customer, OrdinaryATGAccountPurpose)
				if err != nil || a.Balance.Cmp(FromInt64(ordinary)) != 0 || a.Held.Sign() != 0 {
					t.Fatal(a, err)
				}
				b, err := s.Stock(ctx, nil, op)
				if err != nil || b.Balance.Cmp(FromInt64(stock)) != 0 {
					t.Fatal(b, err)
				}
				t.Logf("external=%s held=%s ordinary=%s stock=%s", e.BalanceATG, e.HeldATG, a.Balance, b.Balance)
			}
			reject := func(n int64) {
				t.Helper()
				var insufficient *ExternalWalletInsufficient
				if _, err := walletTestChange(ctx, s, op, customer, "rejected", "reject", FromInt64(-n), at); !errors.As(err, &insufficient) {
					t.Fatal(err)
				}
			}
			if mode == "debit" {
				reject(351)
				check(400, 50, 0, 200)
				for range 2 {
					if _, err := walletTestChange(ctx, s, op, customer, "return", "returned", FromInt64(-350), at); err != nil {
						t.Fatal(err)
					}
					check(50, 50, 350, 200)
				}
			} else {
				err := s.db.Transaction(func(tx *gorm.DB) error {
					r, err := s.SettleCredits(ctx, tx, op, customer, h.ID, "consumption:test", FromInt64(450), at)
					if err != nil {
						return err
					}
					if r.Debited.String() != "450" || r.ExternalDebited == nil || r.ExternalDebited.String() != "400" {
						return errors.New("missed priority")
					}
					_, err = s.RecordExternalModelUsage(ctx, tx, op, customer, uuid.NewString(), *r.JournalID, *r.ExternalDebited, at)
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
				reject(1)
				check(0, 0, 0, 150)
			}
		})
	}
}
