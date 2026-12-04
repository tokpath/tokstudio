package incentives

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (s *Service) PublishCampaign(ctx context.Context, tx *gorm.DB, in CampaignInput) (CampaignVersion, error) {
	return s.publishCampaign(ctx, tx, in, false)
}
func (s *Service) PublishKOLCampaign(ctx context.Context, tx *gorm.DB, customer string, in CampaignInput) (CampaignVersion, error) {
	in.Kind = "kol"
	in.OwnerCustomerID = customer
	in.ActorStaffID = ""
	return s.publishCampaign(ctx, tx, in, true)
}
func (s *Service) publishCampaign(ctx context.Context, tx *gorm.DB, in CampaignInput, asCustomer bool) (out CampaignVersion, err error) {
	if !validID(in.OperatorID) || !validID(in.PackageID) || (in.Kind != "merchant" && in.Kind != "kol") || (in.Eligibility != "any" && in.Eligibility != "first_order" && in.Eligibility != "existing") || !in.EndsAt.After(in.StartsAt) || in.PerCustomerLimit <= 0 || in.TotalUseLimit < 0 || in.GiftATG.Sign() < 0 || !in.GiftATG.Valid() || !rateValid(in.ConcessionRate) || utf8.RuneCountInString(strings.TrimSpace(in.Name)) > 100 {
		return out, ErrInvalidInput
	}
	if in.FinalPriceMoney != nil && (in.FinalPriceMoney.Sign() <= 0 || !in.FinalPriceMoney.Valid()) {
		return out, ErrInvalidInput
	}
	if in.Kind == "kol" && (!validID(in.OwnerCustomerID) || in.FinalPriceMoney != nil || !in.GiftATG.IsZero() || (in.Enabled && in.ConcessionRate.Sign() <= 0)) {
		return out, ErrInvalidInput
	}
	if in.Kind == "merchant" && (!in.ConcessionRate.IsZero() || in.OwnerCustomerID != "") {
		return out, ErrInvalidInput
	}
	err = s.within(ctx, tx, func(tx *gorm.DB) error {
		if !asCustomer {
			if err := s.org.RequirePermission(ctx, tx, in.ActorStaffID, in.OperatorID, "marketing.manage"); err != nil {
				return err
			}
		} else if in.Enabled {
			if err := s.org.RequireCustomerAction(ctx, tx, in.OwnerCustomerID, in.OperatorID, string(organization.Activity)); err != nil {
				return err
			}
			if err := s.org.RequireBusiness(ctx, tx, in.OperatorID, organization.Activity); err != nil {
				return err
			}
		}
		if err := s.LockBusiness(ctx, tx, in.OperatorID); err != nil {
			return err
		}
		instant, err := s.BusinessInstant(ctx, tx)
		if err != nil {
			return err
		}
		policy, err := s.policyAt(tx, in.OperatorID, instant.At)
		if err != nil {
			return err
		}
		p, err := s.commerce.GetPackage(ctx, tx, in.OperatorID, in.PackageID)
		if err != nil {
			return err
		}
		if p.ArbitraryAmount {
			return ErrNotEligible
		}
		in.Name = strings.TrimSpace(in.Name)
		if in.Name == "" {
			in.Name = p.Name
		}
		if in.Kind == "merchant" && in.Enabled {
			if in.FinalPriceMoney == nil && in.GiftATG.IsZero() {
				return ErrInvalidInput
			}
			if in.FinalPriceMoney != nil {
				if p.CurrentQuoteID == nil {
					return ErrNotReady
				}
				quote, err := s.commerce.GetQuote(ctx, tx, *p.CurrentQuoteID)
				if err != nil {
					return err
				}
				if in.FinalPriceMoney.Cmp(quote.PriceMoney) > 0 {
					return ErrInvalidInput
				}
			}
		}
		if in.Kind == "kol" && in.Enabled {
			if _, err = s.eligibleKOL(ctx, tx, in.OperatorID, in.OwnerCustomerID, instant.At); err != nil {
				return err
			}
			if in.ConcessionRate.Cmp(policy.DirectRate) > 0 {
				return ErrNotEligible
			}
		}
		var campaign campaignRow
		if in.CampaignID == "" {
			if in.ExpectedVersion != 0 {
				return ErrConflict
			}
			campaign = campaignRow{ID: uuid.NewString(), OperatorID: in.OperatorID, Kind: in.Kind}
			if in.Kind == "kol" {
				v := in.OwnerCustomerID
				campaign.OwnerCustomerID = &v
			}
			if err = tx.Create(&campaign).Error; err != nil {
				return err
			}
		} else {
			if !validID(in.CampaignID) {
				return ErrInvalidInput
			}
			if err = tx.First(&campaign, "id=?", in.CampaignID).Error; err != nil {
				return err
			}
			if campaign.OperatorID != in.OperatorID || campaign.Kind != in.Kind || campaign.CurrentVersion != in.ExpectedVersion {
				return ErrConflict
			}
			if in.Kind == "kol" && (campaign.OwnerCustomerID == nil || *campaign.OwnerCustomerID != in.OwnerCustomerID) {
				return ErrNotEligible
			}
		}
		var before any
		if campaign.CurrentVersion > 0 {
			var previous campaignVersionRow
			if err = tx.First(&previous, "campaign_id=? AND version=?", campaign.ID, campaign.CurrentVersion).Error; err != nil {
				return err
			}
			before = CampaignVersion(previous)
		}
		r := campaignVersionRow{Name: in.Name, ID: uuid.NewString(), CampaignID: campaign.ID, PackageID: in.PackageID, Version: campaign.CurrentVersion + 1, Enabled: in.Enabled, StartsAt: in.StartsAt.UTC(), EndsAt: in.EndsAt.UTC(), Eligibility: in.Eligibility, FinalPriceMoney: in.FinalPriceMoney, GiftATG: in.GiftATG, ConcessionRate: in.ConcessionRate, PerCustomerLimit: in.PerCustomerLimit, TotalUseLimit: in.TotalUseLimit, CreatedAt: instant.At}
		if err = tx.Create(&r).Error; err != nil {
			return err
		}
		if err = tx.Model(&campaign).Update("current_version", r.Version).Error; err != nil {
			return err
		}
		out = CampaignVersion(r)
		actor := in.ActorStaffID
		if asCustomer {
			actor = in.OwnerCustomerID
		}
		return s.event(tx, in.OperatorID, campaign.ID, "campaign.version_published", map[string]any{"actor_id": actor, "evidence": in.Evidence, "before": before, "after": out})
	})
	return
}
func (s *Service) AllowCombination(ctx context.Context, tx *gorm.DB, actor, operator, merchant, kol string, enabled bool) error {
	if !validID(merchant) || !validID(kol) {
		return ErrInvalidInput
	}
	return s.within(ctx, tx, func(tx *gorm.DB) error {
		if err := s.org.RequirePermission(ctx, tx, actor, operator, "marketing.manage"); err != nil {
			return err
		}
		if err := s.LockBusiness(ctx, tx, operator); err != nil {
			return err
		}
		var rows []campaignRow
		if err := tx.Where("id IN ?", []string{merchant, kol}).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) != 2 {
			return ErrNotFound
		}
		for _, r := range rows {
			if r.OperatorID != operator || (r.ID == merchant && r.Kind != "merchant") || (r.ID == kol && r.Kind != "kol") {
				return ErrNotEligible
			}
		}
		if enabled {
			var versions []campaignVersionRow
			for _, r := range rows {
				var v campaignVersionRow
				if err := tx.First(&v, "campaign_id=? AND version=?", r.ID, r.CurrentVersion).Error; err != nil {
					return err
				}
				versions = append(versions, v)
			}
			if versions[0].PackageID != versions[1].PackageID {
				return ErrNotEligible
			}
			return tx.Exec(`INSERT INTO incentives_combinations(operator_id,merchant_campaign_id,kol_campaign_id) VALUES(?,?,?) ON CONFLICT DO NOTHING`, operator, merchant, kol).Error
		}
		return tx.Exec(`DELETE FROM incentives_combinations WHERE operator_id=? AND merchant_campaign_id=? AND kol_campaign_id=?`, operator, merchant, kol).Error
	})
}
func (s *Service) eligibleKOL(ctx context.Context, tx *gorm.DB, operator, customer string, at time.Time) (Qualification, error) {
	if err := s.requireKOLScope(ctx, tx, operator, customer); err != nil {
		return Qualification{}, err
	}
	if err := s.advance(ctx, tx, operator, customer, at); err != nil {
		return Qualification{}, err
	}
	q, err := s.ensureQualification(tx, operator, customer)
	if err != nil {
		return q, err
	}
	state, err := s.stateAt(tx, operator, customer, at)
	if err != nil {
		return q, err
	}
	if q.AcquiredAt == nil || q.AcquiredAt.After(at) || state.Status != "active" {
		return q, ErrNotEligible
	}
	return q, nil
}

