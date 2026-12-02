package portal

import (
	"context"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"github.com/tokpath/tokstudio/backend/internal/remediation"
	"gorm.io/gorm"
)

func requireKVoucherDeliveryAllowed(ctx context.Context, tx *gorm.DB, operator, order, receipt string) error {
	if err := payments.LockOrderPayment(tx, order); err != nil {
		return err
	}
	var blocked bool
	var err error
	if receipt != "" {
		blocked, err = payments.KVoucherRefundedReceipt(ctx, tx, operator, receipt)
	} else {
		blocked, err = payments.KVoucherOrderRefundReview(ctx, tx, operator, order)
	}
	if err != nil {
		return err
	}
	if blocked {
		return commerce.ErrDeliveryReview
	}
	return nil
}

func (a *Application) kvoucherReviewAction(c *gin.Context, operator, actor, action string) {
	order, merchant, ok := strings.Cut(c.Param("id"), ":")
	if !ok || uuid.Validate(order) != nil || uuid.Validate(merchant) != nil {
		handleError(c, payments.ErrInvalid)
		return
	}
	var proof payments.KVoucherReviewVerification
	if !body(c, &proof) {
		return
	}
	proof.Reference, proof.Evidence = strings.TrimSpace(proof.Reference), strings.TrimSpace(proof.Evidence)
	outcome := "unpaid"
	if action == "confirm_kvoucher_refund" {
		outcome = "refunded"
	}
	ctx := c.Request.Context()
	raw, err := a.command(c, "kvoucher-review:"+operator+":"+merchant+":"+order+":"+action, proof, func(tx *gorm.DB) (any, error) {
		review, err := a.Payments.ResolveKVoucherReview(ctx, tx, actor, operator, merchant, order, outcome, proof)
		if err != nil {
			return nil, err
		}
		proof := review.Verification
		if review.ReceiptID != "" {
			if err = a.settleReportedKVoucherRefund(ctx, tx, actor, review, proof); err != nil {
				return nil, err
			}
		}
		evidence := proof.Reference + " | " + proof.Evidence
		err = a.closeReviewedKVoucherOrder(ctx, tx, actor, review.Order, commerce.PaymentClosureProof{
			VerifiedUnpaid: outcome == "unpaid", VerifiedFullyRefunded: outcome == "refunded", PaymentTerminal: outcome == "unpaid", EvidenceReference: evidence,
		})
		return commandResult(order, "recorded"), err
	})
	jsonResponse(c, raw, err)
}

