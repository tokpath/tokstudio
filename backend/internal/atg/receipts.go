package atg

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Receipt is a bank statement submitted by an authorized staff member.
// Neither a browser return nor a customer-provided status can call Receive.
type Receipt struct {
	OrderID   string    `json:"order_id"`
	Reference string    `json:"reference"`
	Currency  string    `json:"currency"`
	Amount    Amount    `json:"amount"`
	PaidAt    time.Time `json:"paid_at"`
	Note      string    `json:"note"`
}

type Payment struct {
	ReceivingAddress string     `json:"receiving_address,omitempty"`
	ID               string     `json:"id"`
	OperatorID       string     `json:"operator_id"`
	OrderID          string     `json:"order_id"`
	Reference        string     `json:"reference"`
	Currency         string     `json:"currency"`
	Amount           Amount     `json:"amount"`
	Provider         string     `json:"provider"`
	StaffID          *string    `json:"staff_id,omitempty"`
	Note             string     `json:"note"`
	PaidAt           *time.Time `json:"paid_at,omitempty"`
	NotifiedAt       *time.Time `json:"notified_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	ExceptionCode    string     `json:"exception_code,omitempty"`
	ResolvedAt       *time.Time `json:"resolved_at,omitempty"`
	ResolvedBy       *string    `json:"resolved_by,omitempty"`
	Resolution       string     `json:"resolution,omitempty"`
	Supplied         bool       `json:"supplied"`
}

func (Payment) TableName() string { return "atg_receipts" }

type Received struct {
	Order     Order    `json:"order"`
	Payment   Payment  `json:"payment"`
	Exception *Payment `json:"exception,omitempty"`
}

func (s *Service) Receive(ctx context.Context, tx *gorm.DB, op, actor string, in Receipt) (Received, error) {
	if usdtReference(in.Reference) || strings.HasPrefix(strings.ToLower(strings.TrimSpace(in.Reference)), "kvoucher:") {
		return Received{}, ErrInvalid
	}
	return s.recordPaid(ctx, tx, op, actor, in, Offline, nil)
}

func (s *Service) recordPaid(ctx context.Context, tx *gorm.DB, op, actor string, in Receipt, provider string, notified *time.Time) (Received, error) {
	var result Received
	in.Reference = strings.TrimSpace(in.Reference)
	in.PaidAt = in.PaidAt.UTC().Truncate(time.Microsecond)
	if !validID(in.OrderID) || !positive(in.Amount) || in.Currency == "" || currencyCode(in.Currency) != in.Currency ||
		fiat(in.Amount.Rat(), in.Currency, false).Cmp(in.Amount) != 0 || in.PaidAt.IsZero() ||
		!required(in.Reference, 160) || !textOK(in.Note, 500) {
		return result, ErrInvalid
	}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if provider == Offline {
			if err := s.Organization.RequirePermission(ctx, t, actor, op, "payments.manage"); err != nil {
				return err
			}
		}
		if err := lock(t, "receipt:"+op+":"+in.Reference); err != nil {
			return err
		}
		o := &result.Order
		if err := t.Clauses(clause.Locking{Strength: "UPDATE"}).Take(o, "id=? AND operator_id=? AND created_at=(SELECT created_at FROM atg_order_identities WHERE id=?)", in.OrderID, op, in.OrderID).Error; err != nil {
			return err
		}
		if o.Snapshot.Quote.Provider != provider {
			return ErrReceipt
		}
		p := &result.Payment
		err := t.Take(p, "operator_id=? AND reference=?", op, in.Reference).Error
		if err == nil {
			if p.OrderID != o.ID || p.Currency != in.Currency || p.Amount.Cmp(in.Amount) != 0 || p.Provider != provider ||
				p.PaidAt == nil || !p.PaidAt.Equal(in.PaidAt) || provider == Offline && p.Note != in.Note {
				return ErrReceipt
			}
			if notified != nil && p.NotifiedAt == nil {
				p.NotifiedAt = notified
				if err = t.Model(p).Update("notified_at", *notified).Error; err != nil {
					return err
				}
			}
			if p.ExceptionCode != "" {
				result.Exception = p
				return nil
			}
			if o.CompletedAt == nil && o.Status == "pending" && o.ReceiptID != nil && *o.ReceiptID == p.ID {
				return s.attemptDelivery(ctx, t, o)
			}
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		var used bool
		if err = t.Raw("SELECT EXISTS(SELECT 1 FROM atg_supplies WHERE supplier_id=? AND reference=?)", op, in.Reference).Scan(&used).Error; err != nil {
			return err
		}
		if used {
			return ErrReceipt
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		if in.PaidAt.After(at.Add(5 * time.Second)) {
			return ErrInvalid
		}
		if o.Status == "pending" && !at.Before(o.ExpiresAt) {
			if err = s.closeLocked(ctx, t, o, at); err != nil {
				return err
			}
		}
		*p = Payment{ID: uuid.NewString(), OperatorID: op, OrderID: o.ID, Reference: in.Reference, Currency: in.Currency, ReceivingAddress: o.Snapshot.Address,
			Amount: in.Amount, Provider: provider, PaidAt: &in.PaidAt, NotifiedAt: notified, CreatedAt: at, Note: in.Note}
		if provider == Offline {
			p.StaffID = &actor
		}
		switch {
		case o.ReceiptID != nil || o.CompletedAt != nil:
			p.ExceptionCode = "duplicate"
		case o.Currency != p.Currency || o.Amount.Cmp(p.Amount) != 0:
			p.ExceptionCode = "mismatch"
		case p.PaidAt.Before(o.receiptStart()):
			p.ExceptionCode = "before_order"
		case p.PaidAt.After(o.ReceiptDeadline()):
			p.ExceptionCode = "late"
		case o.Status != "pending":
			p.ExceptionCode = "closed"
		}
		if err = t.Create(p).Error; err != nil {
			return err
		}
		if p.ExceptionCode == "closed" && usdt.Supported(provider) && p.eligible(*o) {
			if err = s.autoSupplement(ctx, t, o, p, at); err != nil {
				return err
			}
		}
		if p.ExceptionCode != "" {
			result.Exception = p
			if provider != Offline && o.NextCheckAt != nil {
				return t.Model(o).Update("next_check_at", nil).Error
			}
			return nil
		}
		if o.CompletedAt != nil {
			return nil
		}
		o.ReceiptID = &p.ID
		o.NextCheckAt = nil
		if err = t.Model(o).Updates(map[string]any{"receipt_id": p.ID, "next_check_at": nil}).Error; err != nil {
			return err
		}
		return s.attemptDelivery(ctx, t, o)
	})
	return result, err
}

// Keep a confirmed receipt even if a downstream posting fails. The savepoint
// contains the entire stock debit, customer credit, KOL and commission update.
func (s *Service) attemptDelivery(ctx context.Context, t *gorm.DB, o *Order) error {
	at, err := now(t)
	if err != nil {
		return err
	}
	if o.Status != "pending" || o.CompletedAt != nil || o.ReceiptID == nil {
		return ErrConflict
	}
	if !at.Before(o.ExpiresAt) {
		return s.closeLocked(ctx, t, o, at)
	}
	candidate := *o
	err = t.Transaction(func(tx *gorm.DB) error {
		return s.deliver(ctx, tx, &candidate, "system:confirmed-receipt", at, false)
	})
	if err == nil {
		*o = candidate
		return nil
	}
	o.RetryCount++
	o.DeliveryError = "posting_failed"
	if errors.Is(err, ErrStock) {
		o.DeliveryError = "stock"
	}
	next := at.Add(min(90*time.Second, 5*time.Second<<min(o.RetryCount-1, 5)))
	if next.After(o.ExpiresAt) {
		next = o.ExpiresAt
	}
	o.RetryAt = &next
	return t.Model(o).Updates(map[string]any{"retry_count": o.RetryCount, "retry_at": next, "delivery_error": o.DeliveryError}).Error
}

func (s *Service) deliver(ctx context.Context, t *gorm.DB, o *Order, actor string, at time.Time, supplement bool) error {
	if o.CompletedAt != nil || o.CreditJournalID != nil || o.ReceiptID == nil {
		return ErrConflict
	}
	if err := s.customer(ctx, t, o.OperatorID, o.CustomerID, true); err != nil {
		return err
	}
	if err := s.Incentives.LockBusiness(ctx, t, o.OperatorID); err != nil {
		return err
	}
	hold := o.HoldID
	if supplement {
		if o.Status != "closed" && o.Status != "expired" {
			return ErrConflict
		}
		if err := s.verifyRemedy(ctx, t, o, at); err != nil {
			return err
		}
		hold = ""
	} else if o.Status != "pending" {
		return ErrConflict
	}
	if _, err := s.Ledger.MoveStock(ctx, t, o.OperatorID, actor, "order:"+o.ID, "sale", o.ID, hold, o.Quantity.Add(o.CommissionATG).Neg()); err != nil {
		return stockError(err)
	}
	credit, err := s.Ledger.IssueCredit(ctx, t, ledger.CreditInput{OperatorID: o.OperatorID, CustomerID: o.CustomerID, BusinessKey: "order:" + o.ID, ActorID: actor, Reason: "ATG purchase", SourceID: o.ID, Kind: "paid", Amount: o.Quantity})
	if err != nil {
		return err
	}
	if err = s.Incentives.RecordPurchase(ctx, t, o.OperatorID, o.CustomerID, o.PaidATG, at); err != nil {
		return err
	}
	for _, c := range o.Snapshot.Commissions {
		c.CreatedAt = at
		if err = t.Create(&c).Error; err != nil {
			return err
		}
		if err = s.moveCommission(ctx, t, o.OperatorID, c.CustomerID, actor, c.ID, "commission", "", c.Amount); err != nil {
			return err
		}
	}
	if !supplement {
		o.Status = "completed"
	}
	o.CompletedAt, o.CreditJournalID, o.DeliveryError, o.RetryAt, o.NextCheckAt = &at, &credit.ID, "", nil, nil
	return t.Save(o).Error
}

// A late confirmation retains the original terms. Check that the original
// offer could still be honoured without consuming another customer's slot.
func (s *Service) verifyRemedy(ctx context.Context, t *gorm.DB, o *Order, at time.Time) error {
	refs, err := referrers(t, o.OperatorID, o.CustomerID)
	if err != nil {
		return err
	}
	for _, c := range o.Snapshot.Commissions {
		if (c.Hop == 1 && refs.DirectID != c.CustomerID) || (c.Hop == 2 && refs.IndirectID != c.CustomerID) {
			return ErrCampaign
		}
		ok, err := s.promoter(ctx, t, o.OperatorID, c.CustomerID, at)
		if err != nil {
			return err
		}
		if !ok {
			return ErrCampaign
		}
	}
	if o.CampaignID == nil {
		return nil
	}
	var campaign Campaign
	if err := t.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&campaign, "operator_id=? AND id=?", o.OperatorID, *o.CampaignID).Error; err != nil {
		return err
	}
	if !campaign.Enabled || refs.DirectID != campaign.PromoterID || o.PromoterID == nil || *o.PromoterID != campaign.PromoterID ||
		campaign.Version != o.Snapshot.Quote.CampaignVersion || o.CreatedAt.Before(campaign.StartsAt) || !o.CreatedAt.Before(campaign.EndsAt) {
		return ErrCampaign
	}
	enabled, err := s.promoter(ctx, t, o.OperatorID, campaign.PromoterID, at)
	if err != nil {
		return err
	}
	if !enabled {
		return ErrCampaign
	}
	policy, err := s.Incentives.CurrentPolicy(ctx, t, o.OperatorID)
	if err != nil {
		return err
	}
	available, err := campaignAvailable(t, campaign, o.CustomerID, policy.KOLCrossActivityLimit, at)
	if err != nil {
		return err
	}
	if !available {
		return ErrCampaign
	}
	return nil
}

// SupplementImpact is a read-only estimate, never a delivery authorization.
// Recheck the receipt and the hold-free stock inside the posting transaction.
type SupplementImpact struct {
	Quantity   Amount `json:"quantity"`
	Commission Amount `json:"commission"`
	Required   Amount `json:"required"`
	Available  Amount `json:"available"`
	After      Amount `json:"after"`
}

func (p Payment) eligible(o Order) bool {
	return p.ResolvedAt == nil && !p.Supplied && p.PaidAt != nil &&
		(p.ExceptionCode == "closed" || p.ExceptionCode == "delivery_timeout") &&
		!p.PaidAt.Before(o.receiptStart()) && !p.PaidAt.After(o.ReceiptDeadline()) &&
		o.Currency == p.Currency && o.Amount.Cmp(p.Amount) == 0 && (o.ReceiptID == nil || *o.ReceiptID == p.ID) &&
		o.CompletedAt == nil && o.CreditJournalID == nil && (o.Status == "closed" || o.Status == "expired")
}

func (s *Service) SupplementPreview(ctx context.Context, p Payment) (*SupplementImpact, error) {
	if p.ResolvedAt != nil || p.PaidAt == nil || p.ExceptionCode != "closed" && p.ExceptionCode != "delivery_timeout" {
		return nil, nil
	}
	var o Order
	if err := s.DB.WithContext(ctx).Take(&o, "id=? AND operator_id=? AND created_at=(SELECT created_at FROM atg_order_identities WHERE id=?)", p.OrderID, p.OperatorID, p.OrderID).Error; err != nil {
		return nil, err
	}
	if !p.eligible(o) {
		return nil, nil
	}
	stock, err := s.Stock(ctx, nil, p.OperatorID)
	if err != nil {
		return nil, err
	}
	return p.PreviewFor(o, stock), nil
}

// PreviewFor shares the eligibility check with batch queries. Neither form
// reserves inventory or bypasses the final checks in Supplement.
func (p Payment) PreviewFor(o Order, stock Stock) *SupplementImpact {
	if p.OperatorID != stock.OperatorID || p.OperatorID != o.OperatorID || p.OrderID != o.ID || !p.eligible(o) {
		return nil
	}
	required := o.Quantity.Add(o.CommissionATG)
	return &SupplementImpact{Quantity: o.Quantity, Commission: o.CommissionATG, Required: required, Available: stock.Available, After: stock.Available.Sub(required)}
}

func (s *Service) Supplement(ctx context.Context, tx *gorm.DB, op, actor, id, reason string) (Received, error) {
	var out Received
	if !validID(id) || !required(reason, 500) {
		return out, ErrInvalid
	}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if err := s.Organization.RequirePermission(ctx, t, actor, op, "payments.manage"); err != nil {
			return err
		}
		p, o := &out.Payment, &out.Order
		if err := t.Take(p, "id=? AND operator_id=?", id, op).Error; err != nil {
			return err
		}
		if p.OrderID == "" {
			return ErrUnmatched
		}
		if err := t.Clauses(clause.Locking{Strength: "UPDATE"}).Take(o, "id=? AND operator_id=? AND created_at=(SELECT created_at FROM atg_order_identities WHERE id=?)", p.OrderID, op, p.OrderID).Error; err != nil {
			return err
		}
		if err := t.Clauses(clause.Locking{Strength: "UPDATE"}).Take(p, "id=? AND operator_id=?", id, op).Error; err != nil {
			return err
		}
		if p.Supplied && o.ReceiptID != nil && *o.ReceiptID == p.ID && o.CompletedAt != nil {
			return nil
		}
		if !p.eligible(*o) {
			return ErrReceipt
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		o.ReceiptID = &p.ID
		if err = s.deliver(ctx, t, o, actor, at, true); err != nil {
			return err
		}
		p.ResolvedAt, p.ResolvedBy, p.Resolution, p.Supplied = &at, &actor, reason, true
		return t.Save(p).Error
	})
	return out, err
}

func (s *Service) Resolve(ctx context.Context, tx *gorm.DB, op, actor, id, reason string) error {
	if !validID(id) || !required(reason, 500) {
		return ErrInvalid
	}
	return s.within(ctx, tx, func(t *gorm.DB) error {
		if err := s.Organization.RequirePermission(ctx, t, actor, op, "payments.manage"); err != nil {
			return err
		}
		update := t.Model(&Payment{}).Where("exception_code<>'' AND operator_id=? AND id=? AND resolved_at IS NULL", op, id).Updates(map[string]any{"resolved_at": gorm.Expr("clock_timestamp()"), "resolved_by": actor, "resolution": reason})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return ErrConflict
		}
		return nil
	})
}