func (s *Service) requireKOLScope(ctx context.Context, tx *gorm.DB, operator, customer string) error {
	own, err := s.org.CurrentOwnership(ctx, tx, customer)
	if err != nil {
		return err
	}
	if own.OperatorID != operator {
		return ErrNotEligible
	}
	return s.org.RequireUnfrozen(ctx, tx, own.BrandID, operator, customer, string(organization.Activity))
}

// Quote implements commerce.Marketing, reserving activity places and recording gifts and discounts
// alongside the order and preserving the original two-hop identities/rates.
func (s *Service) Quote(ctx context.Context, tx *gorm.DB, o commerce.Order, selection json.RawMessage) (out commerce.MarketingQuote, err error) {
	return s.quote(ctx, tx, o, selection, true)
}

func (s *Service) quote(ctx context.Context, tx *gorm.DB, o commerce.Order, selection json.RawMessage, reserve bool) (out commerce.MarketingQuote, err error) {
	if tx == nil {
		return out, ErrInvalidInput
	}
	var chosen ActivitySelection
	if len(selection) > 0 && string(selection) != "null" {
		decoder := json.NewDecoder(bytes.NewReader(selection))
		decoder.DisallowUnknownFields()
		if err = decoder.Decode(&chosen); err != nil {
			return out, ErrInvalidInput
		}
		if err = decoder.Decode(&struct{}{}); err != io.EOF {
			return out, ErrInvalidInput
		}
	}
	var merchantID, kolID *string
	if chosen.MerchantCampaignID != "" {
		if !validID(chosen.MerchantCampaignID) {
			return out, ErrInvalidInput
		}
		merchantID = &chosen.MerchantCampaignID
	}
	if chosen.KOLCampaignID != "" {
		if !validID(chosen.KOLCampaignID) {
			return out, ErrInvalidInput
		}
		kolID = &chosen.KOLCampaignID
	}
	err = s.within(ctx, tx, func(tx *gorm.DB) error {
		if reserve {
			if err := s.LockBusiness(ctx, tx, o.OperatorID); err != nil {
				return err
			}
		}
		if chosen.MerchantCampaignID != "" || chosen.KOLCampaignID != "" {
			if err := s.org.RequireCustomerAction(ctx, tx, o.CustomerID, o.OperatorID, string(organization.Activity)); err != nil {
				return err
			}
			if err := s.org.RequireBusiness(ctx, tx, o.OperatorID, organization.Activity); err != nil {
				return err
			}
		}
		var at time.Time
		if reserve {
			instant, err := s.BusinessInstant(ctx, tx)
			if err != nil {
				return err
			}
			at = instant.At
		} else if err := tx.Raw("SELECT clock_timestamp()").Scan(&at).Error; err != nil {
			return err
		}
		mode := previewCampaignReservations
		if reserve {
			mode = checkoutCampaignReservations
			if merchantID != nil || kolID != nil {
				if err := s.expireRelatedCampaignReservations(tx, o.OperatorID, o.CustomerID, merchantID, kolID, at); err != nil {
					return err
				}
			}
		}
		policy, err := s.policyAt(tx, o.OperatorID, at)
		if err != nil {
			return err
		}
		if o.CommissionMoney.Sign() > 0 {
			if err = s.advance(ctx, tx, o.OperatorID, o.CustomerID, at); err != nil {
				return err
			}
			state, err := s.stateAt(tx, o.OperatorID, o.CustomerID, at)
			if err != nil {
				return err
			}
			if state.ReleaseBlocked {
				return ErrBlocked
			}
		}
		if o.QuoteID == nil {
			return ErrInvalidInput
		}
		quote, err := s.commerce.GetQuote(ctx, tx, *o.QuoteID)
		if err != nil {
			return err
		}
		if quote.ArbitraryAmount && (merchantID != nil || kolID != nil) {
			return ErrNotEligible
		}
		chain, err := s.org.ReferralChain(ctx, tx, o.CustomerID)
		if err != nil {
			return err
		}
		snap := snapshotRow{OrderID: o.ID, OperatorID: o.OperatorID, CustomerID: o.CustomerID, PolicyID: policy.ID, DirectRate: policy.DirectRate, IndirectRate: policy.IndirectRate, GiftRemainder: "0", Status: "reserved", CreatedAt: at}
		if len(chain) > 0 {
			v := chain[0].InviterID
			snap.DirectCustomerID = &v
		}
		if len(chain) > 1 {
			v := chain[1].InviterID
			snap.IndirectCustomerID = &v
		}
		price := o.DueMoney
		firstPurchaseChecked := false
		if chosen.MerchantCampaignID != "" && chosen.KOLCampaignID != "" {
			var count int64
			if err = tx.Table("incentives_combinations").Where("operator_id=? AND merchant_campaign_id=? AND kol_campaign_id=?", o.OperatorID, chosen.MerchantCampaignID, chosen.KOLCampaignID).Count(&count).Error; err != nil {
				return err
			}
			if count != 1 {
				return ErrCombination
			}
		}
		for _, selected := range []struct{ id, kind string }{{chosen.MerchantCampaignID, "merchant"}, {chosen.KOLCampaignID, "kol"}} {
			if selected.id == "" {
				continue
			}
			var c campaignRow
			var v campaignVersionRow
			if err = tx.First(&c, "id=?", selected.id).Error; err != nil {
				return err
			}
			if c.OperatorID != o.OperatorID || c.Kind != selected.kind {
				return ErrNotEligible
			}
			if err = tx.First(&v, "campaign_id=? AND version=?", c.ID, c.CurrentVersion).Error; err != nil {
				return err
			}
			if !v.Enabled || v.PackageID != quote.PackageID || at.Before(v.StartsAt) || !at.Before(v.EndsAt) {
				return ErrNotEligible
			}
			switch v.Eligibility {
			case "first_order":
				if !firstPurchaseChecked {
					if err := s.requireFirstPurchase(ctx, tx, o, at, mode); err != nil {
						return err
					}
					firstPurchaseChecked = true
				}
			case "existing":
				completed, err := s.commerce.CountCompletedOrders(ctx, tx, o.CustomerID)
				if err != nil {
					return err
				}
				if completed == 0 {
					return ErrNotEligible
				}
			}
			gift, discount := v.GiftATG, ledger.Zero()
			if selected.kind == "merchant" {
				if v.FinalPriceMoney != nil {
					if v.FinalPriceMoney.Cmp(o.DueMoney) > 0 {
						return ErrNotEligible
					}
					price = *v.FinalPriceMoney
					discount = o.DueMoney.Sub(price)
				}
				snap.MerchantCampaignID = &c.ID
				snap.MerchantVersionID = &v.ID
				snap.MerchantGiftATG = gift
				snap.DiscountMoney = discount
			} else {
				if c.OwnerCustomerID == nil || snap.DirectCustomerID == nil || *c.OwnerCustomerID != *snap.DirectCustomerID {
					return ErrNotEligible
				}
				if reserve {
					_, err = s.eligibleKOL(ctx, tx, o.OperatorID, *c.OwnerCustomerID, at)
				} else {
					err = s.previewKOL(ctx, tx, o.OperatorID, *c.OwnerCustomerID, at)
				}
				if err != nil {
					return err
				}
				if v.ConcessionRate.Cmp(policy.DirectRate) > 0 {
					return ErrNotEligible
				}
				exact := new(big.Rat).Mul(o.PaidATG.Add(o.PackageGiftATG).Rat(), v.ConcessionRate.Rat())
				var remainder *big.Rat
				gift, remainder = ledger.Quantize(exact)
				snap.KOLGiftATG = gift
				snap.GiftRemainder = remainder.RatString()
				snap.ConcessionRate = v.ConcessionRate
				snap.KOLCampaignID = &c.ID
				snap.KOLVersionID = &v.ID
				snap.KOLCustomerID = c.OwnerCustomerID
				if err = s.checkKOLCross(tx, o.OperatorID, *c.OwnerCustomerID, o.CustomerID, policy.KOLCrossActivityLimit, at, mode); err != nil {
					return err
				}
				if reserve {
					if err = reserveKOLCross(tx, o.OperatorID, *c.OwnerCustomerID, o.CustomerID); err != nil {
						return err
					}
				}
			}
			if err = s.checkCampaign(tx, Campaign(c), CampaignVersion(v), o.CustomerID, at, mode); err != nil {
				return err
			}
			if reserve {
				if err = reserveCampaign(tx, Campaign(c), o.CustomerID, gift, discount); err != nil {
					return err
				}
			}
		}
		if !reserve {
			out = commerce.MarketingQuote{FinalMoney: price, MerchantGiftATG: snap.MerchantGiftATG, KOLGiftATG: snap.KOLGiftATG}
			return nil
		}
		if err = tx.Create(&snap).Error; err != nil {
			return err
		}
		b, err := json.Marshal(OrderSnapshot(snap))
		if err != nil {
			return err
		}
		out = commerce.MarketingQuote{FinalMoney: price, MerchantGiftATG: snap.MerchantGiftATG, KOLGiftATG: snap.KOLGiftATG, Reference: o.ID, CommissionSnapshot: b}
		return nil
	})
	return
}

