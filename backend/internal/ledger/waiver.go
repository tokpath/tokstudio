package ledger

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// CancelClosureGifts is invoked by the authenticated lifecycle coordinator in
// the same transaction that formally closes the customer. Purchased rights
// must already be consumed, expired or explicitly waived. This does not grant
// permission to waive a customer's paid rights, cash or commission balances.
func (s *Service) CancelClosureGifts(ctx context.Context, t *gorm.DB, operator, customer, key, actor, evidence string, at time.Time) error {
	if t == nil || operator == "" || customer == "" || key == "" || actor == "" || evidence == "" || at.IsZero() {
		return ErrScope
	}
	if e := lockCustomer(t, operator, customer); e != nil {
		return e
	}
	paid, err := s.HasProtectedCredits(ctx, t, operator, customer)
	if err != nil {
		return err
	}
	if paid {
		return ErrScope
	}
	external, err := s.ExternalWalletBalance(ctx, t, operator, customer)
	if err != nil {
		return err
	}
	if !external.BalanceATG.IsZero() {
		return ErrScope
	}
	return s.waiveOrdinary(ctx, t, operator, customer, "closure-gifts:"+key, actor, evidence, at)
}

// WaiveCustomerCredits applies the customer's recorded explicit waiver. It
// refuses to discard credits held by an unfinished operation.
func (s *Service) WaiveCustomerCredits(ctx context.Context, t *gorm.DB, operator, customer, key, actor, evidence string, at time.Time) error {
	if t == nil || key == "" || actor != customer || evidence == "" || at.IsZero() {
		return ErrScope
	}
	if err := lockCustomer(t, operator, customer); err != nil {
		return err
	}
	if err := s.waiveOrdinary(ctx, t, operator, customer, key, actor, evidence, at); err != nil {
		return err
	}
	account, err := externalAccount(t, operator, customer)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if account.Held.Sign() > 0 {
		return ErrHoldState
	}
	if account.Balance.IsZero() {
		return nil
	}
	control, err := s.EnsureAccount(ctx, t, Account{OperatorID: operator, OwnerID: operator, Purpose: "control:cancelled", Unit: "ATG", AllowNegative: true})
	if err != nil {
		return err
	}
	_, err = s.Post(ctx, t, Posting{
		OperatorID: operator, BusinessKey: "external-wallet-waiver:" + key, Kind: "external_wallet_waiver",
		SourceID: customer, ActorID: actor, Reason: evidence,
		Lines: []Line{{AccountID: account.ID, Amount: account.Balance.Neg()}, {AccountID: control.ID, Amount: account.Balance}},
	})
	return err
}

func (s *Service) waiveOrdinary(ctx context.Context, t *gorm.DB, operator, customer, key, actor, evidence string, at time.Time) error {
	a, err := s.FindAccount(ctx, t, operator, customer, OrdinaryATGAccountPurpose)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if a.Held.Sign() > 0 {
		return ErrHoldState
	}
	if a.Balance.IsZero() {
		return nil
	}
	control, err := s.EnsureAccount(ctx, t, Account{OperatorID: operator, OwnerID: operator, Purpose: "control:cancelled", Unit: "ATG", AllowNegative: true})
	if err != nil {
		return err
	}
	_, err = s.Post(ctx, t, Posting{OperatorID: operator, BusinessKey: "waiver:" + key, Kind: "credit_waiver", SourceID: customer, ActorID: actor, Reason: evidence, Lines: []Line{{a.ID, a.Balance.Neg()}, {control.ID, a.Balance}}})
	return err
}

// After consolidation we do not infer which purchase was spent. If a wallet
// ever received paid rights, require explicit consent for a positive remainder.
func (s *Service) HasProtectedCredits(ctx context.Context, t *gorm.DB, operator, customer string) (bool, error) {
	var paid bool
	err := t.WithContext(ctx).Raw(`SELECT EXISTS(SELECT 1 FROM ledger_accounts WHERE operator_id=? AND owner_id=? AND purpose=? AND balance>0)
 AND EXISTS(SELECT 1 FROM ledger_accounts a JOIN ledger_entries e ON a.id=e.account_id JOIN ledger_journal_identities k ON k.id=e.journal_id JOIN ledger_journals j ON j.id=k.id AND j.created_at=k.created_at
 WHERE a.owner_id=? AND a.purpose=? AND e.amount>0 AND j.kind IN ('grant','credit:paid','credit:commission','credit:usage_correction'))`, operator, customer, OrdinaryATGAccountPurpose, customer, OrdinaryATGAccountPurpose).Scan(&paid).Error
	return paid, err
}
