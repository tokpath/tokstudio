package atg

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const paymentWindow = 15 * time.Minute

type QuoteInput struct {
	Currency   string `json:"currency"`
	Quantity   Amount `json:"quantity"`
	Amount     Amount `json:"amount"`
	CampaignID string `json:"campaign_id"`
}
type Quote struct {
	Price
	OperatorID      string    `json:"operator_id"`
	CustomerID      string    `json:"customer_id"`
	SettingsVersion int64     `json:"settings_version"`
	CampaignID      string    `json:"campaign_id,omitempty"`
	CampaignVersion int64     `json:"campaign_version,omitempty"`
	CampaignName    string    `json:"campaign_name,omitempty"`
	ValidUntil      time.Time `json:"valid_until"`
}
type Preview struct {
	Quote
	Token        string `json:"token"`
	Instructions string `json:"instructions"`
}
type OrderSnapshot struct {
	Quote        Quote        `json:"quote"`
	PolicyID     string       `json:"policy_id"`
	Commissions  []Commission `json:"commissions"`
	Instructions string       `json:"instructions"`
}

type Order struct {
	ID            string        `json:"id"`
	OperatorID    string        `json:"operator_id"`
	CustomerID    string        `json:"customer_id"`
	BusinessKey   string        `json:"-"`
	Fingerprint   string        `json:"-"`
	Currency      string        `json:"currency"`
	Amount        Amount        `json:"amount"`
	Quantity      Amount        `json:"quantity"`
	PaidATG       Amount        `json:"paid_atg"`
	CommissionATG Amount        `json:"-"`
	Snapshot      OrderSnapshot `json:"-" gorm:"type:jsonb;serializer:json"`
	HoldID        string        `json:"-"`
	CampaignID    *string       `json:"campaign_id,omitempty"`
	PromoterID    *string       `json:"-"`
	Status        string        `json:"status"`
	CreatedAt     time.Time     `json:"created_at"`
	ExpiresAt     time.Time     `json:"expires_at"`
	CompletedAt   *time.Time    `json:"completed_at,omitempty"`
	ClosedAt      *time.Time    `json:"closed_at,omitempty"`
	GrantID       *string       `json:"grant_id,omitempty"`
	Reference     *string       `json:"-"`
	StaffID       *string       `json:"-"`
	Note          string        `json:"-"`
}

func (Order) TableName() string { return "atg_orders" }

func (s *Service) saleAllowed(ctx context.Context, t *gorm.DB, op, customer string, write bool) error {
	if err := s.retail(ctx, t, op); err != nil {
		return err
	}
	if err := s.customer(ctx, t, op, customer, write); err != nil {
		return err
	}
	if err := s.Organization.RequireCustomerAction(ctx, t, customer, op, "new_purchase"); err != nil {
		return err
	}
	return s.Organization.RequireBusiness(ctx, t, op, organization.NewPurchase)
}
func (s *Service) Preview(ctx context.Context, op, customer string, in QuoteInput) (Preview, error) {
	t := s.DB.WithContext(ctx)
	if err := s.saleAllowed(ctx, t, op, customer, false); err != nil {
		return Preview{}, err
	}
	settings, err := s.Settings(ctx, t, op)
	if err != nil {
		return Preview{}, err
	}
	if !slices.Contains(settings.Currencies, in.Currency) || strings.TrimSpace(settings.Instructions) == "" {
		return Preview{}, ErrInvalid
	}
	policy, err := s.Incentives.CurrentPolicy(ctx, t, op)
	if err != nil {
		return Preview{}, err
	}
	c, err := s.offer(ctx, t, op, customer, in.CampaignID, policy, time.Now().UTC(), false)
	if err != nil {
		return Preview{}, err
	}
	fx, err := s.conversion(ctx, in.Currency)
	if err != nil {
		return Preview{}, err
	}
	price, err := calculate(settings.Tiers, fx, in.Quantity, in.Amount, c.Concession)
	if err != nil {
		return Preview{}, err
	}
	expiry := time.Now().UTC().Add(2 * time.Minute)
	if c.ID != "" && c.EndsAt.Before(expiry) {
		expiry = c.EndsAt
	}
	q := Quote{Price: price, ValidUntil: expiry, OperatorID: op, CustomerID: customer, SettingsVersion: settings.Version, CampaignID: c.ID, CampaignVersion: c.Version, CampaignName: c.Name}
	token, err := s.sign(q)
	return Preview{q, token, settings.Instructions}, err
}