func firstPurchaseClaimed(tx *gorm.DB, o commerce.Order, condition string, args ...any) (bool, error) {
	var claimed bool
	q := campaignOrders(tx).Select("1").
		Joins("LEFT JOIN incentives_campaign_versions m ON m.id=s.merchant_version_id").
		Joins("LEFT JOIN incentives_campaign_versions k ON k.id=s.kol_version_id").
		Where("s.customer_id=? AND s.order_id<>?", o.CustomerID, o.ID).
		Where("(m.eligibility='first_order' OR k.eligibility='first_order')").Where("("+condition+")", args...)
	err := tx.Raw("SELECT EXISTS (?)", q).Scan(&claimed).Error
	return claimed, err
}

func (s *Service) requireFirstPurchase(ctx context.Context, tx *gorm.DB, o commerce.Order, at time.Time, mode campaignReservationMode) error {
	completed, err := s.commerce.CountCompletedOrders(ctx, tx, o.CustomerID)
	if err != nil {
		return err
	}
	if completed != 0 {
		if mode == restoreCampaignReservations {
			return commerce.ErrCampaignFulfillmentConflict
		}
		return ErrNotEligible
	}
	condition, args := campaignReservationCondition(at, mode)
	claimed, err := firstPurchaseClaimed(tx, o, "s.status='fulfilled' OR "+condition, args...)
	if err == nil && claimed {
		return ErrNotEligible
	}
	return err
}

