package incentives

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

// PreviewQuote uses the order's eligibility and pricing rules without reserving
// places or creating a snapshot.
func (s *Service) PreviewQuote(ctx context.Context, tx *gorm.DB, customer, operator, quoteID string, selection json.RawMessage) (out commerce.MarketingQuote, err error) {
	err = s.within(ctx, tx, func(tx *gorm.DB) error {
		own, err := s.org.CurrentOwnership(ctx, tx, customer)
		if err != nil {
			return err
		}
		if own.OperatorID != operator {
			return ErrNotEligible
		}
		quote, err := s.commerce.GetQuote(ctx, tx, quoteID)
		if err != nil {
			return err
		}
		if quote.OperatorID != operator {
			return ErrNotEligible
		}
		o := commerce.Order{ID: uuid.Nil.String(), CustomerID: customer, OperatorID: operator, BrandID: own.BrandID, OwnershipVersion: own.Version, QuoteID: &quote.ID, DueMoney: quote.PriceMoney, PaidATG: quote.PaidATG, PackageGiftATG: quote.GiftATG}
		out, err = s.quote(ctx, tx, o, selection, false)
		return err
	})
	return
}

// Project the due confirmations that checkout would advance. Qualification is
// permanent once reached, so each due boundary is checked before the final time.
func (s *Service) previewKOL(ctx context.Context, tx *gorm.DB, operator, customer string, at time.Time) error {
	if err := s.requireKOLScope(ctx, tx, operator, customer); err != nil {
		return err
	}
	state, err := s.stateAt(tx, operator, customer, at)
	if err != nil {
		return err
	}
	if state.Status != "active" {
		return ErrNotEligible
	}
	var current qualificationRow
	if err = tx.Where("operator_id=? AND customer_id=?", operator, customer).Limit(1).Find(&current).Error; err != nil {
		return err
	}
	if current.AcquiredAt != nil {
		if current.AcquiredAt.After(at) {
			return ErrNotEligible
		}
		return nil
	}
	var due []confirmationRow
	if err = tx.Select("confirm_at", "business_sequence").Where("operator_id=? AND customer_id=? AND status='pending' AND confirm_at<=?", operator, customer, at).Order("confirm_at,business_sequence").Find(&due).Error; err != nil {
		return err
	}
	for _, event := range due {
		_, qualified, err := s.qualifyingPolicy(tx, operator, customer, event.ConfirmAt, &BusinessInstant{At: event.ConfirmAt, Sequence: event.BusinessSequence})
		if err != nil || qualified {
			return err
		}
	}
	_, qualified, err := s.qualifyingPolicy(tx, operator, customer, at, &BusinessInstant{At: at, Sequence: math.MaxInt64})
	if err != nil || qualified {
		return err
	}
	return ErrNotEligible
}

type ActivityOffer struct {
	Name                  string          `json:"name"`
	ID                    string          `json:"id"`
	Kind                  string          `json:"kind"`
	OwnerCustomerID       *string         `json:"owner_customer_id"`
	PackageID             string          `json:"package_id"`
	FinalPriceMoney       *ledger.Decimal `json:"final_price_money"`
	GiftATG               ledger.Decimal  `json:"gift_atg"`
	ConcessionRate        ledger.Decimal  `json:"concession_rate"`
	StartsAt              time.Time       `json:"starts_at"`
	EndsAt                time.Time       `json:"ends_at"`
	PerCustomerLimit      int64           `json:"per_customer_limit"`
	Eligible              bool            `json:"eligible"`
	Reason                string          `json:"reason"`
	AllowCombination      bool            `json:"allow_combination"`
	CompatibleCampaignIDs []string        `json:"compatible_campaign_ids"`
}

