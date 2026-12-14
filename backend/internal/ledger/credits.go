package ledger

import (
	"context"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const OrdinaryATGAccountPurpose = "customer:atg:ordinary"

type CreditInput struct {
	OperatorID, CustomerID, BusinessKey, ActorID, Reason string
	Kind, SourceID                                       string
	Amount                                               Decimal
}

type CreditResult struct {
	Requested       Decimal  `json:"requested"`
	Debited         Decimal  `json:"debited"`
	Shortfall       Decimal  `json:"shortfall"`
	JournalID       *string  `json:"journal_id,omitempty"`
	ExternalDebited *Decimal `json:"external_debited,omitempty"`
	ExternalEntryID *string  `json:"external_entry_id,omitempty"`
}

func (r CreditResult) OrdinaryDebited() Decimal {
	if r.ExternalDebited != nil {
		return r.Debited.Sub(*r.ExternalDebited)
	}
	return r.Debited
}

func lockCustomer(t *gorm.DB, operator, customer string) error {
	return t.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", operator+":credits:"+customer).Error
}

// IssueCredit records the source once, on the balanced journal. Nothing is
// allocated to individual purchases during later calls or corrections.
func (s *Service) IssueCredit(ctx context.Context, tx *gorm.DB, in CreditInput) (Journal, error) {
	switch in.Kind {
	case "paid", "registration_gift", "manual_gift", "compensation", "commission", "usage_correction":
	default:
		return Journal{}, ErrScope
	}
	if in.BusinessKey == "" || in.CustomerID == "" || in.OperatorID == "" || in.ActorID == "" || in.Reason == "" || !in.Amount.Valid() || in.Amount.Sign() <= 0 {
		return Journal{}, ErrAmount
	}
	if in.SourceID == "" {
		in.SourceID = in.BusinessKey
	}
	var journal Journal
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if err := lockCustomer(t, in.OperatorID, in.CustomerID); err != nil {
			return err
		}
		a, err := s.EnsureAccount(ctx, t, Account{OperatorID: in.OperatorID, OwnerID: in.CustomerID, Purpose: OrdinaryATGAccountPurpose, Unit: "ATG"})
		if err != nil {
			return err
		}
		control, err := s.creditControl(ctx, t, in.OperatorID)
		if err != nil {
			return err
		}
		journal, err = s.Post(ctx, t, Posting{OperatorID: in.OperatorID, BusinessKey: "grant:" + in.BusinessKey, Kind: "credit:" + in.Kind, SourceID: in.SourceID, ActorID: in.ActorID, Reason: in.Reason, Lines: []Line{{a.ID, in.Amount}, {control.ID, in.Amount.Neg()}}})
		return err
	})
	return journal, err
}
func (s *Service) creditControl(ctx context.Context, t *gorm.DB, op string) (Account, error) {
	return s.EnsureAccount(ctx, t, Account{OperatorID: op, OwnerID: op, Purpose: "control:credits", Unit: "ATG", AllowNegative: true})
}

type CreditReservation struct {
	OperatorID, CustomerID, BusinessKey string
	Estimate                            Decimal
	At, ExpiresAt                       time.Time
}

func spendable(t *gorm.DB, op, customer string) *gorm.DB {
	return t.Where("operator_id=? AND owner_id=? AND unit='ATG' AND purpose IN ?", op, customer, []string{ExternalATGAccountPurpose, OrdinaryATGAccountPurpose})
}

