package portal

import (
	"context"
	"errors"

	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
)

const customerOrderAwaitingPayment = `o.status='pending' AND o.external_allocated_money=0 AND o.internal_status<>'captured'`

const customerPaymentEndedSQL = `EXISTS (SELECT 1 FROM portal_order_checkout c
 JOIN payments_intents i ON i.merchant_id=c.merchant_id::text AND i.order_id=o.id::text AND i.operator_id=o.operator_id::text
 JOIN payments_merchants m ON m.id=i.merchant_id AND m.driver<>'manual'
 WHERE c.order_id=o.id AND c.customer_id=o.customer_id AND i.state='closed' AND COALESCE(i.provider_id,'')<>'')
 AND NOT EXISTS (SELECT 1 FROM payments_intents i JOIN payments_merchants m ON m.id=i.merchant_id
  WHERE i.order_id=o.id::text AND i.operator_id=o.operator_id::text AND m.driver<>'manual' AND i.state NOT IN ('closed','failed'))
 AND NOT (` + customerOrderReceiptClaims + `)`

const customerOrderReceiptClaims = commerce.RetailOnlineReceiptClaimsSQL + `
 OR EXISTS (SELECT 1 FROM commerce_receipts r WHERE r.verified_order_id=o.id AND r.operator_id=o.operator_id)`

const customerManualReceiptAllowed = `NOT (` + commerce.RetailOnlineReceiptClaimsSQL + `)
 AND NOT EXISTS (SELECT 1 FROM portal_order_checkout c LEFT JOIN payments_merchants m ON m.id=c.merchant_id::text
  WHERE c.order_id=o.id AND c.merchant_id IS NOT NULL AND COALESCE(m.driver,'unknown')<>'manual')
 AND NOT EXISTS (SELECT 1 FROM payments_intents i JOIN payments_merchants m ON m.id=i.merchant_id
  WHERE i.order_id=o.id::text AND i.operator_id=o.operator_id::text AND m.driver<>'manual' AND i.state NOT IN ('closed','failed'))`

const customerOrderUnrestrictedReceipt = `AND NOT EXISTS (SELECT 1 FROM remediation_chargebacks b
 WHERE b.operator_id=r.operator_id AND b.receipt_id=r.id AND b.state='disputed' AND b.restrictions_applied_at IS NULL)
 AND (r.provider<>'manual' OR (` + customerManualReceiptAllowed + `))`

const customerReceiptInDeliverySQL = `EXISTS (SELECT 1 ` + commerce.RetailDeliverableReceiptSQL + ` ` + customerOrderUnrestrictedReceipt + `
 AND EXISTS (SELECT 1 FROM durable_jobs j WHERE j.queue='portal-delivery' AND j.kind='receipt'
 AND j.business_key=r.id::text||':'||o.id::text AND j.status IN ('pending','running')))`

func (a *Application) expireCustomerOrder(ctx context.Context, customerID, orderID string) error {
	return a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return a.closeDueCustomerOrder(ctx, tx, customerID, "", orderID, true)
	})
}

func (a *Application) closeDueCustomerOrder(ctx context.Context, tx *gorm.DB, customer, operator, orderID string, checkHold bool) error {
	if err := payments.LockOrderPayment(tx, orderID); err != nil {
		return err
	}
	var order struct {
		ID, CustomerID, OperatorID    string
		HoldEnded, PaymentMethodEnded bool
	}
	q := tx.WithContext(ctx).Table("commerce_orders o").Where(customerOrderAwaitingPayment).Where("o.id=?", orderID)
	if customer != "" {
		q = q.Where("o.customer_id=?", customer)
	}
	if operator != "" {
		q = q.Where("o.operator_id=?", operator)
	}
	err := q.Select(`o.id,o.customer_id,o.operator_id,o.created_at<=clock_timestamp()-interval '1 hour' AS hold_ended,
 (` + customerPaymentEndedSQL + `) AS payment_method_ended`).Limit(1).Find(&order).Error
	if err != nil || order.ID == "" {
		return err
	}
	if order.PaymentMethodEnded {
		_, err := a.Commerce.CloseOrder(ctx, tx, order.CustomerID, order.ID, commerce.PaymentClosureProof{
			VerifiedUnpaid: true, PaymentTerminal: true, EvidenceReference: "原付款通道已核实拒绝或过期，无冲突付款尝试或已核实收款",
		})
		return err
	}
	if !checkHold || !order.HoldEnded {
		return nil
	}
	o, err := a.Commerce.GetOrder(ctx, tx, order.CustomerID, order.ID)
	if err != nil {
		return err
	}
	due := o.DueMoney.Sub(o.InternalMoney).Sub(o.CommissionMoney)
	if err := a.Payments.RecoverTimelyOrderReceipt(ctx, tx, o.OperatorID, o.ID, o.ExpiresAt, o.CreatedAt.Add(commerce.OrderReservationWindow), due); err != nil {
		return err
	}
	var receipt struct{ ID, JobStatus string }
	err = tx.Raw(`SELECT receipt.id,COALESCE(j.status,'') AS job_status
 FROM commerce_orders o JOIN LATERAL (SELECT r.id `+commerce.RetailDeliverableReceiptSQL+` `+customerOrderUnrestrictedReceipt+`) receipt ON true
 LEFT JOIN durable_jobs j ON j.queue='portal-delivery' AND j.kind='receipt' AND j.business_key=receipt.id::text||':'||o.id::text
 WHERE o.id=? ORDER BY CASE WHEN j.status IN ('pending','running') THEN 0 WHEN j.status IS NULL THEN 1 ELSE 2 END,
 receipt.id LIMIT 1`, orderID).Scan(&receipt).Error
	if err != nil {
		return err
	}
	if receipt.JobStatus == "pending" || receipt.JobStatus == "running" {
		return nil
	}
	if receipt.ID != "" {
		err = tx.Transaction(func(apply *gorm.DB) error {
			return a.applyCustomerReceipt(ctx, apply, o.OperatorID, o, receipt.ID)
		})
		if err == nil {
			return a.enqueueReceiptDelivery(tx, o.OperatorID, o.ID, receipt.ID, receipt.ID+":"+o.ID+":reservation-recovery")
		}
		if !errors.Is(err, commerce.ErrReceiptRestricted) && !errors.Is(err, commerce.ErrDeliveryReview) &&
			!errors.Is(err, commerce.ErrWholePayment) && !errors.Is(err, commerce.ErrExcessAllocation) &&
			!errors.Is(err, commerce.ErrTimingUnverified) && !errors.Is(err, commerce.ErrLatePayment) && !errors.Is(err, commerce.ErrPaymentUnknown) {
			return err
		}
	}
	_, err = a.Commerce.CloseOrder(ctx, tx, order.CustomerID, order.ID, commerce.PaymentClosureProof{
		ReservationExpired: true, EvidenceReference: "订单预占期已结束，无可自动关联交付的整笔原收款，释放订单占用",
	})
	return err
}

func (s portalReceiptSink) CloseUnpaidOrderAfterPayment(ctx context.Context, tx *gorm.DB, original payments.Order) error {
	a := s.Application
	if err := a.closeDueCustomerOrder(ctx, tx, "", original.OperatorID, original.ID, false); err != nil {
		return err
	}
	return a.closeProcurementAfterPaymentEndTx(ctx, tx, original.OperatorID, original.ID)
}