func (s *Service) EligibleActivities(ctx context.Context, tx *gorm.DB, operator, customer, packageID string) (out []ActivityOffer, err error) {
	err = s.within(ctx, tx, func(tx *gorm.DB) error {
		own, err := s.org.CurrentOwnership(ctx, tx, customer)
		if err != nil {
			return err
		}
		if own.OperatorID != operator {
			return ErrNotEligible
		}
		p, err := s.commerce.GetPackage(ctx, tx, operator, packageID)
		if err != nil {
			return err
		}
		if p.ArbitraryAmount {
			out = []ActivityOffer{}
			return nil
		}
		if p.CurrentQuoteID == nil {
			return ErrNotReady
		}
		chain, err := s.org.ReferralChain(ctx, tx, customer)
		if err != nil {
			return err
		}
		direct := ""
		if len(chain) > 0 {
			direct = chain[0].InviterID
		}
		var campaigns []struct {
			CampaignVersion `gorm:"embedded"`
			Kind            string
			OwnerCustomerID *string
		}
		var at time.Time
		if err = tx.Raw("SELECT clock_timestamp()").Scan(&at).Error; err != nil {
			return err
		}
		q := tx.Table("incentives_campaign_versions v").Select("v.*,c.kind,c.owner_customer_id").
			Joins("JOIN incentives_campaigns c ON c.id=v.campaign_id AND c.current_version=v.version").
			Where("c.operator_id=? AND v.package_id=? AND v.enabled AND v.starts_at<=? AND v.ends_at>?", operator, packageID, at, at)
		if direct == "" {
			q = q.Where("c.kind='merchant'")
		} else {
			q = q.Where("(c.kind='merchant' OR c.owner_customer_id=?)", direct)
		}
		if err = q.Order("c.id").Scan(&campaigns).Error; err != nil {
			return err
		}
		out = []ActivityOffer{}
		for _, c := range campaigns {
			v := c.CampaignVersion
			selection := ActivitySelection{}
			if c.Kind == "merchant" {
				selection.MerchantCampaignID = v.CampaignID
			} else {
				selection.KOLCampaignID = v.CampaignID
			}
			b, _ := json.Marshal(selection)
			_, previewErr := s.PreviewQuote(ctx, tx, customer, operator, *p.CurrentQuoteID, b)
			name := v.Name
			if name == "" {
				name = p.Name
			}
			offer := ActivityOffer{Name: name, ID: v.CampaignID, Kind: c.Kind, OwnerCustomerID: c.OwnerCustomerID, PackageID: v.PackageID, FinalPriceMoney: v.FinalPriceMoney, GiftATG: v.GiftATG, ConcessionRate: v.ConcessionRate, StartsAt: v.StartsAt, EndsAt: v.EndsAt, PerCustomerLimit: v.PerCustomerLimit, Eligible: previewErr == nil, CompatibleCampaignIDs: []string{}}
			if previewErr != nil {
				offer.Reason = previewErr.Error()
			}
			out = append(out, offer)
		}
		// Combination is an explicit campaign pair, not a global promise that
		// any merchant activity can be combined with any KOL activity.
		var merchants, kols []string
		visible := make(map[string]*ActivityOffer, len(out))
		for i := range out {
			o := &out[i]
			if o.Eligible {
				visible[o.ID] = o
				if o.Kind == "merchant" {
					merchants = append(merchants, o.ID)
				} else {
					kols = append(kols, o.ID)
				}
			}
		}
		if len(merchants) == 0 || len(kols) == 0 {
			return nil
		}
		var pairs []struct{ MerchantCampaignID, KOLCampaignID string }
		if err = tx.Table("incentives_combinations").Where("operator_id=? AND merchant_campaign_id IN ? AND kol_campaign_id IN ?", operator, merchants, kols).Order("merchant_campaign_id,kol_campaign_id").Find(&pairs).Error; err != nil {
			return err
		}
		for _, pair := range pairs {
			merchant, kol := visible[pair.MerchantCampaignID], visible[pair.KOLCampaignID]
			merchant.CompatibleCampaignIDs = append(merchant.CompatibleCampaignIDs, kol.ID)
			kol.CompatibleCampaignIDs = append(kol.CompatibleCampaignIDs, merchant.ID)
			merchant.AllowCombination, kol.AllowCombination = true, true
		}
		return nil
	})
	return
}