// Accept verifies the stateless quote again under the relevant campaign and
// ownership locks. Replaying the same request never requires a new FX call.
func (s *Service) Accept(ctx context.Context, tx *gorm.DB, op, customer, businessKey, token string) (Order, error) {
	var out Order
	var q Quote
	if !required(businessKey, 150) || s.verify(token, &q) != nil || q.OperatorID != op || q.CustomerID != customer || !positive(q.PaidATG) || !positive(q.Quantity) {
		return out, ErrQuote
	}
	fp := fingerprint(token)
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if err := lock(t, "buyer:"+customer); err != nil {
			return err
		}
		err := t.Where("customer_id=? AND business_key=?", customer, businessKey).Take(&out).Error
		if err == nil {
			if out.Fingerprint != fp || out.OperatorID != op {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err = s.saleAllowed(ctx, t, op, customer, true); err != nil {
			return err
		}
		if err = s.Incentives.LockBusiness(ctx, t, op); err != nil {
			return err
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		if !at.Before(q.ValidUntil) {
			return ErrQuote
		}
		settings, err := s.Settings(ctx, t.Clauses(clause.Locking{Strength: "SHARE"}), op)
		if err != nil {
			return err
		}
		if settings.Version != q.SettingsVersion {
			return ErrQuote
		}
		policy, err := s.Incentives.CurrentPolicy(ctx, t, op)
		if err != nil {
			return err
		}
		campaign, err := s.offer(ctx, t, op, customer, q.CampaignID, policy, at, true)
		if err != nil {
			return err
		}
		if campaign.Version != q.CampaignVersion || campaign.Concession.Cmp(q.Concession) != 0 {
			return ErrQuote
		}
		out = Order{ID: uuid.NewString(), OperatorID: op, CustomerID: customer, BusinessKey: businessKey, Fingerprint: fp, Amount: q.Amount, Currency: q.Currency, Quantity: q.Quantity, PaidATG: q.PaidATG, Status: "pending", CreatedAt: at, ExpiresAt: at.Add(paymentWindow)}
		if campaign.ID != "" {
			out.CampaignID = &campaign.ID
			out.PromoterID = &campaign.PromoterID
		}
		commissions, err := s.commissions(ctx, t, out, policy, campaign.Concession, at)
		if err != nil {
			return err
		}
		for _, entry := range commissions {
			out.CommissionATG = out.CommissionATG.Add(entry.Amount)
		}
		out.Snapshot = OrderSnapshot{Quote: q, PolicyID: policy.ID, Commissions: commissions, Instructions: settings.Instructions}
		hold, err := s.Ledger.ReserveStock(ctx, t, op, "order:"+out.ID, out.Quantity.Add(out.CommissionATG), out.ExpiresAt)
		if err != nil {
			return stockError(err)
		}
		out.HoldID = hold.ID
		return t.Create(&out).Error
	})
	return out, err
}

func (s *Service) closeLocked(ctx context.Context, t *gorm.DB, o *Order, at time.Time) error {
	if o.Status != "pending" {
		return nil
	}
	if _, err := s.Ledger.Release(ctx, t, o.OperatorID, o.HoldID, "close:"+o.ID); err != nil {
		return err
	}
	o.Status = "closed"
	if !at.Before(o.ExpiresAt) {
		o.Status = "expired"
	}
	o.ClosedAt = &at
	return t.Save(o).Error
}

// The browser can close only its own unpaid order. Closing an already paid
// order has no effect and can never create a refund.
func (s *Service) Close(ctx context.Context, tx *gorm.DB, op, customer, id string) (Order, error) {
	var out Order
	if !validID(id) {
		return out, ErrInvalid
	}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if err := t.Clauses(clause.Locking{Strength: "UPDATE"}).Where("operator_id=? AND customer_id=? AND id=?", op, customer, id).Take(&out).Error; err != nil {
			return err
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		if out.Status == "completed" {
			return ErrConflict
		}
		return s.closeLocked(ctx, t, &out, at)
	})
	return out, err
}
func (s *Service) Expire(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > 1000 {
		return 0, ErrInvalid
	}
	count := 0
	err := s.DB.WithContext(ctx).Transaction(func(t *gorm.DB) error {
		var rows []Order
		if err := t.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Where("status='pending' AND expires_at<=statement_timestamp()").Order("expires_at,id").Limit(limit).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		for i := range rows {
			if err = s.closeLocked(ctx, t, &rows[i], at); err != nil {
				return err
			}
			count++
		}
		return nil
	})
	return count, err
}

type Receipt struct {
	OrderID   string `json:"order_id"`
	Reference string `json:"reference"`
	Currency  string `json:"currency"`
	Amount    Amount `json:"amount"`
	Note      string `json:"note"`
}
type Exception struct {
	ID         string     `json:"id"`
	OperatorID string     `json:"operator_id"`
	OrderID    string     `json:"order_id"`
	Reference  string     `json:"reference"`
	Currency   string     `json:"currency"`
	Amount     Amount     `json:"amount"`
	StaffID    string     `json:"staff_id"`
	Note       string     `json:"note"`
	CreatedAt  time.Time  `json:"created_at"`
	ResolvedAt *time.Time `json:"resolved_at,omitempty"`
	ResolvedBy *string    `json:"resolved_by,omitempty"`
	Resolution string     `json:"resolution,omitempty"`
}