func checkUseLimit(used, reserved, limit int64, mode campaignReservationMode) error {
	if limit == 0 || used+reserved < limit {
		return nil
	}
	if mode == restoreCampaignReservations && used >= limit {
		return commerce.ErrCampaignFulfillmentConflict
	}
	return ErrLimit
}

func (s *Service) checkCampaign(tx *gorm.DB, c Campaign, v CampaignVersion, customer string, at time.Time, mode campaignReservationMode) error {
	var counter struct{ Used, Reserved int64 }
	if err := tx.Table("incentives_campaign_customer_counts").Where("campaign_id=? AND customer_id=?", c.ID, customer).Limit(1).Find(&counter).Error; err != nil {
		return err
	}
	totalReserved, customerReserved := c.ReservedUses, counter.Reserved
	if mode != restoreCampaignReservations {
		q := campaignReservationProjection(tx, at, mode)
		if c.Kind == "kol" {
			q = q.Where("s.kol_campaign_id=?", c.ID)
		} else {
			q = q.Where("s.merchant_campaign_id=?", c.ID)
		}
		if v.TotalUseLimit == 0 {
			q = q.Where("s.customer_id=?", customer)
		}
		if mode == previewCampaignReservations {
			totalReserved, customerReserved = 0, 0
		}
		var reservations struct{ Total, Customer int64 }
		if err := q.Select("count(*) AS total,count(*) FILTER (WHERE s.customer_id=?) AS customer", customer).Scan(&reservations).Error; err != nil {
			return err
		}
		totalReserved += reservations.Total
		customerReserved += reservations.Customer
	}
	totalErr := checkUseLimit(c.UsedUses, totalReserved, v.TotalUseLimit, mode)
	customerErr := checkUseLimit(counter.Used, customerReserved, v.PerCustomerLimit, mode)
	if totalErr == nil || errors.Is(customerErr, commerce.ErrCampaignFulfillmentConflict) {
		return customerErr
	}
	return totalErr
}

