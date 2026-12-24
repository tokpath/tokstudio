package atg

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const paymentWindow = 15 * time.Minute

type QuoteInput struct {
	MethodID   string `json:"method_id"`
	Currency   string `json:"currency"`
	Quantity   Amount `json:"quantity"`
	Amount     Amount `json:"amount"`
	CampaignID string `json:"campaign_id"`
}
type Quote struct {
	MethodID          string `json:"method_id"`
	MethodName        string `json:"method_name"`
	BaseAmount        string `json:"base_amount,omitempty"`
	RequestedQuantity string `json:"requested_quantity,omitempty"`
	MatchIncrement    string `json:"match_increment,omitempty"`
	Provider          string `json:"provider"`
	PolicyID          string `json:"policy_id"`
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
	Address      string       `json:"address,omitempty"`
	Quote        Quote        `json:"quote"`
	PolicyID     string       `json:"policy_id"`
	Commissions  []Commission `json:"commissions"`
	Instructions string       `json:"instructions"`
}

type Order struct {
	ID              string        `json:"id" gorm:"primaryKey"`
	OperatorID      string        `json:"operator_id"`
	CustomerID      string        `json:"customer_id"`
	BusinessKey     string        `json:"-"`
	Fingerprint     string        `json:"-"`
	Currency        string        `json:"currency"`
	Amount          Amount        `json:"amount"`
	Quantity        Amount        `json:"quantity"`
	PaidATG         Amount        `json:"paid_atg"`
	CommissionATG   Amount        `json:"-"`
	Snapshot        OrderSnapshot `json:"-" gorm:"type:jsonb;serializer:json"`
	HoldID          string        `json:"-"`
	CampaignID      *string       `json:"campaign_id,omitempty"`
	PromoterID      *string       `json:"-"`
	Status          string        `json:"status"`
	CreatedAt       time.Time     `json:"created_at" gorm:"primaryKey"`
	ExpiresAt       time.Time     `json:"expires_at"`
	CompletedAt     *time.Time    `json:"completed_at,omitempty"`
	ClosedAt        *time.Time    `json:"closed_at,omitempty"`
	CreditJournalID *string       `json:"credit_journal_id,omitempty"`
	ReceiptID       *string       `json:"-"`
	NextCheckAt     *time.Time    `json:"-"`
	RetryAt         *time.Time    `json:"-"`
	RetryCount      int           `json:"-"`
	DeliveryError   string        `json:"-"`
	ChainSeenAt     *time.Time    `json:"-"`
	ChainReference  string        `json:"-"`
}

func (Order) TableName() string { return "atg_orders" }

// PayableOrder runs under the buyer lock when accepting a new quote. Older
// orders and retries remain accessible by their original identifiers.
func PayableOrder(t *gorm.DB, op, customer string) (Order, error) {
	var o Order
	err := t.Model(&Order{}).Select("id,expires_at,chain_seen_at").Where("customer_id=? AND operator_id=? AND status='pending' AND receipt_id IS NULL AND expires_at>statement_timestamp()", customer, op).
		Order("created_at DESC,id DESC").Limit(1).Find(&o).Error
	return o, err
}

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
	method, ok := s.method(settings, in.MethodID, in.Currency)
	if !ok {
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
	fx, err := s.conversion(ctx, in.Currency, op, method)
	if err != nil {
		return Preview{}, err
	}
	price, err := calculate(settings.Tiers, fx, in.Quantity, in.Amount, c.Concession)
	if err != nil {
		return Preview{}, err
	}
	if method.Provider == KVoucher && !kvMinimum(price.Amount) {
		return Preview{}, ErrKVMinimum
	}
	expiry := time.Now().UTC().Add(2 * time.Minute)
	if c.ID != "" && c.EndsAt.Before(expiry) {
		expiry = c.EndsAt
	}
	q := Quote{MethodID: method.ID, MethodName: method.Name, Provider: method.Provider, PolicyID: policy.ID, Price: price, ValidUntil: expiry, OperatorID: op, CustomerID: customer, SettingsVersion: settings.Version, CampaignID: c.ID, CampaignVersion: c.Version, CampaignName: c.Name}
	if usdt.Supported(method.Provider) {
		q.BaseAmount = price.Amount.String()
		if positive(in.Quantity) {
			q.RequestedQuantity = in.Quantity.String()
		}
		if err = usdtPrice(t, method, settings.Tiers, &q); err != nil {
			return Preview{}, err
		}
	}
	token, err := s.sign(q)
	return Preview{q, token, method.Instructions}, err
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
		err := t.Where("customer_id=? AND business_key=? AND created_at=(SELECT created_at FROM atg_order_identities WHERE customer_id=? AND business_key=?)", customer, businessKey, customer, businessKey).Take(&out).Error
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
		method, ok := s.method(settings, q.MethodID, q.Currency)
		if !ok || settings.Version != q.SettingsVersion || q.MethodName != method.Name || q.Provider != method.Provider {
			return ErrQuote
		}
		policy, err := s.Incentives.CurrentPolicy(ctx, t, op)
		if err != nil {
			return err
		}
		if q.PolicyID != policy.ID {
			return ErrQuote
		}
		campaign, err := s.offer(ctx, t, op, customer, q.CampaignID, policy, at, true)
		if err != nil {
			return err
		}
		if campaign.Version != q.CampaignVersion || campaign.Concession.Cmp(q.Concession) != 0 {
			return ErrQuote
		}
		existing, err := PayableOrder(t, op, customer)
		if err != nil {
			return err
		}
		if existing.ID != "" {
			return ErrPendingOrder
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
		out.Snapshot = OrderSnapshot{Quote: q, PolicyID: policy.ID, Commissions: commissions, Instructions: method.Instructions, Address: method.Address}
		if usdt.Supported(method.Provider) {
			if err = reserveUSDT(t, out); err != nil {
				return err
			}
		}
		hold, err := s.Ledger.ReserveStock(ctx, t, op, "order:"+out.ID, out.Quantity.Add(out.CommissionATG), out.ExpiresAt)
		if err != nil {
			return stockError(err)
		}
		out.HoldID = hold.ID
		if method.Provider != KVoucher && method.Provider != Offline && s.Gateways[method.Provider].Lookup != nil {
			check := at.Add(time.Minute)
			out.NextCheckAt = &check
		}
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
	o.RetryAt = nil
	if o.ReceiptID != nil {
		if err := t.Model(&Payment{}).Where("id=? AND order_id=? AND exception_code=''", *o.ReceiptID, o.ID).Update("exception_code", "delivery_timeout").Error; err != nil {
			return err
		}
		if usdt.Supported(o.Snapshot.Quote.Provider) {
			var p Payment
			if err := t.Take(&p, "id=? AND order_id=?", *o.ReceiptID, o.ID).Error; err != nil {
				return err
			}
			if p.eligible(*o) {
				if err := s.autoSupplement(ctx, t, o, &p, at); err != nil {
					return err
				}
			}
		}
	}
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
		if err := t.Clauses(clause.Locking{Strength: "UPDATE"}).Where("operator_id=? AND customer_id=? AND id=? AND created_at=(SELECT created_at FROM atg_order_identities WHERE id=?)", op, customer, id, id).Take(&out).Error; err != nil {
			return err
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		if out.ReceiptID != nil || out.CompletedAt != nil || out.ChainSeenAt != nil {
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
