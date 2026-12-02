package commerce

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const campaignFulfillmentConflictEventCondition = "e.kind='" + campaignFulfillmentConflictEvent + "'"

// MarkCampaignFulfillmentConflict preserves a timely allocated receipt that
// cannot be delivered because the released activity place has since been used.
func (s *Service) MarkCampaignFulfillmentConflict(ctx context.Context, customerID, orderID string) error {
	return s.within(ctx, nil, func(tx *gorm.DB) error {
		o, err := s.lockUndeliveredPackage(ctx, tx, customerID, orderID)
		if err != nil {
			return err
		}
		if o.ExternalAllocatedMoney.Sign() <= 0 || (o.Status != "paid" && o.Status != "exception") {
			return ErrOrderState
		}
		recorded, err := campaignFulfillmentConflictRecorded(tx, o.ID)
		if err != nil || recorded {
			return err
		}
		if o.ExceptionReason == "" || o.ExceptionReason == "timely_payment_requires_commitment_restoration" {
			o.Status = "exception"
			o.ExceptionReason = CampaignFulfillmentConflictReason
			if err := s.saveOrder(tx, o, nil); err != nil {
				return err
			}
		}
		return s.event(tx, o.OperatorID, o.ID, campaignFulfillmentConflictEvent, map[string]any{"order_id": o.ID})
	})
}

func campaignFulfillmentConflictRecorded(tx *gorm.DB, orderID string) (bool, error) {
	var found bool
	err := tx.Raw("SELECT EXISTS (SELECT 1 FROM commerce_events e WHERE e.aggregate_id=? AND "+campaignFulfillmentConflictEventCondition+")", orderID).Scan(&found).Error
	return found, err
}

// MarkUndeliveredRefund stops delivery of a paid package that has not been
// granted. The original payment stays held until the refund is approved or the
// request is cancelled.
func (s *Service) MarkUndeliveredRefund(ctx context.Context, tx *gorm.DB, customerID, orderID string) (Order, error) {
	return s.markUndeliveredRefund(ctx, tx, customerID, orderID, false)
}

// MarkUndeliveredChannelRefund also closes a verified return of a top-up whose
// balance was never credited. Ordinary refund requests still exclude top-ups.
func (s *Service) MarkUndeliveredChannelRefund(ctx context.Context, tx *gorm.DB, customerID, orderID string) (Order, error) {
	return s.markUndeliveredRefund(ctx, tx, customerID, orderID, true)
}

func (s *Service) markUndeliveredRefund(ctx context.Context, tx *gorm.DB, customerID, orderID string, channelReturn bool) (Order, error) {
	var out Order
	err := s.within(ctx, tx, func(tx *gorm.DB) error {
		o, err := s.lockUndeliveredPackage(ctx, tx, customerID, orderID)
		if err != nil {
			return err
		}
		if o.Kind == "topup" && !channelReturn {
			return ErrOrderState
		}
		if o.ExceptionReason == deliveryRefundRequestedReason {
			out = o
			return nil
		}
		if o.Status != "paid" && o.Status != "exception" {
			return ErrOrderState
		}
		o.Status = "exception"
		o.ExceptionReason = deliveryRefundRequestedReason
		return s.saveOrder(tx, o, &out)
	})
	return out, err
}

// ClearUndeliveredRefund returns a not-yet-approved package to the delivery queue.
func (s *Service) ClearUndeliveredRefund(ctx context.Context, tx *gorm.DB, customerID, orderID string) error {
	return s.within(ctx, tx, func(tx *gorm.DB) error {
		o, err := s.lockUndeliveredPackage(ctx, tx, customerID, orderID)
		if err != nil {
			return err
		}
		if o.ExceptionReason != deliveryRefundRequestedReason {
			return nil
		}
		conflict, err := campaignFulfillmentConflictRecorded(tx, o.ID)
		if err != nil {
			return err
		}
		if conflict {
			o.ExceptionReason = CampaignFulfillmentConflictReason
			return s.saveOrder(tx, o, nil)
		}
		o.ExceptionReason = ""
		o.Status = "paid"
		if o.CoverageStatus == "released" || o.InternalStatus == "released" {
			o.Status = "exception"
			o.ExceptionReason = "timely_payment_requires_commitment_restoration"
		}
		return s.saveOrder(tx, o, nil)
	})
}

// ReleaseUndeliveredPackage returns held wallet and commission funds and frees
// the reserved supply. External receipt funds stay on the order until the
// caller moves them into the refund payout.
func (s *Service) ReleaseUndeliveredPackage(ctx context.Context, tx *gorm.DB, customerID, orderID, actorID string) (Order, error) {
	var out Order
	err := s.within(ctx, tx, func(tx *gorm.DB) error {
		o, err := s.lockUndeliveredPackage(ctx, tx, customerID, orderID)
		if err != nil {
			return err
		}
		if o.ExceptionReason != deliveryRefundRequestedReason {
			return ErrOrderState
		}
		if o.InternalStatus == "held" && o.HoldID != nil {
			if o.CommissionMoney.Sign() > 0 {
				if s.commissionFunding == nil {
					return ErrNotReady
				}
				if err = s.commissionFunding.ReleaseCommissionFunding(ctx, tx, o.OperatorID, o.CustomerID, o.ID); err != nil {
					return err
				}
			}
			if _, err = s.ledger.Release(ctx, tx, o.OperatorID, *o.HoldID, "undelivered-refund:"+o.ID); err != nil {
				return err
			}
			o.InternalStatus = "released"
		}
		if o.CoverageStatus == "reserved" {
			if s.coverage == nil {
				return ErrNotReady
			}
			if err = s.coverage.Release(ctx, tx, o); err != nil {
				return err
			}
			o.CoverageStatus = "released"
		}
		if o.MarketingReference != "" {
			if s.marketing == nil {
				return ErrNotReady
			}
			if err = s.marketing.Release(ctx, tx, o); err != nil {
				return err
			}
		}
		now := s.now()
		o.Status = "closed"
		o.ExceptionReason = ""
		o.ClosedAt = &now
		_ = actorID
		return s.saveOrder(tx, o, &out)
	})
	return out, err
}

func (s *Service) lockUndeliveredPackage(ctx context.Context, tx *gorm.DB, customerID, orderID string) (Order, error) {
	var observed orderRow
	if err := tx.First(&observed, "id=? AND customer_id=?", orderID, customerID).Error; err != nil {
		return Order{}, err
	}
	if _, err := s.org.LockOwnership(ctx, tx, customerID, observed.OperatorID, observed.OwnershipVersion); err != nil {
		return Order{}, err
	}
	if err := s.lockBusinessScope(ctx, tx, observed.OperatorID); err != nil {
		return Order{}, err
	}
	var row orderRow
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id=? AND customer_id=?", orderID, customerID).Error; err != nil {
		return Order{}, err
	}
	o := Order(row)
	if o.Kind != "package" && o.Kind != "renewal" && o.Kind != "topup" {
		return Order{}, ErrOrderState
	}
	var deliveries int64
	if err := tx.Table("commerce_deliveries").Where("order_id=?", o.ID).Count(&deliveries).Error; err != nil {
		return Order{}, err
	}
	if deliveries > 0 || o.Status == "completed" {
		return Order{}, ErrOrderState
	}
	return o, nil
}

func (s *Service) saveOrder(tx *gorm.DB, o Order, out *Order) error {
	row := orderRow(o)
	if err := tx.Save(&row).Error; err != nil {
		return err
	}
	if out != nil {
		*out = Order(row)
	}
	return nil
}