func reserveCampaign(tx *gorm.DB, c Campaign, customer string, gift, discount ledger.Decimal) error {
	if err := tx.Exec(`INSERT INTO incentives_campaign_customer_counts(campaign_id,customer_id) VALUES(?,?) ON CONFLICT DO NOTHING`, c.ID, customer).Error; err != nil {
		return err
	}
	if err := tx.Exec(`UPDATE incentives_campaign_customer_counts SET reserved=reserved+1 WHERE campaign_id=? AND customer_id=?`, c.ID, customer).Error; err != nil {
		return err
	}
	return tx.Model(&campaignRow{}).Where("id=?", c.ID).Updates(map[string]any{"reserved_uses": c.ReservedUses + 1, "reserved_gift_atg": c.ReservedGiftATG.Add(gift), "reserved_discount_money": c.ReservedDiscountMoney.Add(discount)}).Error
}

func (s *Service) checkKOLCross(tx *gorm.DB, operator, kol, customer string, limit int, at time.Time, mode campaignReservationMode) error {
	if limit == 0 {
		return nil
	}
	var counter struct{ Used, Reserved int64 }
	if err := tx.Table("incentives_kol_customer_counts").Where("operator_id=? AND kol_customer_id=? AND customer_id=?", operator, kol, customer).Limit(1).Find(&counter).Error; err != nil {
		return err
	}
	reserved := counter.Reserved
	if mode != restoreCampaignReservations {
		q := campaignReservationProjection(tx, at, mode).Where("s.operator_id=? AND s.kol_customer_id=? AND s.customer_id=?", operator, kol, customer)
		if mode == previewCampaignReservations {
			reserved = 0
		}
		var count int64
		if err := q.Count(&count).Error; err != nil {
			return err
		}
		reserved += count
	}
	return checkUseLimit(counter.Used, reserved, int64(limit), mode)
}

