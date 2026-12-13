package atg

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Campaign struct {
	ID          string    `json:"id" gorm:"primaryKey"`
	OperatorID  string    `json:"operator_id"`
	PromoterID  string    `json:"promoter_id"`
	Name        string    `json:"name"`
	StartsAt    time.Time `json:"starts_at"`
	EndsAt      time.Time `json:"ends_at"`
	Concession  Amount    `json:"concession"`
	PerCustomer int       `json:"per_customer"`
	MaxUses     int       `json:"max_uses"`
	Enabled     bool      `json:"enabled"`
	Version     int64     `json:"version"`
	CreatedAt   time.Time `json:"created_at"`
}

func (Campaign) TableName() string { return "atg_campaigns" }

type Commission struct {
	ID         string    `json:"id"`
	OrderID    string    `json:"order_id"`
	OperatorID string    `json:"operator_id"`
	CustomerID string    `json:"customer_id"`
	Hop        int       `json:"hop"`
	Rate       Amount    `json:"rate"`
	Basis      Amount    `json:"basis"`
	Amount     Amount    `json:"amount"`
	CreatedAt  time.Time `json:"created_at"`
}

func (Commission) TableName() string { return "atg_commissions" }

func (s *Service) promoter(ctx context.Context, t *gorm.DB, op, id string, at time.Time) (bool, error) {
	if id == "" {
		return false, nil
	}
	q, state, err := s.Incentives.PromotionStatus(ctx, t, op, id, at)
	if err != nil {
		return false, err
	}
	if q.AcquiredAt == nil || q.AcquiredAt.After(at) || state.Status != "active" || state.ReleaseBlocked {
		return false, nil
	}
	err = s.Organization.RequireCustomerAction(ctx, t, id, op, "activity")
	if errors.Is(err, organization.ErrForbidden) || errors.Is(err, organization.ErrBusinessClosed) || errors.Is(err, organization.ErrFrozen) {
		return false, nil
	}
	return err == nil, err
}
func (s *Service) SaveCampaign(ctx context.Context, tx *gorm.DB, op, customer string, in Campaign) (Campaign, error) {
	in.Name = strings.TrimSpace(in.Name)
	if !required(in.Name, 100) || !in.EndsAt.After(in.StartsAt) || in.StartsAt.IsZero() || in.PerCustomer < 1 || in.MaxUses < 0 || !positive(in.Concession) || in.Concession.Cmp(ledger.FromInt64(1)) >= 0 {
		return Campaign{}, ErrInvalid
	}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if err := s.Organization.RequireBusiness(ctx, t, op, organization.Activity); err != nil {
			return err
		}
		if err := s.customer(ctx, t, op, customer, true); err != nil {
			return err
		}
		if err := s.Incentives.LockBusiness(ctx, t, op); err != nil {
			return err
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		active, err := s.promoter(ctx, t, op, customer, at)
		if err != nil {
			return err
		}
		if !active {
			return incentives.ErrNotEligible
		}
		policy, err := s.Incentives.CurrentPolicy(ctx, t, op)
		if err != nil {
			return err
		}
		if in.Enabled && (in.Concession.Cmp(policy.DirectRate) > 0 || !at.Before(in.EndsAt)) {
			return ErrCampaign
		}
		in.OperatorID, in.PromoterID = op, customer
		if in.ID == "" {
			in.ID, in.Version, in.CreatedAt = uuid.NewString(), 1, at
			return t.Create(&in).Error
		}
		if !validID(in.ID) {
			return ErrInvalid
		}
		var old Campaign
		if err = t.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&old, "id=? AND operator_id=? AND promoter_id=?", in.ID, op, customer).Error; err != nil {
			return err
		}
		if old.Version != in.Version {
			return ErrConflict
		}
		in.CreatedAt = old.CreatedAt
		in.Version++
		return t.Save(&in).Error
	})
	return in, err
}

type referrals struct {
	DirectID   string
	IndirectID string
}

func referrers(t *gorm.DB, op, customer string) (referrals, error) {
	var r referrals
	err := t.Raw(`SELECT d.inviter_id AS direct_id,i.inviter_id AS indirect_id
 FROM organization_referral_edges d LEFT JOIN organization_referral_edges i ON i.invitee_id=d.inviter_id
 WHERE d.invitee_id=? AND d.registration_operator_id=?`, customer, op).Scan(&r).Error
	return r, err
}

