package portal

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
)

const endedProcurementPayment = `(i.state='closed' AND COALESCE(i.provider_id,'')<>'')`

const procurementOnlineReceiptClaims = `(EXISTS (SELECT 1 FROM payments_verified_facts f
 WHERE f.operator_id=p.supplier_id::text AND f.order_id=p.id::text AND f.kind='receipt')
 OR EXISTS (SELECT 1 FROM payments_webhook_inbox h JOIN payments_merchants m ON m.id=h.merchant_id
 WHERE m.operator_id=p.supplier_id::text AND h.hint->>'order_id'=p.id::text
 AND (h.hint->>'kind'='receipt' OR h.hint->>'payment_observed'='true'))
 OR EXISTS (SELECT 1 FROM payments_intents observed WHERE observed.operator_id=p.supplier_id::text
 AND observed.order_id=p.id::text AND observed.kvoucher_payment_observed))`

const procurementReceiptClaims = `(` + procurementOnlineReceiptClaims + ` OR EXISTS (SELECT 1 FROM commerce_receipts r
 WHERE r.verified_order_id=p.id AND r.operator_id=p.supplier_id))`

// A failed quote has no provider outcome. It neither closes its order nor
// conflicts with an authenticated final outcome for the selected payment.
const procurementPaymentEnded = `NOT ` + procurementReceiptClaims + `
 AND EXISTS (SELECT 1 FROM payments_intents i JOIN payments_merchants m ON m.id=i.merchant_id
 WHERE i.operator_id=p.supplier_id::text AND i.order_id=p.id::text AND m.driver<>'manual'
 AND ` + endedProcurementPayment + `
 AND NOT EXISTS (SELECT 1 FROM portal_procurement_checkouts c WHERE c.order_id=p.id AND c.merchant_id::text<>i.merchant_id))
 AND NOT EXISTS (SELECT 1 FROM payments_intents i JOIN payments_merchants m ON m.id=i.merchant_id
 WHERE i.operator_id=p.supplier_id::text AND i.order_id=p.id::text AND m.driver<>'manual'
 AND i.state<>'failed' AND (` + endedProcurementPayment + `) IS NOT TRUE)`

// The actual receipt must already be identifiable, whole and timely at the
// reservation cutoff. Pending valuations and unmatched funds remain visible
// in payments without extending the reservation.
const procurementDeliverableReceipt = `FROM commerce_receipts r
 LEFT JOIN payments_verified_facts f ON f.operator_id=p.supplier_id::text AND f.order_id=p.id::text
 AND f.kind='receipt' AND f.receipt_id=r.id::text
 WHERE r.operator_id=p.supplier_id AND r.verified_order_id=p.id
 AND r.allocation_ready_at<p.hold_expires_at
 AND COALESCE(r.paid_at,r.observed_at)<=LEAST(p.expires_at,p.created_at+interval '20 minutes')
 AND r.allocated_money=0 AND r.gross_money-r.payment_fee_money=p.due_money
 AND (f.id IS NOT NULL OR (r.provider='manual' AND NOT ` + procurementOnlineReceiptClaims + `
  AND NOT EXISTS (SELECT 1 FROM portal_procurement_checkouts c LEFT JOIN payments_merchants m ON m.id=c.merchant_id::text
   WHERE c.order_id=p.id AND COALESCE(m.driver,'unknown')<>'manual')
  AND NOT EXISTS (SELECT 1 FROM payments_intents i JOIN payments_merchants m ON m.id=i.merchant_id
   WHERE i.operator_id=p.supplier_id::text AND i.order_id=p.id::text AND m.driver<>'manual' AND i.state NOT IN ('closed','failed'))))
 AND NOT EXISTS (SELECT 1 FROM payments_intents i WHERE i.operator_id=f.operator_id AND i.merchant_id=f.merchant_id
  AND i.order_id=f.order_id AND i.kvoucher_terminal_status='refunded')
 AND NOT EXISTS (SELECT 1 FROM payments_kvoucher_review_resolutions v WHERE v.operator_id=f.operator_id
  AND v.merchant_id=f.merchant_id AND v.order_id=f.order_id AND v.outcome='refunded')`

const procurementReceiptInDelivery = `EXISTS (SELECT 1 ` + procurementDeliverableReceipt + `
 AND EXISTS (SELECT 1 FROM durable_jobs j WHERE j.queue='portal-delivery' AND j.kind='receipt'
  AND j.business_key=r.id::text||':'||p.id::text AND j.status IN ('pending','running')))`