func reserveKOLCross(tx *gorm.DB, operator, kol, customer string) error {
	if err := tx.Exec(`INSERT INTO incentives_kol_customer_counts(operator_id,kol_customer_id,customer_id) VALUES(?,?,?) ON CONFLICT DO NOTHING`, operator, kol, customer).Error; err != nil {
		return err
	}
	return tx.Exec(`UPDATE incentives_kol_customer_counts SET reserved=reserved+1 WHERE operator_id=? AND kol_customer_id=? AND customer_id=?`, operator, kol, customer).Error
}

func (s *Service) Fulfill(ctx context.Context, tx *gorm.DB, o commerce.Order) error {
	return s.resolveCampaigns(ctx, tx, o, true)
}
func (s *Service) Release(ctx context.Context, tx *gorm.DB, o commerce.Order) error {
	return s.resolveCampaigns(ctx, tx, o, false)
}
func (s *Service) resolveCampaigns(ctx context.Context, tx *gorm.DB, o commerce.Order, fulfill bool) error {
	if tx == nil {
		return ErrInvalidInput
	}
	return s.within(ctx, tx, func(tx *gorm.DB) error {
		if err := s.LockBusiness(ctx, tx, o.OperatorID); err != nil {
			return err
		}
		var snap snapshotRow
		if err := tx.First(&snap, "order_id=?", o.ID).Error; err != nil {
			return err
		}
		if snap.OperatorID != o.OperatorID || snap.CustomerID != o.CustomerID {
			return ErrNotEligible
		}
		target := "released"
		if fulfill {
			target = "fulfilled"
		}
		if snap.Status == target {
			return nil
		}
		if snap.Status == "fulfilled" {
			return ErrConflict
		}
		restored := snap.Status == "released" && fulfill
		if fulfill && (snap.MerchantVersionID != nil || snap.KOLVersionID != nil) {
			if restored {
				if err := s.checkCampaignRestoration(ctx, tx, o, snap); err != nil {
					return err
				}
			} else {
				var firstPurchase bool
				if err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM incentives_campaign_versions
					WHERE (id=? OR id=?) AND eligibility='first_order')`, snap.MerchantVersionID, snap.KOLVersionID).Scan(&firstPurchase).Error; err != nil {
					return err
				}
				if firstPurchase {
					claimed, err := firstPurchaseClaimed(tx, o, "s.status='fulfilled'")
					if err != nil {
						return err
					}
					if claimed {
						return ErrNotEligible
					}
				}
			}
		}
		kind := "campaign.commitment_" + target
		if restored {
			kind = "campaign.late_commitment_restored"
		}
		return s.updateCampaignCommitment(tx, snap, target, kind)
	})
}

func (s *Service) checkCampaignRestoration(ctx context.Context, tx *gorm.DB, o commerce.Order, snap snapshotRow) error {
	var at time.Time
	if err := tx.Raw("SELECT clock_timestamp()").Scan(&at).Error; err != nil {
		return err
	}
	if err := s.expireRelatedCampaignReservations(tx, o.OperatorID, o.CustomerID, snap.MerchantCampaignID, snap.KOLCampaignID, at); err != nil {
		return err
	}
	var held bool
	if snap.KOLCustomerID != nil {
		var policy policyRow
		if err := tx.Select("kol_cross_activity_limit").First(&policy, "id=?", snap.PolicyID).Error; err != nil {
			return err
		}
		err := s.checkKOLCross(tx, o.OperatorID, *snap.KOLCustomerID, o.CustomerID, policy.KOLCrossActivityLimit, at, restoreCampaignReservations)
		if errors.Is(err, ErrLimit) {
			held = true
		} else if err != nil {
			return err
		}
	}
	var firstPurchase bool
	for _, versionID := range []*string{snap.MerchantVersionID, snap.KOLVersionID} {
		if versionID == nil {
			continue
		}
		var version campaignVersionRow
		if err := tx.First(&version, "id=?", *versionID).Error; err != nil {
			return err
		}
		firstPurchase = firstPurchase || version.Eligibility == "first_order"
		var campaign campaignRow
		if err := tx.First(&campaign, "id=?", version.CampaignID).Error; err != nil {
			return err
		}
		err := s.checkCampaign(tx, Campaign(campaign), CampaignVersion(version), o.CustomerID, at, restoreCampaignReservations)
		if errors.Is(err, ErrLimit) {
			held = true
		} else if err != nil {
			return err
		}
	}
	if firstPurchase {
		if err := s.requireFirstPurchase(ctx, tx, o, at, restoreCampaignReservations); err != nil {
			return err
		}
	}
	if held {
		return ErrLimit
	}
	return nil
}

func (s *Service) updateCampaignCommitment(tx *gorm.DB, snap snapshotRow, target, kind string) error {
	var reservedDelta, usedDelta int64
	if snap.Status == "reserved" {
		reservedDelta = -1
	}
	if target == "fulfilled" {
		usedDelta = 1
	}
	for _, item := range []struct {
		id             *string
		gift, discount ledger.Decimal
	}{{snap.MerchantCampaignID, snap.MerchantGiftATG, snap.DiscountMoney}, {snap.KOLCampaignID, snap.KOLGiftATG, ledger.Zero()}} {
		if item.id == nil {
			continue
		}
		giftReserved, discountReserved := ledger.Zero(), ledger.Zero()
		if reservedDelta < 0 {
			giftReserved, discountReserved = item.gift.Neg(), item.discount.Neg()
		}
		giftUsed, discountUsed := ledger.Zero(), ledger.Zero()
		if usedDelta > 0 {
			giftUsed, discountUsed = item.gift, item.discount
		}
		if err := tx.Exec(`UPDATE incentives_campaigns SET reserved_uses=reserved_uses+?,used_uses=used_uses+?,reserved_gift_atg=reserved_gift_atg+?,used_gift_atg=used_gift_atg+?,reserved_discount_money=reserved_discount_money+?,used_discount_money=used_discount_money+? WHERE id=?`, reservedDelta, usedDelta, giftReserved, giftUsed, discountReserved, discountUsed, *item.id).Error; err != nil {
			return err
		}
		if err := tx.Exec(`UPDATE incentives_campaign_customer_counts SET reserved=reserved+?,used=used+? WHERE campaign_id=? AND customer_id=?`, reservedDelta, usedDelta, *item.id, snap.CustomerID).Error; err != nil {
			return err
		}
	}
	if snap.KOLCustomerID != nil {
		if err := tx.Exec(`UPDATE incentives_kol_customer_counts SET reserved=reserved+?,used=used+? WHERE operator_id=? AND kol_customer_id=? AND customer_id=?`, reservedDelta, usedDelta, snap.OperatorID, *snap.KOLCustomerID, snap.CustomerID).Error; err != nil {
			return err
		}
	}
	if err := tx.Model(&snap).Where("order_id=?", snap.OrderID).Update("status", target).Error; err != nil {
		return err
	}
	return s.event(tx, snap.OperatorID, snap.OrderID, kind, map[string]any{"order_id": snap.OrderID})
}
