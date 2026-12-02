package payments

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (s *Service) processKVoucherTerminalHint(ctx context.Context, driver Driver, merchant Merchant, order Order, eventID string) error {
	k, ok := driver.(KVoucher)
	if !ok {
		return ErrUnsupported
	}
	current, err := k.readOrder(ctx, merchant, order.ProviderID)
	if err != nil {
		return err
	}
	if err = current.validateReference(order); err != nil {
		return err
	}
	terminal, ok := current.terminalOutcome().(kvoucherTerminalStatus)
	if !ok {
		return ErrNotFinal
	}
	if _, err = s.recordKVoucherTerminal(ctx, merchant, order, terminal); err != nil {
		return err
	}
	return s.finishPaymentInbox(ctx, merchant.ID, eventID)
}

func (s *Service) recordKVoucherTerminal(ctx context.Context, merchant Merchant, order Order, terminal kvoucherTerminalStatus) (bool, error) {
	var closed bool
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.lockReceiptAcceptance(ctx, tx, merchant.OperatorID, order.ID); err != nil {
			return err
		}
		result := tx.Exec(`UPDATE payments_intents
 SET provider_id=?, kvoucher_terminal_checked_at=CASE WHEN (kvoucher_terminal_status IS DISTINCT FROM ? AND kvoucher_terminal_status IS DISTINCT FROM 'refunded')
  THEN clock_timestamp() ELSE COALESCE(kvoucher_terminal_checked_at,clock_timestamp()) END,
 kvoucher_terminal_status=CASE WHEN kvoucher_terminal_status='refunded' THEN 'refunded' ELSE ? END,
 kvoucher_payment_observed=kvoucher_payment_observed OR ?
 WHERE merchant_id=? AND operator_id=? AND order_id=? AND (COALESCE(provider_id,'')='' OR provider_id=?)`,
			order.ProviderID, terminal.status, terminal.status, terminal.paymentObserved, merchant.ID, merchant.OperatorID, order.ID, order.ProviderID)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrConflict
		}
		if terminal.status == "refunded" || terminal.paymentObserved {
			return nil
		}
		hasClaim, err := hasReceiptClaim(ctx, tx, merchant.ID, order.ID)
		if err != nil || hasClaim {
			return err
		}
		closed, err = s.closeUnpaidPaymentTx(ctx, tx, merchant, order)
		return err
	})
	return closed, err
}

// A fresh successful provider lookup can disprove a terminal observation from
// before the first receipt. A reviewed outcome remains visible in its audit.
func clearDisprovedKVoucherTerminal(tx *gorm.DB, merchant Merchant, order Order) error {
	return tx.Exec(`UPDATE payments_intents i SET kvoucher_terminal_status=NULL,kvoucher_terminal_checked_at=NULL
 WHERE i.merchant_id=? AND i.operator_id=? AND i.order_id=? AND i.kvoucher_terminal_checked_at IS NOT NULL
 AND i.kvoucher_terminal_status<>'refunded'
 AND NOT EXISTS (SELECT 1 FROM payments_kvoucher_review_resolutions r WHERE r.merchant_id=i.merchant_id AND r.order_id=i.order_id)`,
		merchant.ID, merchant.OperatorID, order.ID).Error
}

type KVoucherReviewVerification struct {
	Reference  string    `json:"reference"`
	Evidence   string    `json:"evidence"`
	Money      Money     `json:"money"`
	OccurredAt time.Time `json:"occurred_at"`
}

type KVoucherReview struct {
	Order        Order
	ReceiptID    string
	Verification KVoucherReviewVerification
}

