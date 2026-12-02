package incentives

import (
	"context"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
)

// A receipt with an unknown payment time can still fund the order. Use
// confirmed payment time only, including when settlement is still pending.
const campaignReceiptMayFundOrder = `EXISTS (SELECT 1 FROM payments_verified_facts f
 LEFT JOIN commerce_receipts r ON r.id=CASE WHEN pg_input_is_valid(f.receipt_id,'uuid') THEN f.receipt_id::uuid END
 WHERE f.kind='receipt' AND f.order_id=o.id::text
 AND f.operator_id IN (o.operator_id::text,o.original_operator_id::text)
 AND NOT COALESCE(COALESCE(r.paid_at,CASE WHEN pg_input_is_valid(f.fact->>'occurred_at','timestamptz')
  THEN (f.fact->>'occurred_at')::timestamptz END)>o.expires_at,false))`

const expiredCampaignOrder = `o.status='pending' AND o.expires_at<=?
 AND o.external_allocated_money=0 AND o.internal_status<>'captured' AND NOT ` + campaignReceiptMayFundOrder

const reopenedCampaignReservation = `s.status='released' AND (
 o.status='paid' OR o.status='exception' AND o.exception_reason='timely_payment_requires_commitment_restoration')`

type campaignReservationMode int

const (
	previewCampaignReservations campaignReservationMode = iota
	checkoutCampaignReservations
	restoreCampaignReservations
)

// An elapsed checkout without payment that could fund it loses its place in
// read-only previews. Checkout releases the same reservations under the payment
// lock and counts any it could not lock. Restoration counts places already
// promised to other orders, so released orders can compete for a free place.
func campaignReservationCondition(at time.Time, mode campaignReservationMode) (string, []any) {
	switch mode {
	case previewCampaignReservations:
		return `(s.status='reserved' AND NOT (` + expiredCampaignOrder + `)) OR (` + reopenedCampaignReservation + `)`, []any{at}
	case checkoutCampaignReservations:
		return `s.status='reserved' OR (` + reopenedCampaignReservation + `)`, nil
	default:
		return `s.status='reserved'`, nil
	}
}

func campaignOrders(tx *gorm.DB) *gorm.DB {
	return tx.Table("incentives_order_snapshots s").Joins("JOIN commerce_orders o ON o.id=s.order_id").
		Where("(s.merchant_campaign_id IS NOT NULL OR s.kol_campaign_id IS NOT NULL)")
}

func campaignReservationProjection(tx *gorm.DB, at time.Time, mode campaignReservationMode) *gorm.DB {
	if mode == checkoutCampaignReservations {
		// Checkout already reads the stored reservation counters. These are
		// the additional orders that have since been paid and reopened.
		return campaignOrders(tx).Where(reopenedCampaignReservation)
	}
	condition, args := campaignReservationCondition(at, mode)
	return campaignOrders(tx).Where("s.status IN ('reserved','released')").Where("("+condition+")", args...)
}

func expiredCampaignReservations(tx *gorm.DB, at any) *gorm.DB {
	return campaignOrders(tx).Where("s.status='reserved'").Where(expiredCampaignOrder, at)
}

func (s *Service) HasExpiredCampaignReservations(ctx context.Context) (bool, error) {
	tx := s.dbFor(ctx, nil)
	var found bool
	err := tx.Raw("SELECT EXISTS (?)", expiredCampaignReservations(tx, gorm.Expr("statement_timestamp()")).Select("1")).Row().Scan(&found)
	return found, err
}

func (s *Service) ExpireCampaignReservations(ctx context.Context, limit int) error {
	var candidates []struct{ OrderID, OperatorID string }
	q := expiredCampaignReservations(s.dbFor(ctx, nil), gorm.Expr("statement_timestamp()"))
	if err := q.Select("s.order_id,s.operator_id").Order("o.expires_at,s.order_id").Limit(limit).Scan(&candidates).Error; err != nil {
		return err
	}
	for _, candidate := range candidates {
		err := s.within(ctx, nil, func(tx *gorm.DB) error {
			if err := payments.LockOrderPayment(tx, candidate.OrderID); err != nil {
				return err
			}
			if err := s.LockBusiness(ctx, tx, candidate.OperatorID); err != nil {
				return err
			}
			return s.expireCampaignReservation(tx, candidate.OperatorID, candidate.OrderID, gorm.Expr("clock_timestamp()"))
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) expireRelatedCampaignReservations(tx *gorm.DB, operator, customer string, merchantID, kolID *string, at time.Time) error {
	var candidates []string
	if err := expiredCampaignReservations(tx, at).Where("s.operator_id=?", operator).
		Where("(s.customer_id=? OR s.merchant_campaign_id=? OR s.kol_campaign_id=?)", customer, merchantID, kolID).
		Order("s.order_id").Pluck("s.order_id", &candidates).Error; err != nil {
		return err
	}
	for _, orderID := range candidates {
		locked, err := payments.TryLockOrderPayment(tx, orderID)
		if err != nil {
			return err
		}
		if locked {
			if err := s.expireCampaignReservation(tx, operator, orderID, at); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) expireCampaignReservation(tx *gorm.DB, operator, orderID string, at any) error {
	var snap snapshotRow
	q := expiredCampaignReservations(tx, at).Select("s.*").Where("s.operator_id=? AND s.order_id=?", operator, orderID).Limit(1).Find(&snap)
	if q.Error != nil || q.RowsAffected == 0 {
		return q.Error
	}
	return s.updateCampaignCommitment(tx, snap, "released", "campaign.commitment_expired")
}