// A pending order counts only until it expires. Failed and abandoned orders
// never consume a permanent slot. Order creation takes the campaign lock.
func campaignAvailable(t *gorm.DB, c Campaign, customer string, crossLimit int, at time.Time) (bool, error) {
	var counts struct{ Total, Personal int64 }
	if err := t.Raw(`SELECT count(*) AS total,count(*) FILTER (WHERE customer_id=?) AS personal
 FROM atg_orders WHERE campaign_id=? AND status IN ('pending','completed')
 AND (status='completed' OR expires_at>?)`, customer, c.ID, at).Scan(&counts).Error; err != nil {
		return false, err
	}
	if c.MaxUses > 0 && counts.Total >= int64(c.MaxUses) || counts.Personal >= int64(c.PerCustomer) {
		return false, nil
	}
	if crossLimit > 0 {
		var count int64
		if err := t.Model(&Order{}).Where("operator_id=? AND promoter_id=? AND customer_id=? AND campaign_id IS NOT NULL AND (status='completed' OR (status='pending' AND expires_at>?))", c.OperatorID, c.PromoterID, customer, at).Count(&count).Error; err != nil {
			return false, err
		}
		if count >= int64(crossLimit) {
			return false, nil
		}
	}
	return true, nil
}

func (s *Service) Offers(ctx context.Context, op, customer string) ([]Campaign, error) {
	t := s.DB.WithContext(ctx)
	offers := []Campaign{}
	st, err := s.Organization.GetBusinessStatus(ctx, t, op)
	if err != nil || !st.Activity {
		return offers, err
	}
	refs, err := referrers(t, op, customer)
	if err != nil || refs.DirectID == "" {
		return offers, err
	}
	at, err := now(t)
	if err != nil {
		return offers, err
	}
	eligible, err := s.promoter(ctx, t, op, refs.DirectID, at)
	if err != nil || !eligible {
		return offers, err
	}
	policy, err := s.Incentives.CurrentPolicy(ctx, t, op)
	if err != nil {
		return offers, err
	}
	var all []Campaign
	if err = t.Where("operator_id=? AND promoter_id=? AND enabled AND starts_at<=? AND ends_at>? AND concession<=?", op, refs.DirectID, at, at, policy.DirectRate).Order("concession DESC,ends_at,id").Limit(50).Find(&all).Error; err != nil {
		return offers, err
	}
	for _, c := range all {
		ok, err := campaignAvailable(t, c, customer, policy.KOLCrossActivityLimit, at)
		if err != nil {
			return offers, err
		}
		if ok {
			offers = append(offers, c)
		}
	}
	return offers, nil
}

func (s *Service) offer(ctx context.Context, t *gorm.DB, op, customer, id string, policy incentives.Policy, at time.Time, write bool) (Campaign, error) {
	var c Campaign
	if id == "" {
		return c, nil
	}
	if !validID(id) {
		return c, ErrInvalid
	}
	if err := s.Organization.RequireBusiness(ctx, t, op, organization.Activity); err != nil {
		return c, err
	}
	refs, err := referrers(t, op, customer)
	if err != nil {
		return c, err
	}
	enabled, err := s.promoter(ctx, t, op, refs.DirectID, at)
	if err != nil {
		return c, err
	}
	if !enabled {
		return c, ErrCampaign
	}
	q := t
	if write {
		q = q.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	err = q.Where("operator_id=? AND id=? AND promoter_id=? AND enabled AND starts_at<=? AND ends_at>? AND concession<=?", op, id, refs.DirectID, at, at, policy.DirectRate).Take(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return c, ErrCampaign
	}
	if err != nil {
		return c, err
	}
	ok, err := campaignAvailable(t, c, customer, policy.KOLCrossActivityLimit, at)
	if err != nil {
		return c, err
	}
	if !ok {
		return c, ErrCampaign
	}
	return c, nil
}

func (s *Service) commissions(ctx context.Context, t *gorm.DB, o Order, policy incentives.Policy, concession Amount, at time.Time) ([]Commission, error) {
	out := []Commission{}
	if policy.DirectRate.IsZero() && policy.IndirectRate.IsZero() {
		return out, nil
	}
	refs, err := referrers(t, o.OperatorID, o.CustomerID)
	if err != nil {
		return nil, err
	}
	for i, target := range []struct {
		id   string
		rate Amount
	}{
		{refs.DirectID, policy.DirectRate.Sub(concession)}, {refs.IndirectID, policy.IndirectRate},
	} {
		if target.id == "" || target.id == o.CustomerID || !positive(target.rate) {
			continue
		}
		eligible, err := s.promoter(ctx, t, o.OperatorID, target.id, at)
		if err != nil {
			return nil, err
		}
		if !eligible {
			continue
		}
		amount := product(o.PaidATG, target.rate)
		if !positive(amount) {
			continue
		}
		out = append(out, Commission{ID: uuid.NewString(), OperatorID: o.OperatorID, OrderID: o.ID, CustomerID: target.id, Hop: i + 1, Rate: target.rate, Basis: o.PaidATG, Amount: amount})
	}
	return out, nil
}
