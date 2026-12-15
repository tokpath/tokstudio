package atg

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	pc "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type CommissionBalance struct {
	Balance   Amount `json:"balance"`
	Settled   Amount `json:"settled"`
	Held      Amount `json:"held"`
	Available Amount `json:"available"`
}

func (s *Service) CommissionBalance(ctx context.Context, op, customer string) (CommissionBalance, error) {
	var out CommissionBalance
	err := s.DB.WithContext(ctx).Raw(`SELECT a.balance,a.held,a.balance-a.held AS available,
 coalesce((SELECT sum(quantity) FROM atg_payouts p WHERE p.operator_id=a.operator_id AND p.customer_id=a.owner_id AND p.status IN ('paid','converted')),0) AS settled
 FROM ledger_accounts a WHERE a.operator_id=? AND a.owner_id=? AND a.purpose=? AND a.unit='ATG'`, op, customer, ledger.CommissionATGAccountPurpose).Scan(&out).Error
	return out, err
}

func (s *Service) commissionAccount(ctx context.Context, t *gorm.DB, op, customer string) (ledger.Account, error) {
	return s.Ledger.EnsureAccount(ctx, t, ledger.Account{OperatorID: op, OwnerID: customer, Purpose: ledger.CommissionATGAccountPurpose, Unit: "ATG"})
}
func (s *Service) moveCommission(ctx context.Context, t *gorm.DB, op, customer, actor, id, kind, hold string, delta Amount) error {
	account, err := s.commissionAccount(ctx, t, op, customer)
	if err != nil {
		return err
	}
	control, err := s.Ledger.EnsureAccount(ctx, t, ledger.Account{OperatorID: op, OwnerID: op, Purpose: "control:credits", Unit: "ATG", AllowNegative: true})
	if err != nil {
		return err
	}
	p := ledger.Posting{OperatorID: op, ActorID: actor, BusinessKey: kind + ":" + id, SourceID: id, Kind: kind, Reason: kind, Lines: []ledger.Line{{AccountID: account.ID, Amount: delta}, {AccountID: control.ID, Amount: delta.Neg()}}}
	if hold != "" {
		_, err = s.Ledger.Capture(ctx, t, hold, p, nil)
	} else {
		_, err = s.Ledger.Post(ctx, t, p)
	}
	if errors.Is(err, ledger.ErrInsufficient) {
		return ErrCommission
	}
	return err
}