func (Exception) TableName() string { return "atg_payment_exceptions" }

type Received struct {
	Order     Order      `json:"order"`
	Exception *Exception `json:"exception,omitempty"`
}

func (s *Service) Receive(ctx context.Context, tx *gorm.DB, op, actor string, in Receipt) (Received, error) {
	var result Received
	in.Reference = strings.TrimSpace(in.Reference)
	if !validID(in.OrderID) || !positive(in.Amount) || currencyCode(in.Currency) == "" || !required(in.Reference, 160) || !textOK(in.Note, 500) {
		return result, ErrInvalid
	}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if err := s.Organization.RequirePermission(ctx, t, actor, op, "payments.manage"); err != nil {
			return err
		}
		if err := lock(t, "receipt:"+op+":"+in.Reference); err != nil {
			return err
		}
		o := &result.Order
		if err := t.Clauses(clause.Locking{Strength: "UPDATE"}).Take(o, "id=? AND operator_id=?", in.OrderID, op).Error; err != nil {
			return err
		}
		if o.Reference != nil && *o.Reference == in.Reference {
			if o.Currency != in.Currency || o.Amount.Cmp(in.Amount) != 0 {
				return ErrReceipt
			}
			return nil
		}
		var previous Exception
		err := t.Where("operator_id=? AND reference=?", op, in.Reference).Take(&previous).Error
		if err == nil {
			if previous.OrderID != o.ID || previous.Currency != in.Currency || previous.Amount.Cmp(in.Amount) != 0 {
				return ErrReceipt
			}
			result.Exception = &previous
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		var used bool
		if err = t.Raw("SELECT EXISTS(SELECT 1 FROM atg_orders WHERE operator_id=? AND reference=?) OR EXISTS(SELECT 1 FROM atg_supplies WHERE supplier_id=? AND reference=?)", op, in.Reference, op, in.Reference).Scan(&used).Error; err != nil {
			return err
		}
		if used {
			return ErrReceipt
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		if o.Status == "pending" && !at.Before(o.ExpiresAt) {
			if err = s.closeLocked(ctx, t, o, at); err != nil {
				return err
			}
		}
		// Late, duplicate and mismatched receipts stay in the exception register.
		// Do not reopen the order or seize stock that has already been released.
		if o.Status != "pending" || o.Amount.Cmp(in.Amount) != 0 || o.Currency != in.Currency {
			result.Exception = &Exception{ID: uuid.NewString(), OperatorID: op, OrderID: o.ID, Reference: in.Reference, Currency: in.Currency, Amount: in.Amount, StaffID: actor, CreatedAt: at, Note: in.Note}
			return t.Create(result.Exception).Error
		}
		if err = s.customer(ctx, t, op, o.CustomerID, true); err != nil {
			return err
		}
		if err = s.Incentives.LockBusiness(ctx, t, op); err != nil {
			return err
		}
		if _, err = s.Ledger.MoveStock(ctx, t, op, actor, "order:"+o.ID, "sale", o.ID, o.HoldID, o.Quantity.Add(o.CommissionATG).Neg()); err != nil {
			return stockError(err)
		}
		grant, err := s.Ledger.IssueGrant(ctx, t, ledger.GrantInput{OperatorID: op, CustomerID: o.CustomerID, OrderID: o.ID, BusinessKey: "order:" + o.ID, ActorID: actor, Reason: "ATG purchase", EffectiveAt: at, Sources: []ledger.GrantSource{{Kind: "paid", Amount: o.Quantity}}})
		if err != nil {
			return err
		}
		if err = s.Incentives.RecordPurchase(ctx, t, op, o.CustomerID, o.PaidATG, at); err != nil {
			return err
		}
		for _, commission := range o.Snapshot.Commissions {
			commission.CreatedAt = at
			if err = t.Create(&commission).Error; err != nil {
				return err
			}
			if err = s.moveCommission(ctx, t, op, commission.CustomerID, actor, commission.ID, "commission", "", commission.Amount); err != nil {
				return err
			}
		}
		o.Status, o.CompletedAt, o.GrantID, o.Reference, o.StaffID, o.Note = "completed", &at, &grant.ID, &in.Reference, &actor, in.Note
		return t.Save(o).Error
	})
	return result, err
}

func (s *Service) Resolve(ctx context.Context, tx *gorm.DB, op, actor, id, reason string) error {
	if !validID(id) || !required(reason, 500) {
		return ErrInvalid
	}
	return s.within(ctx, tx, func(t *gorm.DB) error {
		if err := s.Organization.RequirePermission(ctx, t, actor, op, "payments.manage"); err != nil {
			return err
		}
		update := t.Model(&Exception{}).Where("operator_id=? AND id=? AND resolved_at IS NULL", op, id).Updates(map[string]any{"resolved_at": gorm.Expr("clock_timestamp()"), "resolved_by": actor, "resolution": reason})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return ErrConflict
		}
		return nil
	})
}