func (a *Application) closeReviewedKVoucherOrder(ctx context.Context, tx *gorm.DB, actor string, original payments.Order, proof commerce.PaymentClosureProof) error {
	var otherPayment bool
	if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM payments_intents i JOIN payments_merchants m ON m.id=i.merchant_id
 WHERE i.operator_id=? AND i.order_id=? AND i.merchant_id<>? AND m.driver<>'manual' AND i.state NOT IN ('failed','closed'))
 OR EXISTS(SELECT 1 FROM payments_verified_facts WHERE operator_id=? AND order_id=? AND merchant_id<>? AND kind='receipt')`,
		original.OperatorID, original.ID, original.MerchantID, original.OperatorID, original.ID, original.MerchantID).Scan(&otherPayment).Error; err != nil || otherPayment {
		return err
	}
	// A different selected method can still proceed on the original order.
	var retail commerce.Order
	q := tx.Table("commerce_orders o").Select("o.id,o.customer_id,o.status").
		Joins("JOIN portal_order_checkout c ON c.order_id=o.id AND c.merchant_id=?", original.MerchantID).
		Where("o.id=? AND o.operator_id=? AND o.status='pending'", original.ID, original.OperatorID).Limit(1).Find(&retail)
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected > 0 {
		if proof.VerifiedUnpaid {
			var claimed bool
			if err := tx.Table("commerce_orders o").Select(customerOrderReceiptClaims).Where("o.id=?", original.ID).Scan(&claimed).Error; err != nil {
				return err
			}
			if claimed {
				return commerce.ErrPaymentUnknown
			}
		}
		_, err := a.Commerce.CloseOrder(ctx, tx, retail.CustomerID, original.ID, proof)
		return err
	}
	var supply cooperation.PurchaseOrder
	q = tx.Table("cooperation_purchase_orders o").Select("o.id").
		Joins("JOIN portal_procurement_checkouts c ON c.order_id=o.id AND c.merchant_id=?", original.MerchantID).
		Where("o.id=? AND o.supplier_id=? AND o.status='awaiting_payment' AND o.allocated_money=0", original.ID, original.OperatorID).Limit(1).Find(&supply)
	if q.Error != nil || q.RowsAffected == 0 {
		return q.Error
	}
	if proof.VerifiedUnpaid {
		claimed, err := procurementReceiptClaimed(ctx, tx, original.ID)
		if err != nil {
			return err
		}
		if claimed {
			return commerce.ErrPaymentUnknown
		}
	}
	return a.Cooperation.ClosePurchaseAfterPaymentReview(ctx, tx, actor, original.OperatorID, original.ID, proof)
}

func (a *Application) settleReportedKVoucherRefund(ctx context.Context, tx *gorm.DB, actor string, review payments.KVoucherReview, proof payments.KVoucherReviewVerification) error {
	operator, orderID := review.Order.OperatorID, review.Order.ID
	receipt, err := a.Commerce.GetReceipt(ctx, tx, operator, review.ReceiptID)
	if err != nil {
		return err
	}
	service := *a.Remediation
	service.DB = tx
	key := "kvoucher-refund:" + review.Order.MerchantID + ":" + orderID
	var leg remediation.RefundLeg
	q := tx.Where("operator_id=? AND source_operator_id=? AND receipt_id=? AND amount_money=? AND state<>'cancelled'",
		operator, operator, receipt.ID, receipt.GrossMoney).Limit(1).Find(&leg)
	if q.Error != nil {
		return q.Error
	}
	var refund remediation.Case
	if q.RowsAffected > 0 {
		if leg.State == "completed" && leg.ExecutionReference == proof.Reference {
			return nil
		}
		refund, err = service.GetCase(ctx, tx, operator, leg.CaseID)
	} else {
		refund, err = a.kvoucherRefundCase(ctx, tx, &service, actor, orderID, key, proof, receipt)
	}
	if err != nil || refund.ID == "" {
		return err
	}
	if refund.State == "pending_review" {
		if _, err = service.ReviewRefund(ctx, actor, operator, refund.ID, "approve", proof.Evidence); err != nil {
			return err
		}
	}
	if leg.ID == "" {
		if err = tx.Where("case_id=? AND receipt_id=? AND source_operator_id=?", refund.ID, receipt.ID, operator).Take(&leg).Error; err != nil {
			return err
		}
	}
	_, err = service.RecordKVoucherRefund(ctx, tx, actor, operator, leg.ID, remediation.ExecutionProof{
		BusinessKey: key, Reference: proof.Reference, Evidence: proof.Evidence, ActualMoney: receipt.GrossMoney,
		Currency: proof.Money.Currency, Amount: proof.Money.Amount.String(), OccurredAt: proof.OccurredAt, FeeStatus: "pending",
	})
	if errors.Is(err, remediation.ErrPaymentMismatch) {
		return nil // The verified external amount and its discrepancy are durable.
	}
	return err
}

func (a *Application) kvoucherRefundCase(ctx context.Context, tx *gorm.DB, service *remediation.Service, actor, orderID, key string, proof payments.KVoucherReviewVerification, receipt commerce.Receipt) (remediation.Case, error) {
	operator := receipt.OperatorID
	if receipt.AllocatedMoney.IsZero() {
		return service.RequestUnallocatedRefund(ctx, actor, operator, receipt.ID, key, "transaction_error", proof.Evidence, receipt.GrossMoney)
	}
	var retail commerce.Order
	q := tx.Table("commerce_orders").Where("id=? AND (operator_id=? OR original_operator_id=?)", orderID, operator, operator).Limit(1).Find(&retail)
	if q.Error != nil {
		return remediation.Case{}, q.Error
	}
	if q.RowsAffected > 0 && retail.OperatorID == operator && retail.Status != "completed" {
		return service.RequestKVoucherOrderRefund(ctx, remediation.PackageExceptionInput{
			ActorStaffID: actor, OperatorID: operator, CustomerID: retail.CustomerID, OrderID: orderID,
			BusinessKey: key, Reason: "transaction_error", Evidence: proof.Evidence,
		})
	}
	if q.RowsAffected == 0 {
		var supply cooperation.PurchaseOrder
		q = tx.Where("id=? AND supplier_id=?", orderID, operator).Limit(1).Find(&supply)
		if q.Error != nil {
			return remediation.Case{}, q.Error
		}
		if q.RowsAffected > 0 && supply.Status != "completed" {
			return service.RequestProcurementNonDelivery(ctx, remediation.ProcurementNonDeliveryInput{
				ActorStaffID: actor, SupplierID: operator, OrderID: orderID, BusinessKey: key,
				Reason: "transaction_error", Evidence: proof.Evidence,
			})
		}
	}
	// Delivered orders keep their grants. Finance classifies any already
	// returned payment against the original receipt in the dispute workspace.
	_, err := service.RecordChargeback(ctx, remediation.ChargebackInput{ActorID: actor, OperatorID: operator,
		ReceiptID: receipt.ID, Provider: receipt.Provider, ProviderCaseID: proof.Reference,
		AmountMoney: receipt.GrossMoney, Reason: "KVoucher refund", Evidence: proof.Evidence})
	return remediation.Case{}, err
}