// Always lock by ID. Spend the external balance first, including when the
// final cost exceeds the hold. No call reads the funding history.
func creditAccounts(t *gorm.DB, op, customer string) ([]Account, error) {
	var accounts []Account
	err := spendable(t, op, customer).Clauses(clause.Locking{Strength: "UPDATE"}).Order("id").Find(&accounts).Error
	if len(accounts) == 2 && accounts[0].Purpose != ExternalATGAccountPurpose {
		accounts[0], accounts[1] = accounts[1], accounts[0]
	}
	return accounts, err
}
func accountAmounts(accounts []Account, parts []HoldAllocation) (map[string]Decimal, error) {
	held := map[string]Decimal{}
	for _, part := range parts {
		found := false
		for _, a := range accounts {
			if a.ID == part.AccountID {
				found = true
				break
			}
		}
		if !found {
			return nil, ErrScope
		}
		held[part.AccountID] = held[part.AccountID].Add(part.Amount)
	}
	return held, nil
}
func allocateCredits(accounts []Account, held map[string]Decimal, amount Decimal) ([]Line, Decimal) {
	var lines []Line
	for _, a := range accounts {
		take := minimum(amount, a.Available().Add(held[a.ID]))
		if take.Sign() > 0 {
			lines = append(lines, Line{a.ID, take})
			amount = amount.Sub(take)
		}
		if amount.IsZero() {
			break
		}
	}
	return lines, amount
}

func minimum(a, b Decimal) Decimal {
	if a.Cmp(b) < 0 {
		return a
	}
	return b
}

func (s *Service) ReserveCredits(ctx context.Context, tx *gorm.DB, in CreditReservation) (Hold, error) {
	if in.Estimate.Sign() <= 0 || !in.Estimate.Valid() {
		return Hold{}, ErrAmount
	}
	var out Hold
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if e := lockCustomer(t, in.OperatorID, in.CustomerID); e != nil {
			return e
		}
		accounts, e := creditAccounts(t, in.OperatorID, in.CustomerID)
		if e != nil {
			return e
		}
		e = t.Where("id=(SELECT id FROM ledger_hold_identities WHERE operator_id=? AND business_key=?) AND created_at=(SELECT created_at FROM ledger_hold_identities WHERE operator_id=? AND business_key=?)", in.OperatorID, in.BusinessKey, in.OperatorID, in.BusinessKey).Take(&out).Error
		if e == nil {
			if out.Purpose != "model" || !out.ExpiresAt.Equal(in.ExpiresAt) {
				return ErrConflict
			}
			var parts []HoldAllocation
			if e = t.Where("hold_id=? AND hold_created_at=?", out.ID, out.CreatedAt).Find(&parts).Error; e != nil {
				return e
			}
			amounts, e := accountAmounts(accounts, parts)
			if e != nil {
				return e
			}
			sum := Zero()
			for _, amount := range amounts {
				sum = sum.Add(amount)
			}
			if sum.Cmp(in.Estimate) != 0 {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		lines, missing := allocateCredits(accounts, nil, in.Estimate)
		if missing.Sign() > 0 {
			return ErrInsufficient
		}
		out, e = s.Reserve(ctx, t, Reservation{in.OperatorID, in.BusinessKey, "model", in.ExpiresAt, lines})
		return e
	})
	return out, err
}

// Reconstruct an idempotent response from the resolved hold and actual
// journal. Only the exceptional uncovered amount is stored on the hold.
func replayCredits(t *gorm.DB, h Hold, key string, actual Decimal, accounts []Account) (CreditResult, error) {
	result := CreditResult{Requested: actual, Shortfall: h.ShortfallATG, JournalID: h.JournalID}
	if h.ResolutionKey == nil || *h.ResolutionKey != key {
		return result, ErrConflict
	}
	if h.Status == "released" && actual.IsZero() {
		return result, nil
	}
	if h.Status != "captured" || h.JournalID == nil {
		return result, ErrHoldState
	}
	var entries []Entry
	if err := t.Where("journal_id=? AND amount<0", *h.JournalID).Find(&entries).Error; err != nil {
		return result, err
	}
	for _, e := range entries {
		found := false
		for _, a := range accounts {
			if a.ID != e.AccountID {
				continue
			}
			amount := e.Amount.Neg()
			result.Debited = result.Debited.Add(amount)
			if a.Purpose == ExternalATGAccountPurpose {
				result.ExternalDebited = &amount
			}
			found = true
		}
		if !found {
			return result, ErrScope
		}
	}
	if actual.Cmp(result.Debited.Add(h.ShortfallATG)) != 0 {
		return result, ErrConflict
	}
	return result, nil
}
func (s *Service) SettleCredits(ctx context.Context, tx *gorm.DB, op, customer, holdID, key string, actual Decimal, at time.Time) (CreditResult, error) {
	if holdID == "" {
		return CreditResult{}, ErrScope
	}
	return s.settleCredits(ctx, tx, op, customer, holdID, key, actual)
}