type ManagedCampaign struct {
	Campaign Campaign        `json:"campaign"`
	Version  CampaignVersion `json:"version"`
}

func (s *Service) OwnCampaigns(ctx context.Context, tx *gorm.DB, operator, customer string) ([]ManagedCampaign, error) {
	own, err := s.org.CurrentOwnership(ctx, tx, customer)
	if err != nil {
		return nil, err
	}
	if own.OperatorID != operator {
		return nil, ErrNotEligible
	}
	var rows []campaignRow
	if err = s.dbFor(ctx, tx).Where("operator_id=? AND owner_customer_id=? AND kind='kol'", operator, customer).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	return s.managedCampaigns(s.dbFor(ctx, tx), rows)
}
func (s *Service) CampaignsForOperator(ctx context.Context, tx *gorm.DB, actor, operator string) ([]ManagedCampaign, error) {
	if err := s.org.RequirePermission(ctx, tx, actor, operator, "marketing.manage"); err != nil {
		return nil, err
	}
	var rows []campaignRow
	if err := s.dbFor(ctx, tx).Where("operator_id=?", operator).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	return s.managedCampaigns(s.dbFor(ctx, tx), rows)
}
func (s *Service) managedCampaigns(tx *gorm.DB, rows []campaignRow) ([]ManagedCampaign, error) {
	out := make([]ManagedCampaign, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	var at time.Time
	if err := tx.Raw("SELECT clock_timestamp()").Scan(&at).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		var version campaignVersionRow
		if err := tx.First(&version, "campaign_id=? AND version=?", r.ID, r.CurrentVersion).Error; err != nil {
			return nil, err
		}
		if version.Name == "" {
			if err := tx.Table("commerce_packages").Select("name").Where("id=?", version.PackageID).Scan(&version.Name).Error; err != nil {
				return nil, err
			}
		}
		if err := projectCampaignReservations(tx, &r, at); err != nil {
			return nil, err
		}
		out = append(out, ManagedCampaign{Campaign: Campaign(r), Version: CampaignVersion(version)})
	}
	return out, nil
}

func projectCampaignReservations(tx *gorm.DB, campaign *campaignRow, at time.Time) error {
	q := campaignReservationProjection(tx, at, previewCampaignReservations)
	amounts := "COALESCE(sum(s.merchant_gift_atg),0) AS reserved_gift_atg,COALESCE(sum(s.discount_money),0) AS reserved_discount_money"
	if campaign.Kind == "kol" {
		q = q.Where("s.kol_campaign_id=?", campaign.ID)
		amounts = "COALESCE(sum(s.kol_gift_atg),0) AS reserved_gift_atg,0 AS reserved_discount_money"
	} else {
		q = q.Where("s.merchant_campaign_id=?", campaign.ID)
	}
	var reservation struct {
		ReservedUses                           int64
		ReservedGiftATG, ReservedDiscountMoney ledger.Decimal
	}
	if err := q.Select("count(*) AS reserved_uses," + amounts).Scan(&reservation).Error; err != nil {
		return err
	}
	campaign.ReservedUses = reservation.ReservedUses
	campaign.ReservedGiftATG = reservation.ReservedGiftATG
	campaign.ReservedDiscountMoney = reservation.ReservedDiscountMoney
	return nil
}

type PromotionOverview struct {
	Qualification           Qualification  `json:"qualification"`
	FunctionState           FunctionState  `json:"function_state"`
	DirectInvites           int64          `json:"direct_invites"`
	IndirectInvites         int64          `json:"indirect_invites"`
	FrozenMoney             ledger.Decimal `json:"frozen_money"`
	AvailableMoney          ledger.Decimal `json:"available_money"`
	HeldMoney               ledger.Decimal `json:"held_money"`
	PendingConsumptionMoney ledger.Decimal `json:"pending_consumption_money"`
	PendingCorrectionMoney  ledger.Decimal `json:"pending_correction_money"`
}