const procurementAwaitingPayment = `p.status='awaiting_payment' AND p.allocated_money=0`

func (a *Application) dueProcurementOrders(ctx context.Context) *gorm.DB {
	return a.DB.WithContext(ctx).Table("cooperation_purchase_orders p").Where(procurementAwaitingPayment).
		Where(`((p.hold_expires_at<=statement_timestamp() AND NOT (` + procurementReceiptInDelivery + `)) OR
 (p.hold_expires_at>statement_timestamp() AND (` + procurementPaymentEnded + `)))`)
}

func (a *Application) hasExpiredProcurementWork(ctx context.Context) (bool, error) {
	return a.workerCandidate(ctx, "SELECT EXISTS (?)", a.dueProcurementOrders(ctx).Select("1"))
}

func (a *Application) procurementExpiryCandidates(ctx context.Context, limit int) ([]string, error) {
	var orders []string
	err := a.dueProcurementOrders(ctx).Order("p.hold_expires_at,p.id").Limit(limit).Pluck("p.id", &orders).Error
	return orders, err
}

func (a *Application) expireProcurementOrder(ctx context.Context, orderID string) error {
	return a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return a.closeDueProcurementOrder(ctx, tx, "", orderID, true)
	})
}

func (a *Application) closeProcurementAfterPaymentEndTx(ctx context.Context, tx *gorm.DB, supplier, orderID string) error {
	return a.closeDueProcurementOrder(ctx, tx, supplier, orderID, false)
}

func (a *Application) closeDueProcurementOrder(ctx context.Context, tx *gorm.DB, supplier, orderID string, checkHold bool) error {
	if err := payments.LockOrderPayment(tx, orderID); err != nil {
		return err
	}
	var order struct {
		cooperation.PurchaseOrder
		HoldEnded, PaymentMethodEnded bool
	}
	q := tx.WithContext(ctx).Table("cooperation_purchase_orders p").Where(procurementAwaitingPayment).Where("p.id=?", orderID)
	if supplier != "" {
		q = q.Where("p.supplier_id=?", supplier)
	}
	err := q.Select(`p.id,p.supplier_id,p.due_money,p.created_at,p.expires_at,p.hold_expires_at,
 p.hold_expires_at<=clock_timestamp() AS hold_ended,
 (` + procurementPaymentEnded + `) AS payment_method_ended`).Limit(1).Find(&order).Error
	if err != nil || order.ID == "" {
		return err
	}
	if order.PaymentMethodEnded {
		return a.Cooperation.ClosePurchaseForPaymentWindow(ctx, tx, order.SupplierID, order.ID, commerce.PaymentClosureProof{
			VerifiedUnpaid: true, PaymentTerminal: true, EvidenceReference: "原付款通道已核实拒绝或过期，无冲突付款尝试或已核实收款",
		})
	}
	if !checkHold || !order.HoldEnded {
		return nil
	}
	if err = a.Payments.RecoverTimelyOrderReceipt(ctx, tx, order.SupplierID, order.ID, order.PaymentDeadline(), order.HoldExpiresAt, order.DueMoney); err != nil {
		return err
	}
	var receipt struct{ ID, JobStatus string }
	err = tx.Raw(`SELECT receipt.id,COALESCE(j.status,'') AS job_status
 FROM cooperation_purchase_orders p JOIN LATERAL (SELECT r.id `+procurementDeliverableReceipt+`) receipt ON true
 LEFT JOIN durable_jobs j ON j.queue='portal-delivery' AND j.kind='receipt' AND j.business_key=receipt.id::text||':'||p.id::text
 WHERE p.id=? ORDER BY CASE WHEN j.status IN ('pending','running') THEN 0 WHEN j.status IS NULL THEN 1 ELSE 2 END,
 receipt.id LIMIT 1`, orderID).Scan(&receipt).Error
	if err != nil {
		return err
	}
	if receipt.JobStatus == "pending" || receipt.JobStatus == "running" {
		return nil
	}
	if receipt.ID != "" {
		// Repair delivery if the original job is absent or terminal. A real,
		// fully verified payment remains owed even if its first job ran out.
		purchase := cooperation.PurchaseOrder{ID: order.ID, SupplierID: order.SupplierID}
		err := tx.Transaction(func(allocate *gorm.DB) error {
			_, err := a.applyVerifiedProcurementReceipt(ctx, allocate, purchase, receipt.ID)
			return err
		})
		if err == nil {
			deliveryErr := tx.Transaction(func(delivery *gorm.DB) error {
				return a.fulfillProcurementOrder(ctx, delivery, purchase, "verified-procurement-worker")
			})
			if deliveryErr != nil && receipt.JobStatus == "" {
				payload, _ := json.Marshal(map[string]string{"receipt_id": receipt.ID, "order_id": order.ID, "operator_id": order.SupplierID})
				_, err = a.Jobs.EnqueueTx(tx, jobs.Input{Queue: "portal-delivery", Kind: "receipt", BusinessKey: receipt.ID + ":" + order.ID, Payload: payload, MaxAttempts: 20})
			}
			return err
		}
		if !errors.Is(err, commerce.ErrDeliveryReview) && !errors.Is(err, commerce.ErrReceiptRestricted) &&
			!errors.Is(err, commerce.ErrWholePayment) && !errors.Is(err, commerce.ErrExcessAllocation) &&
			!errors.Is(err, commerce.ErrLatePayment) && !errors.Is(err, commerce.ErrTimingUnverified) {
			return err
		}
	}
	return a.Cooperation.ClosePurchaseForPaymentWindow(ctx, tx, order.SupplierID, order.ID, commerce.PaymentClosureProof{
		ReservationExpired: true, EvidenceReference: "采购预占期已结束，无可自动关联交付的整笔原收款，释放供货库存占用",
	})
}

