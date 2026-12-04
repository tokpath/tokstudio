package ledger

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

// WaiveCustomerBalance posts an account holder's consent to give up the exact
// remaining payment balance as part of the formal closure transaction.
func (s *Service) WaiveCustomerBalance(ctx context.Context, tx *gorm.DB, operator, customer, evidence string, amount Decimal) error {
	if tx == nil || !amount.Valid() || amount.Sign() <= 0 || evidence == "" {
		return ErrScope
	}
	if err := lockCustomer(tx, operator, customer); err != nil {
		return err
	}
	wallet, err := s.FindAccount(ctx, tx, operator, customer, "customer:money")
	if err != nil {
		return err
	}
	wallet, err = s.AccountInTransaction(ctx, tx, wallet.ID)
	if err != nil {
		return err
	}
	if !wallet.Held.IsZero() || wallet.Balance.Cmp(amount) != 0 {
		return ErrHoldState
	}
	control, err := s.EnsureAccount(ctx, tx, Account{OperatorID: operator, OwnerID: operator, Purpose: "control:balance_waivers", Unit: MoneyUnit, AllowNegative: true})
	if err != nil {
		return err
	}
	_, err = s.Post(ctx, tx, Posting{OperatorID: operator, BusinessKey: "closure-balance-waiver:" + customer, Kind: "balance_closure_waiver", SourceID: customer, ActorID: customer, Reason: evidence, Lines: []Line{{wallet.ID, amount.Neg()}, {control.ID, amount}}})
	return err
}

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
	var paid int64
	if e := t.WithContext(ctx).Table("ledger_grant_sources s").Joins("JOIN ledger_grants g ON g.id=s.grant_id").Where("g.operator_id=? AND g.customer_id=? AND s.kind='paid' AND s.quantity-s.consumed-s.expired-s.cancelled>0", operator, customer).Count(&paid).Error; e != nil {
		return e
	}
	if paid > 0 {
		return ErrScope
	}
	external, err := s.ExternalWalletBalance(ctx, t, operator, customer)
	if err != nil {
		return err
	}
	if !external.BalanceATG.IsZero() {
		return ErrScope
	}
	return s.waiveCustomerGrants(ctx, t, operator, customer, "closure-gifts:"+key, actor, evidence, at)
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
	if err := s.waiveCustomerGrants(ctx, t, operator, customer, key, actor, evidence, at); err != nil {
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

func (s *Service) waiveCustomerGrants(ctx context.Context, t *gorm.DB, operator, customer, key, actor, evidence string, at time.Time) error {
	grants, e := s.CustomerGrants(ctx, t, operator, customer)
	if e != nil {
		return e
	}
	for _, g := range grants {
		a, e := s.AccountInTransaction(ctx, t, g.AccountID)
		if e != nil {
			return e
		}
		if a.Held.Sign() > 0 {
			return ErrHoldState
		}
		if a.Balance.IsZero() {
			continue
		}
		h, e := s.Reserve(ctx, t, Reservation{OperatorID: operator, BusinessKey: "waiver:" + key + ":" + g.ID, Purpose: "waiver", ExpiresAt: at.AddDate(10, 0, 0), Amounts: []Line{{g.AccountID, a.Balance}}})
		if e != nil {
			return e
		}
		if _, e = s.CancelReservedGrant(ctx, t, operator, customer, g.ID, h.ID, "waiver:"+key+":"+g.ID, actor, evidence, at); e != nil {
			return e
		}
	}
	return nil
}