// FunctionStateForOperator is a read projection. Unlike PromotionOverview it
// neither advances qualification nor creates ledger accounts, so it is safe in
// the operator's repeatable-read customer workspace.
func (s *Service) FunctionStateForOperator(ctx context.Context, tx *gorm.DB, actor, operator, customer string) (FunctionState, error) {
	if err := s.org.RequirePermission(ctx, tx, actor, operator, "marketing.manage"); err != nil {
		return FunctionState{}, err
	}
	own, err := s.org.CurrentOwnership(ctx, tx, customer)
	if err != nil {
		return FunctionState{}, err
	}
	if own.OperatorID != operator {
		return FunctionState{}, ErrNotEligible
	}
	db := s.dbFor(ctx, tx)
	var at time.Time
	if err := db.Raw("SELECT clock_timestamp()").Scan(&at).Error; err != nil {
		return FunctionState{}, err
	}
	return s.stateAt(db, operator, customer, at)
}

func (s *Service) PromotionOverview(ctx context.Context, tx *gorm.DB, operator, customer string) (out PromotionOverview, err error) {
	err = s.within(ctx, tx, func(tx *gorm.DB) error {
		own, err := s.org.CurrentOwnership(ctx, tx, customer)
		if err != nil {
			return err
		}
		if own.OperatorID != operator {
			return ErrNotEligible
		}
		instant, err := s.BusinessInstant(ctx, tx)
		if err != nil {
			return err
		}
		out.Qualification, err = s.Advance(ctx, tx, operator, customer, instant.At)
		if err != nil {
			return err
		}
		out.FunctionState, err = s.stateAt(tx, operator, customer, instant.At)
		if err != nil {
			return err
		}
		out.DirectInvites, out.IndirectInvites, err = s.org.ReferralCounts(ctx, tx, customer)
		if err != nil {
			return err
		}
		frozen, err := s.account(ctx, tx, operator, customer, "commission:frozen")
		if err != nil {
			return err
		}
		available, err := s.account(ctx, tx, operator, customer, "commission:available")
		if err != nil {
			return err
		}
		out.FrozenMoney = frozen.Balance
		out.AvailableMoney = available.Available()
		out.HeldMoney = available.Held
		if err = tx.Raw(`SELECT COALESCE(sum(CASE WHEN e.kind IN ('usage','expiry') THEN e.paid_money WHEN original.status IN ('pending','disputed') THEN e.paid_money ELSE 0 END),0)::text FROM incentives_confirmation_events e LEFT JOIN incentives_confirmation_events original ON original.id=e.original_event_id WHERE e.operator_id=? AND e.customer_id=? AND e.status IN ('pending','disputed')`, operator, customer).Row().Scan(&out.PendingConsumptionMoney); err != nil {
			return err
		}
		if err = tx.Raw(`SELECT COALESCE(sum(-paid_money),0)::text FROM incentives_confirmation_events WHERE operator_id=? AND customer_id=? AND kind='correction' AND status IN ('pending','disputed')`, operator, customer).Row().Scan(&out.PendingCorrectionMoney); err != nil {
			return err
		}
		return nil
	})
	return
}
func (s *Service) Withdrawals(ctx context.Context, tx *gorm.DB, operator, customer, wallet string) ([]Withdrawal, error) {
	if wallet != "balance" {
		wallet = "commission"
	}
	own, err := s.org.CurrentOwnership(ctx, tx, customer)
	if err != nil {
		return nil, err
	}
	if own.OperatorID != operator {
		return nil, ErrNotEligible
	}
	var rows []withdrawalRow
	if err = s.dbFor(ctx, tx).Where("operator_id=? AND customer_id=? AND wallet=?", operator, customer, wallet).Order("created_at DESC,id DESC").Limit(200).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Withdrawal, len(rows))
	for i, r := range rows {
		out[i] = Withdrawal(r)
	}
	return out, nil
}