// ResolveKVoucherReview binds staff evidence to a terminal provider order. Its
// caller must finish the original order or receipt accounting in the same
// transaction. The external status alone never releases an order or books money.
func (s *Service) ResolveKVoucherReview(ctx context.Context, tx *gorm.DB, actor, operator, merchant, id, outcome string, proof KVoucherReviewVerification) (KVoucherReview, error) {
	var review KVoucherReview
	proof.Reference, proof.Evidence = strings.TrimSpace(proof.Reference), strings.TrimSpace(proof.Evidence)
	proof.OccurredAt = proof.OccurredAt.UTC()
	if tx == nil || s.Authorize == nil || proof.Reference == "" || len(proof.Reference) > 500 || proof.Evidence == "" || len(proof.Evidence) > 10000 {
		return review, ErrInvalid
	}
	tx = tx.WithContext(ctx)
	if err := s.Authorize.RequirePermission(ctx, tx, actor, operator, "payments.manage"); err != nil {
		return review, err
	}
	if outcome == "refunded" {
		if err := s.Authorize.RequirePermission(ctx, tx, actor, operator, "refunds.manage"); err != nil {
			return review, err
		}
	}
	if err := LockOrderPayment(tx, id); err != nil {
		return review, err
	}
	var row intentRow
	if err := tx.Table("payments_intents").Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("merchant_id=? AND operator_id=? AND order_id=? AND kvoucher_terminal_checked_at IS NOT NULL", merchant, operator, id).
		Take(&row).Error; err != nil {
		return review, err
	}
	if err := s.open(row.OrderCiphertext, &review.Order); err != nil {
		return review, err
	}
	if row.ProviderID == "" || review.Order.ID != id || review.Order.OperatorID != operator || review.Order.MerchantID != merchant || review.Order.PaymentDriver != "kvoucher" {
		return review, ErrConflict
	}
	review.Order.ProviderID = row.ProviderID
	var fact receiptFactRow
	q := tx.Table("payments_verified_facts").Where("kind='receipt' AND id=? AND merchant_id=? AND operator_id=? AND order_id=?",
		"kvoucher:"+merchant+":receipt:"+row.ProviderID, merchant, operator, id).Limit(1).Find(&fact)
	if q.Error != nil {
		return review, q.Error
	}
	review.ReceiptID = fact.ReceiptID
	switch outcome {
	case "unpaid":
		claimed, err := hasReceiptClaim(ctx, tx, merchant, id)
		if err != nil {
			return review, err
		}
		if claimed || row.KVoucherPaymentObserved || (row.KVoucherTerminalStatus != "expired" && row.KVoucherTerminalStatus != "rejected") {
			return review, ErrConflict
		}
	case "refunded":
		if row.KVoucherTerminalStatus != "refunded" || (q.RowsAffected != 0 && review.ReceiptID == "") {
			return review, ErrConflict
		}
		now, err := databaseTime(ctx, tx)
		if err != nil {
			return review, err
		}
		if _, err = proof.Money.Minor(2); err != nil || proof.Money.Currency != review.Order.Money.Currency ||
			proof.Money.Amount.Cmp(review.Order.Money.Amount) < 0 || proof.OccurredAt.Before(review.Order.AcceptedAt) || proof.OccurredAt.After(now.Add(5*time.Minute)) {
			return review, ErrInvalid
		}
	default:
		return review, ErrInvalid
	}
	verification, err := json.Marshal(proof)
	if err != nil {
		return review, err
	}
	// A confirmed return may have arrived before a delayed receipt. In that
	// case reuse the same evidence and attach the receipt when it becomes known.
	var stored []byte
	err = tx.Raw(`INSERT INTO payments_kvoucher_review_resolutions
 (merchant_id,order_id,operator_id,terminal_status,outcome,receipt_id,reference,verification,actor_id)
 VALUES(?,?,?,?,?,NULLIF(?,''),?,?::jsonb,?)
 ON CONFLICT(merchant_id,order_id,terminal_status) DO UPDATE SET receipt_id=EXCLUDED.receipt_id
 WHERE payments_kvoucher_review_resolutions.outcome='refunded' AND payments_kvoucher_review_resolutions.receipt_id IS NULL
 AND EXCLUDED.receipt_id IS NOT NULL AND payments_kvoucher_review_resolutions.reference=EXCLUDED.reference
 RETURNING verification`, merchant, id, operator, row.KVoucherTerminalStatus, outcome, review.ReceiptID, proof.Reference, string(verification), actor).
		Row().Scan(&stored)
	var databaseErr *pgconn.PgError
	if errors.Is(err, sql.ErrNoRows) || (errors.As(err, &databaseErr) && databaseErr.Code == "23505") {
		return review, ErrConflict
	}
	if err != nil {
		return review, err
	}
	if err = json.Unmarshal(stored, &review.Verification); err != nil {
		return review, err
	}
	if review.ReceiptID == "" {
		return review, tx.Table("payments_intents").Where("merchant_id=? AND order_id=? AND operator_id=?", merchant, id, operator).
			Updates(map[string]any{"state": "closed", "updated_at": gorm.Expr("clock_timestamp()")}).Error
	}
	return review, nil
}

const kvoucherRefundedReceipt = `FROM payments_verified_facts f JOIN payments_intents i
 ON i.merchant_id=f.merchant_id AND i.operator_id=f.operator_id AND i.order_id=f.order_id
 WHERE f.kind='receipt' AND COALESCE(f.receipt_id,'')<>'' AND
 (i.kvoucher_terminal_status='refunded' OR EXISTS(SELECT 1 FROM payments_kvoucher_review_resolutions r
  WHERE r.merchant_id=i.merchant_id AND r.order_id=i.order_id AND r.outcome='refunded'))`

// A reported refund freezes new disbursement and delivery against this source.
// Verification and recording of original receipts or refunds still proceed.
func KVoucherRefundedReceipt(ctx context.Context, tx *gorm.DB, operator, receipt string) (bool, error) {
	var found bool
	err := tx.WithContext(ctx).Raw("SELECT EXISTS(SELECT 1 "+kvoucherRefundedReceipt+" AND f.operator_id=? AND f.receipt_id=?)", operator, receipt).Scan(&found).Error
	return found, err
}

func KVoucherOrderRefundReview(ctx context.Context, tx *gorm.DB, operator, order string) (bool, error) {
	var found bool
	err := tx.WithContext(ctx).Raw("SELECT EXISTS(SELECT 1 "+kvoucherRefundedReceipt+` AND f.operator_id=? AND f.order_id=?
 AND (EXISTS(SELECT 1 FROM commerce_receipt_allocations a WHERE a.order_id=?::uuid
  AND a.receipt_id=CASE WHEN pg_input_is_valid(f.receipt_id,'uuid') THEN f.receipt_id::uuid END)
 OR EXISTS(SELECT 1 FROM cooperation_purchase_allocations a WHERE a.order_id=?::uuid
  AND a.receipt_id=CASE WHEN pg_input_is_valid(f.receipt_id,'uuid') THEN f.receipt_id::uuid END)))`,
		operator, order, order, order).Scan(&found).Error
	return found, err
}