func requireOpenProcurementOrder(ctx context.Context, tx *gorm.DB, order cooperation.PurchaseOrder) error {
	if order.Status == "closed" && (order.ClosureReason == "reservation_expired" || order.ClosureReason == "provider_closed") {
		return commerce.ErrOrderExpired
	}
	if order.Status != "awaiting_payment" || !order.AllocatedMoney.IsZero() {
		return commerce.ErrOrderState
	}
	passed, err := customerOrderDeadlinePassed(ctx, tx, order.PaymentDeadline())
	if passed {
		return commerce.ErrOrderExpired
	}
	return err
}

func procurementReceiptClaimed(ctx context.Context, tx *gorm.DB, orderID string) (bool, error) {
	var received bool
	err := tx.WithContext(ctx).Table("cooperation_purchase_orders p").Select(procurementReceiptClaims).Where("p.id=?", orderID).Scan(&received).Error
	return received, err
}

func (a *Application) requireProcurementCheckout(ctx context.Context, tx *gorm.DB, payment payments.Order) error {
	var order cooperation.PurchaseOrder
	if err := tx.WithContext(ctx).Where("id=?", payment.ID).Take(&order).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	if order.SupplierID != payment.OperatorID {
		return commerce.ErrOrderState
	}
	if err := requireOpenProcurementOrder(ctx, tx, order); err != nil {
		return err
	}
	if !payment.AcceptedAt.Equal(order.CreatedAt) || payment.ExpiresAt.After(order.PaymentDeadline()) {
		// Keep an old, immutable provider attempt readable. A new intent must
		// inherit the original purchase window even if the method changes.
		var existing bool
		err := tx.Raw(`SELECT EXISTS (SELECT 1 FROM payments_intents WHERE operator_id=? AND order_id=? AND merchant_id=?)`,
			order.SupplierID, order.ID, payment.MerchantID).Scan(&existing).Error
		if err != nil {
			return err
		}
		if !existing {
			return commerce.ErrOrderExpired
		}
	}
	var checkout procurementCheckout
	err := tx.WithContext(ctx).Select("merchant_id").Where("order_id=?", order.ID).Limit(1).Find(&checkout).Error
	if err != nil {
		return err
	}
	merchant := checkout.MerchantID
	if merchant == "" {
		if merchant, err = a.AutoReplenishments.AutomaticPaymentMerchant(ctx, tx, order.ID); err != nil {
			return err
		}
	}
	if merchant == "" || merchant != payment.MerchantID {
		return commerce.ErrOrderState
	}
	received, err := procurementReceiptClaimed(ctx, tx, order.ID)
	if received {
		return commerce.ErrPaymentUnknown
	}
	return err
}