// The usage request lock is the idempotency boundary when no hold was needed.
func (s *Service) SettleUnreservedCredits(ctx context.Context, tx *gorm.DB, op, customer, key string, actual Decimal, at time.Time) (CreditResult, error) {
	if tx == nil {
		return CreditResult{}, ErrScope
	}
	return s.settleCredits(ctx, tx, op, customer, "", key, actual)
}
func (s *Service) settleCredits(ctx context.Context, tx *gorm.DB, operator, customer, holdID, key string, actual Decimal) (CreditResult, error) {
	if actual.Sign() < 0 || !actual.Valid() || strings.TrimSpace(key) == "" {
		return CreditResult{}, ErrAmount
	}
	result := CreditResult{Requested: actual}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if e := lockCustomer(t, operator, customer); e != nil {
			return e
		}
		accounts, e := creditAccounts(t, operator, customer)
		if e != nil {
			return e
		}
		var held map[string]Decimal
		var hold Hold
		if holdID != "" {
			if e = t.Where("id=? AND operator_id=? AND purpose='model' AND created_at=(SELECT created_at FROM ledger_hold_identities WHERE id=?)", holdID, operator, holdID).Take(&hold).Error; e != nil {
				return e
			}
			var allocations []HoldAllocation
			if e = t.Where("hold_id=? AND hold_created_at=?", holdID, hold.CreatedAt).Find(&allocations).Error; e != nil {
				return e
			}
			held, e = accountAmounts(accounts, allocations)
			if e != nil || len(held) == 0 {
				return ErrScope
			}
			if hold.Status != "active" {
				result, e = replayCredits(t, hold, key, actual, accounts)
				return e
			}
		}
		lines, missing := allocateCredits(accounts, held, actual)
		result.Debited, result.Shortfall = actual.Sub(missing), missing
		if result.Debited.IsZero() {
			if holdID != "" {
				_, e = s.Release(ctx, t, operator, holdID, key)
			}
			return e
		}
		control, e := s.creditControl(ctx, t, operator)
		if e != nil {
			return e
		}
		p := Posting{OperatorID: operator, BusinessKey: key, Kind: "usage", SourceID: strings.TrimPrefix(key, "usage:"), ActorID: "system:metering", Reason: "confirmed model usage", Lines: []Line{{control.ID, result.Debited}}}
		extra := map[string]bool{}
		for _, l := range lines {
			p.Lines = append(p.Lines, Line{l.AccountID, l.Amount.Neg()})
			extra[l.AccountID] = true
			if accounts[0].ID == l.AccountID && accounts[0].Purpose == ExternalATGAccountPurpose {
				n := l.Amount
				result.ExternalDebited = &n
			}
		}
		var j Journal
		if holdID == "" {
			j, e = s.Post(ctx, t, p)
		} else {
			j, e = s.Capture(ctx, t, holdID, p, extra)
		}
		if e != nil {
			return e
		}
		if holdID != "" && missing.Sign() > 0 {
			if e = t.Model(&Hold{}).Where("id=? AND created_at=?", holdID, hold.CreatedAt).UpdateColumn("shortfall_atg", missing).Error; e != nil {
				return e
			}
		}
		result.JournalID = &j.ID
		return nil
	})
	return result, err
}
