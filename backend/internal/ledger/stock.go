package ledger

import (
	"context"
	"gorm.io/gorm"
	"time"
)

// Stock reuses the operator's original procurement account. Account.Balance is
// the physical stock and Account.Held is entirely reserved for promised grants.
// Customer inference never reads or writes this account.
func (s *Service) Stock(ctx context.Context, tx *gorm.DB, operator string) (Account, error) {
	return s.EnsureAccount(ctx, tx, Account{OperatorID: operator, OwnerID: operator, Purpose: "procurement:atg", Unit: "ATG"})
}

func (s *Service) ReserveStock(ctx context.Context, tx *gorm.DB, operator, key string, amount Decimal, until time.Time) (Hold, error) {
	if tx == nil || amount.Sign() <= 0 {
		return Hold{}, ErrAmount
	}
	stock, err := s.Stock(ctx, tx, operator)
	if err != nil {
		return Hold{}, err
	}
	return s.Reserve(ctx, tx, Reservation{OperatorID: operator, BusinessKey: "stock:" + key, Purpose: "atg_delivery", ExpiresAt: until, Amounts: []Line{{AccountID: stock.ID, Amount: amount}}})
}

// MoveStock transfers signed ATG to/from an operator's issuance account. Debits
// under a customer promise consume that hold, releasing any unused remainder.
// The corresponding grant / transfer must commit in the same transaction.
func (s *Service) MoveStock(ctx context.Context, tx *gorm.DB, operator, actor, key, kind, source, holdID string, delta Decimal) (Journal, error) {
	if tx == nil || delta.IsZero() || holdID != "" && delta.Sign() > 0 {
		return Journal{}, ErrScope
	}
	stock, err := s.Stock(ctx, tx, operator)
	if err != nil {
		return Journal{}, err
	}
	control, err := s.EnsureAccount(ctx, tx, Account{OperatorID: operator, OwnerID: operator, Purpose: "control:credits", Unit: "ATG", AllowNegative: true})
	if err != nil {
		return Journal{}, err
	}
	post := Posting{OperatorID: operator, BusinessKey: "stock:" + key, Kind: "stock_" + kind, ActorID: actor, Reason: kind, SourceID: source,
		Lines: []Line{{stock.ID, delta}, {control.ID, delta.Neg()}}}
	if holdID != "" {
		return s.Capture(ctx, tx, holdID, post, nil)
	}
	return s.Post(ctx, tx, post)
}