type Payout struct {
	ID          string     `json:"id"`
	OperatorID  string     `json:"operator_id"`
	CustomerID  string     `json:"customer_id"`
	BusinessKey string     `json:"-"`
	Fingerprint string     `json:"-"`
	Quantity    Amount     `json:"quantity"`
	Currency    string     `json:"currency"`
	Amount      Amount     `json:"amount"`
	Rate        Amount     `json:"rate"`
	RateDate    time.Time  `json:"rate_date"`
	RateSource  string     `json:"rate_source,omitempty"`
	FetchedAt   *time.Time `json:"fetched_at,omitempty"`
	QuotedAt    *time.Time `json:"quoted_at,omitempty"`
	Destination string     `json:"-"`
	HoldID      *string    `json:"-"`
	Status      string     `json:"status"`
	StaffID     *string    `json:"-"`
	Note        string     `json:"note"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

func (Payout) TableName() string { return "atg_payouts" }

type PayoutTerms struct {
	Conversion
	Quantity        Amount    `json:"quantity"`
	Amount          Amount    `json:"amount"`
	CustomerID      string    `json:"customer_id"`
	OperatorID      string    `json:"operator_id"`
	ValidUntil      time.Time `json:"valid_until"`
	SettingsVersion int64     `json:"settings_version"`
}
type PayoutQuote struct {
	PayoutTerms
	Token string `json:"token"`
}

func (s *Service) QuotePayout(ctx context.Context, op, customer, code string, qty Amount) (PayoutQuote, error) {
	var out PayoutQuote
	if !positive(qty) {
		return out, ErrInvalid
	}
	if err := s.customer(ctx, s.DB, op, customer, false); err != nil {
		return out, err
	}
	config, err := s.Settings(ctx, nil, op)
	if err != nil {
		return out, err
	}
	if !slices.Contains(config.Currencies, code) || qty.Cmp(config.WithdrawalMinimum) < 0 {
		return out, ErrInvalid
	}
	available, err := s.CommissionBalance(ctx, op, customer)
	if err != nil {
		return out, err
	}
	if available.Available.Cmp(qty) < 0 {
		return out, ErrCommission
	}
	conversion, err := s.conversion(ctx, code, op, PaymentMethod{})
	if err != nil {
		return out, err
	}
	amount := conversion.payment(qty.Rat(), false)
	if !positive(amount) {
		return out, ErrInvalid
	}
	out.PayoutTerms = PayoutTerms{Conversion: conversion, Quantity: qty, Amount: amount, CustomerID: customer, OperatorID: op, ValidUntil: time.Now().UTC().Add(2 * time.Minute), SettingsVersion: config.Version}
	out.Token, err = s.sign(struct{ Payout PayoutTerms }{out.PayoutTerms})
	return out, err
}

type Redemption struct {
	BusinessKey string `json:"business_key"`
	Quantity    Amount `json:"quantity"`
	Token       string `json:"token"`
	Destination string `json:"destination"`
}

func (s *Service) Redeem(ctx context.Context, tx *gorm.DB, op, customer string, in Redemption) (Payout, error) {
	var result Payout
	if !required(in.BusinessKey, 150) || !positive(in.Quantity) {
		return result, ErrInvalid
	}
	convert := in.Token == ""
	var authorized struct{ Payout PayoutTerms }
	if convert && in.Destination != "" {
		return result, ErrInvalid
	}
	if !convert {
		if !required(in.Destination, 1000) || s.verify(in.Token, &authorized) != nil {
			return result, ErrQuote
		}
		q := authorized.Payout
		if q.OperatorID != op || q.CustomerID != customer || in.Quantity.Cmp(q.Quantity) != 0 {
			return result, ErrQuote
		}
	}
	fp := fingerprint(in)
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if err := lock(t, "redemption:"+customer); err != nil {
			return err
		}
		err := t.Where("customer_id=? AND business_key=?", customer, in.BusinessKey).Take(&result).Error
		if err == nil {
			if result.OperatorID != op || result.Fingerprint != fp {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err = s.customer(ctx, t, op, customer, true); err != nil {
			return err
		}
		if err = s.Organization.RequireCustomerAction(ctx, t, customer, op, "activity"); err != nil {
			return err
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		_, state, err := s.Incentives.PromotionStatus(ctx, t, op, customer, at)
		if err != nil {
			return err
		}
		if state.ReleaseBlocked {
			return ErrCommission
		}
		result = Payout{ID: uuid.NewString(), OperatorID: op, CustomerID: customer, BusinessKey: in.BusinessKey, Fingerprint: fp, Quantity: in.Quantity, CreatedAt: at}
		if convert {
			if err = s.moveCommission(ctx, t, op, customer, customer, result.ID, "commission_transfer", "", in.Quantity.Neg()); err != nil {
				return err
			}
			if _, err = s.Ledger.IssueCredit(ctx, t, ledger.CreditInput{OperatorID: op, CustomerID: customer, ActorID: customer, BusinessKey: "commission:" + result.ID, Reason: "commission conversion", SourceID: result.ID, Kind: "commission", Amount: in.Quantity}); err != nil {
				return err
			}
			result.Currency, result.Rate, result.RateDate, result.Amount, result.Status, result.CompletedAt = "ATG", ledger.FromInt64(1), at, in.Quantity, "converted", &at
		} else {
			q := authorized.Payout
			rules, err := s.Settings(ctx, t, op)
			if err != nil {
				return err
			}
			if !at.Before(q.ValidUntil) || rules.Version != q.SettingsVersion {
				return ErrQuote
			}
			result.Destination, err = pc.Seal(s.Secret, strings.TrimSpace(in.Destination))
			if err != nil {
				return err
			}
			wallet, err := s.commissionAccount(ctx, t, op, customer)
			if err != nil {
				return err
			}
			// Staff resolve these holds by actually paying or declining a request.
			hold, err := s.Ledger.Reserve(ctx, t, ledger.Reservation{OperatorID: op, BusinessKey: "commission:" + result.ID, Purpose: "commission_withdrawal", ExpiresAt: at.AddDate(100, 0, 0), Amounts: []ledger.Line{{AccountID: wallet.ID, Amount: q.Quantity}}})
			if errors.Is(err, ledger.ErrInsufficient) {
				return ErrCommission
			}
			if err != nil {
				return err
			}
			result.HoldID, result.Status = &hold.ID, "pending"
			result.Currency, result.Rate, result.RateDate, result.Amount = q.Currency, q.Rate, q.RateDate, q.Amount
			result.RateSource, result.FetchedAt = q.RateSource, &q.FetchedAt
			if q.RateSource != payments.ReferenceSource {
				result.QuotedAt = &q.RateDate
			}
		}
		return t.Create(&result).Error
	})
	return result, err
}

func (s *Service) Destination(ctx context.Context, op, actor, id string) (string, error) {
	if !validID(id) {
		return "", ErrInvalid
	}
	if err := s.Organization.RequirePermission(ctx, nil, actor, op, "withdrawals.manage"); err != nil {
		return "", err
	}
	var payout Payout
	if err := s.DB.WithContext(ctx).Where("operator_id=? AND id=? AND status='pending'", op, id).Take(&payout).Error; err != nil {
		return "", err
	}
	return pc.Open(s.Secret, payout.Destination)
}
func (s *Service) ResolvePayout(ctx context.Context, tx *gorm.DB, op, actor, id, status, note string) (Payout, error) {
	var p Payout
	if !validID(id) || status != "paid" && status != "declined" || !required(note, 500) {
		return p, ErrInvalid
	}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if err := s.Organization.RequirePermission(ctx, t, actor, op, "withdrawals.manage"); err != nil {
			return err
		}
		if err := t.Clauses(clause.Locking{Strength: "UPDATE"}).Where("operator_id=? AND id=?", op, id).Take(&p).Error; err != nil {
			return err
		}
		if p.Status == status && p.Note == note {
			return nil
		}
		if p.Status != "pending" || p.HoldID == nil {
			return ErrConflict
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		if status == "paid" {
			if err = s.moveCommission(ctx, t, op, p.CustomerID, actor, id, "commission_withdrawal", *p.HoldID, p.Quantity.Neg()); err != nil {
				return err
			}
		} else {
			if _, err = s.Ledger.Release(ctx, t, op, *p.HoldID, "withdrawal:"+p.ID); err != nil {
				return err
			}
		}
		p.CompletedAt, p.StaffID, p.Note, p.Status = &at, &actor, note, status
		return t.Save(&p).Error
	})
	return p, err
}
