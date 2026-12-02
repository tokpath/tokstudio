package cooperation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type PurchaseQuote struct {
	Name                 string             `json:"name"`
	TermsSummary         string             `json:"terms_summary"`
	ContractAttachmentID string             `json:"contract_attachment_id,omitempty"`
	Version              int64              `json:"version"`
	ExitPolicy           string             `json:"exit_policy,omitempty" gorm:"-"`
	ID                   string             `json:"id"`
	SupplierID           string             `json:"supplier_id"`
	BuyerID              string             `json:"buyer_id"`
	GiftTiers            []PurchaseGiftTier `json:"gift_tiers" gorm:"serializer:json;type:jsonb"`
	LegacyPricing        json.RawMessage    `json:"legacy_pricing,omitempty" gorm:"type:jsonb"`
	ExitTerms            json.RawMessage    `json:"exit_terms" gorm:"type:jsonb"`
	TermsReference       string             `json:"terms_reference"`
	ValidUntil           *time.Time         `json:"valid_until"`
	Enabled              bool               `json:"enabled"`
	CreatedBy            string             `json:"created_by"`
	CreatedAt            time.Time          `json:"created_at"`
}

func (PurchaseQuote) TableName() string { return "cooperation_purchase_quotes" }

type PurchaseOrder struct {
	MonetarySnapshot     ledger.MonetarySnapshot `json:"monetary_snapshot" gorm:"serializer:json;type:jsonb"`
	Name                 string                  `json:"name"`
	TermsSummary         string                  `json:"terms_summary"`
	ContractAttachmentID string                  `json:"contract_attachment_id,omitempty"`
	PricingSnapshot      json.RawMessage         `json:"pricing_snapshot" gorm:"type:jsonb"`
	QuoteVersion         int64                   `json:"quote_version"`
	ID                   string                  `json:"id"`
	SupplierID           string                  `json:"supplier_id"`
	BuyerID              string                  `json:"buyer_id"`
	QuoteID              string                  `json:"quote_id"`
	BusinessKey          string                  `json:"business_key"`
	Fingerprint          string                  `json:"-"`
	DueMoney             ledger.Decimal          `json:"due_money"`
	AllocatedMoney       ledger.Decimal          `json:"allocated_money"`
	PaidATG              ledger.Decimal          `json:"paid_atg"`
	GiftATG              ledger.Decimal          `json:"gift_atg"`
	ExitTerms            json.RawMessage         `json:"exit_terms" gorm:"type:jsonb"`
	TermsReference       string                  `json:"terms_reference"`
	Status               string                  `json:"status"`
	ExpiresAt            time.Time               `json:"expires_at"`
	HoldExpiresAt        time.Time               `json:"hold_expires_at" gorm:"->"`
	ClosedAt             *time.Time              `json:"closed_at,omitempty"`
	ClosureReason        string                  `json:"closure_reason,omitempty"`
	ClosureEvidence      string                  `json:"closure_evidence,omitempty"`
	CreatedAt            time.Time               `json:"created_at"`
	CompletedAt          *time.Time              `json:"completed_at"`
}

func (PurchaseOrder) TableName() string { return "cooperation_purchase_orders" }

// PaymentDeadline caps payment on the original order, including during an upgrade.
func (o PurchaseOrder) PaymentDeadline() time.Time {
	deadline := o.CreatedAt.Add(commerce.UnpaidPaymentWindow)
	if o.ExpiresAt.Before(deadline) {
		return o.ExpiresAt
	}
	return deadline
}

type PurchaseAllocation struct {
	ID, OrderID, ReceiptReservationID, ReceiptID, BusinessKey, Fingerprint string
	AmountMoney                                                            ledger.Decimal
	CreatedAt                                                              time.Time
}

func (PurchaseAllocation) TableName() string { return "cooperation_purchase_allocations" }

func (s *Service) PublishPurchaseQuote(ctx context.Context, tx *gorm.DB, actor string, in PurchaseQuote) (PurchaseQuote, error) {
	var out PurchaseQuote
	policy, err := quoteExitPolicy(in.ExitPolicy, in.ExitTerms)
	if err != nil {
		return out, err
	}
	if ValidatePurchaseTiers(in.GiftTiers) != nil || len(in.LegacyPricing) > 0 || len(in.Name) > 200 || len(in.TermsSummary) > 10000 {
		return out, ledger.ErrAmount
	}
	e := s.within(ctx, tx, func(t *gorm.DB) error {
		agreement, e := s.Organization.GetSupplyAgreement(ctx, t, in.BuyerID)
		if e != nil {
			return e
		}
		if agreement.SupplierID != in.SupplierID {
			return organization.ErrInvalidRelationship
		}
		if e = s.Organization.RequirePermission(ctx, t, actor, in.SupplierID, "cooperation.manage"); e != nil {
			return e
		}
		now, e := businessTime(ctx, t)
		if e != nil {
			return e
		}
		if in.ValidUntil != nil && !in.ValidUntil.After(now) {
			return ErrConflict
		}
		in.ContractAttachmentID = strings.TrimSpace(in.ContractAttachmentID)
		if e = s.Organization.RequireSupplyContract(ctx, t, in.SupplierID, in.ContractAttachmentID); e != nil {
			return e
		}
		if e = t.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", "quote-version:"+in.SupplierID+":"+in.BuyerID).Error; e != nil {
			return e
		}
		if e = t.Model(&PurchaseQuote{}).Where("supplier_id=? AND buyer_id=?", in.SupplierID, in.BuyerID).Select("COALESCE(MAX(version),0)+1").Scan(&in.Version).Error; e != nil {
			return e
		}
		in.ID = uuid.NewString()
		in.Name, in.TermsSummary = strings.TrimSpace(in.Name), strings.TrimSpace(in.TermsSummary)
		if in.Name == "" {
			in.Name = "阶梯赠送供货报价"
		}
		in.TermsReference = fmt.Sprintf("procurement-quote:%s:v%d", in.ID, in.Version)
		in.ExitTerms, _ = json.Marshal(ProcurementExitTerms{Version: 1, VoluntaryRefund: false, Method: policy, TermsReference: fmt.Sprintf("procurement-exit:%s:v%d", in.ID, in.Version)})
		in.ExitPolicy = policy
		in.CreatedBy = actor
		in.CreatedAt = now
		out = in
		return t.Create(&out).Error
	})
	return out, e
}
func (s *Service) SetQuoteEnabled(ctx context.Context, tx *gorm.DB, actor, id string, enabled bool) error {
	return s.within(ctx, tx, func(t *gorm.DB) error {
		var q PurchaseQuote
		if e := t.First(&q, "id=?", id).Error; e != nil {
			return e
		}
		if e := s.Organization.RequirePermission(ctx, t, actor, q.SupplierID, "cooperation.manage"); e != nil {
			return e
		}
		if enabled && ValidatePurchaseTiers(q.GiftTiers) != nil {
			return ErrConflict
		}
		return t.Model(&PurchaseQuote{}).Where("id=?", id).Update("enabled", enabled).Error
	})
}
func (s *Service) CreatePurchaseOrder(ctx context.Context, tx *gorm.DB, actor, buyer, quoteID, key string, amount ledger.Decimal) (PurchaseOrder, error) {
	return s.createPurchaseOrder(ctx, tx, actor, buyer, quoteID, key, amount, false)
}
func (s *Service) createPurchaseOrder(ctx context.Context, tx *gorm.DB, actor, buyer, quoteID, key string, amount ledger.Decimal, supplierOrder bool) (PurchaseOrder, error) {
	var out PurchaseOrder
	if key == "" || !amount.Valid() || amount.Sign() <= 0 {
		return out, ErrConflict
	}
	e := s.within(ctx, tx, func(t *gorm.DB) error {
		if !supplierOrder {
			if e := s.Organization.RequirePermission(ctx, t, actor, buyer, "cooperation.manage"); e != nil {
				return e
			}
		}
		fp := hash([]string{buyer, quoteID, key, amount.String()})
		if e := t.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", "purchase:"+buyer+":"+key).Error; e != nil {
			return e
		}
		e := t.First(&out, "buyer_id=? AND business_key=?", buyer, key).Error
		if e == nil {
			if out.Fingerprint != fp {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		if e = s.Organization.LockOperatorResponsibility(ctx, t, buyer); e != nil {
			return e
		}
		if e = s.Organization.RequireNoTakeover(ctx, t, buyer); e != nil {
			return e
		}
		var q PurchaseQuote
		if e = t.First(&q, "id=? AND buyer_id=?", quoteID, buyer).Error; e != nil {
			return e
		}
		now, e := businessTime(ctx, t)
		if e != nil {
			return e
		}
		if !q.Enabled || (q.ValidUntil != nil && !now.Before(*q.ValidUntil)) {
			return ErrConflict
		}
		agreement, e := s.Organization.GetSupplyAgreement(ctx, t, buyer)
		if e != nil {
			return e
		}
		if agreement.Status != "active" || agreement.SupplierID != q.SupplierID {
			return organization.ErrBusinessClosed
		}
		snapshot, rates, e := s.coverage(ctx, t, q.SupplierID, now)
		if e != nil {
			return e
		}
		if e = s.Lock(ctx, t, buyer); e != nil {
			return e
		}
		base, e := ledger.RequireMonetary(ctx, t)
		if e != nil {
			return e
		}
		pricing, e := CalculatePurchase(q.GiftTiers, amount, base.Snapshot())
		if e != nil {
			return e
		}
		pricingSnapshot, _ := json.Marshal(pricing)
		qty := pricing.PaidATG.Add(pricing.GiftATG)
		if snapshot.HasUpstream {
			needed, e := conservative(qty, rates.Children[buyer])
			if e != nil {
				return e
			}
			if needed.Cmp(snapshot.Space) > 0 {
				return ErrCoverage
			}
		}
		out = PurchaseOrder{MonetarySnapshot: base.Snapshot(), Name: q.Name, TermsSummary: q.TermsSummary, ContractAttachmentID: q.ContractAttachmentID, QuoteVersion: q.Version, ID: uuid.NewString(), SupplierID: q.SupplierID, BuyerID: buyer, QuoteID: q.ID, BusinessKey: key, Fingerprint: fp, DueMoney: amount, PaidATG: pricing.PaidATG, GiftATG: pricing.GiftATG, PricingSnapshot: pricingSnapshot, ExitTerms: q.ExitTerms, TermsReference: q.TermsReference, Status: "awaiting_payment", ExpiresAt: now.Add(commerce.UnpaidPaymentWindow), HoldExpiresAt: now.Add(commerce.OrderReservationWindow), CreatedAt: now}
		if e = t.Create(&out).Error; e != nil {
			return e
		}
		commitment := SalesCommitment{ID: uuid.NewString(), OperatorID: q.SupplierID, BuyerID: &out.BuyerID, OrderID: out.ID, ATG: qty, Status: "active", CatalogVersion: snapshot.CatalogVersion, CreatedAt: now, UpdatedAt: now}
		return t.Create(&commitment).Error
	})
	return out, e
}

// FundPurchase is called only after the collector has authenticated the receipt.
// The shared commerce receipt allocation prevents reuse in a retail order.
func (s *Service) FundPurchase(ctx context.Context, tx *gorm.DB, collector *commerce.Service, actor, orderID, receiptID, key string, amount ledger.Decimal) (PurchaseOrder, error) {
	return s.fundPurchase(ctx, tx, collector, actor, orderID, receiptID, key, amount, false)
}

// ApplyVerifiedPurchaseReceipt is a trusted adapter workflow. The collector's
// original verified receipt and timing/allocation checks remain mandatory.
func (s *Service) ApplyVerifiedPurchaseReceipt(ctx context.Context, tx *gorm.DB, collector *commerce.Service, orderID, receiptID, key string, amount ledger.Decimal) (PurchaseOrder, error) {
	return s.fundPurchase(ctx, tx, collector, "system:procurement-collection", orderID, receiptID, key, amount, true)
}
func (s *Service) fundPurchase(ctx context.Context, tx *gorm.DB, collector *commerce.Service, actor, orderID, receiptID, key string, amount ledger.Decimal, trusted bool) (PurchaseOrder, error) {
	var out PurchaseOrder
	if collector == nil || amount.Sign() <= 0 || key == "" {
		return out, ledger.ErrAmount
	}
	e := s.within(ctx, tx, func(t *gorm.DB) error {
		if e := payments.LockOrderPayment(t, orderID); e != nil {
			return e
		}
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&out, "id=?", orderID).Error; e != nil {
			return e
		}
		if !trusted {
			if e := s.Organization.RequirePermission(ctx, t, actor, out.SupplierID, "payments.manage"); e != nil {
				return e
			}
		}
		fp := hash([]string{orderID, receiptID, key, amount.String()})
		var previous PurchaseAllocation
		e := t.First(&previous, "order_id=? AND business_key=?", orderID, key).Error
		if e == nil {
			if previous.Fingerprint != fp {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		// A callback retry with a different event key still refers to the same payment.
		var existing PurchaseAllocation
		found := t.Where("order_id=? AND receipt_id=?", orderID, receiptID).Limit(1).Find(&existing)
		if found.Error != nil {
			return found.Error
		}
		if found.RowsAffected > 0 && existing.AmountMoney.Cmp(amount) == 0 && out.AllocatedMoney.Cmp(out.DueMoney) == 0 {
			return nil
		}
		if out.Status == "closed" {
			return commerce.ErrReservationExpired
		}
		if out.Status != "awaiting_payment" || !out.AllocatedMoney.IsZero() || amount.Cmp(out.DueMoney) != 0 {
			return commerce.ErrWholePayment
		}
		receipt, e := collector.GetReceipt(ctx, t, out.SupplierID, receiptID)
		if e != nil {
			return e
		}
		if receipt.VerifiedOrderID != nil && *receipt.VerifiedOrderID != out.ID {
			return commerce.ErrReceiptRestricted
		}
		var readyAt time.Time
		if receipt.VerifiedOrderID != nil && receipt.AllocationReadyAt != nil {
			readyAt = *receipt.AllocationReadyAt
		} else {
			readyAt, e = businessTime(ctx, t)
			if e != nil {
				return e
			}
		}
		if readyAt.IsZero() || !readyAt.Before(out.HoldExpiresAt) {
			return commerce.ErrReservationExpired
		}
		reservation, e := collector.ReserveReceiptFunds(ctx, t, commerce.ReceiptFundsInput{OperatorID: out.SupplierID, ReceiptID: receiptID, DestinationID: out.ID, BusinessKey: "wholesale:" + out.ID + ":" + key, ActorID: actor, AmountMoney: amount, Deadline: out.PaymentDeadline()})
		if e != nil {
			return e
		}
		out.AllocatedMoney = amount
		out.Status = "paid"
		if e = t.Save(&out).Error; e != nil {
			return e
		}
		now, e := businessTime(ctx, t)
		if e != nil {
			return e
		}
		allocation := PurchaseAllocation{ID: uuid.NewString(), OrderID: out.ID, ReceiptReservationID: reservation.ID, ReceiptID: receiptID, BusinessKey: key, Fingerprint: fp, AmountMoney: amount, CreatedAt: now}
		return t.Create(&allocation).Error
	})
	return out, e
}
func (s *Service) FulfillPurchase(ctx context.Context, tx *gorm.DB, orderID, actor string) (ProcurementLot, error) {
	var lot ProcurementLot
	e := s.within(ctx, tx, func(t *gorm.DB) error {
		var o PurchaseOrder
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&o, "id=?", orderID).Error; e != nil {
			return e
		}
		if o.Status == "completed" {
			return t.First(&lot, "order_id=?", o.ID).Error
		}
		if o.Status != "paid" || o.AllocatedMoney.Cmp(o.DueMoney) != 0 {
			return commerce.ErrNotPaid
		}
		if e := s.Lock(ctx, t, o.BuyerID); e != nil {
			return e
		}
		funds, e := s.Ledger.EnsureAccount(ctx, t, ledger.Account{OperatorID: o.SupplierID, OwnerID: o.ID, Purpose: "order:funds", Unit: "MONEY"})
		if e != nil {
			return e
		}
		sales, e := s.Ledger.EnsureAccount(ctx, t, ledger.Account{OperatorID: o.SupplierID, OwnerID: o.SupplierID, Purpose: "control:wholesale_sales", Unit: "MONEY", AllowNegative: true})
		if e != nil {
			return e
		}
		_, e = s.Ledger.Post(ctx, t, ledger.Posting{OperatorID: o.SupplierID, BusinessKey: "wholesale:" + o.ID, Kind: "wholesale_sale", SourceID: o.ID, ActorID: actor, Reason: "verified fully prepaid procurement delivery", Lines: []ledger.Line{{AccountID: funds.ID, Amount: o.DueMoney.Neg()}, {AccountID: sales.ID, Amount: o.DueMoney}}})
		if e != nil {
			return e
		}
		now, e := businessTime(ctx, t)
		if e != nil {
			return e
		}
		lot, e = s.deliverPurchase(ctx, t, PurchaseInput{BuyerID: o.BuyerID, SupplierID: o.SupplierID, OrderID: o.ID, ReceiptReference: "purchase-order:" + o.ID, ActorID: actor, PaidMoney: o.DueMoney, PaidATG: o.PaidATG, GiftATG: o.GiftATG, ExitTerms: o.ExitTerms, At: now}, false)
		if e != nil {
			return e
		}
		if e = t.Model(&SalesCommitment{}).Where("order_id=?", o.ID).Updates(map[string]any{"status": "fulfilled", "updated_at": now}).Error; e != nil {
			return e
		}
		return t.Model(&PurchaseOrder{}).Where("id=?", o.ID).Updates(map[string]any{"status": "completed", "completed_at": now}).Error
	})
	return lot, e
}
func (s *Service) ClosePurchase(ctx context.Context, tx *gorm.DB, actor, id string, proof commerce.PaymentClosureProof) error {
	return s.closePurchase(ctx, tx, id, "cancelled_unpaid", proof, func(t *gorm.DB, order PurchaseOrder) error {
		if e := s.Organization.RequirePermission(ctx, t, actor, order.BuyerID, "cooperation.manage"); e != nil {
			if supplierErr := s.Organization.RequirePermission(ctx, t, actor, order.SupplierID, "cooperation.manage"); supplierErr != nil {
				return e
			}
		}
		return nil
	})
}

// ClosePurchaseAfterPaymentReview lets the original collector act on verified
// payment evidence without granting it general procurement authority.
func (s *Service) ClosePurchaseAfterPaymentReview(ctx context.Context, tx *gorm.DB, actor, supplier, id string, proof commerce.PaymentClosureProof) error {
	reason := "payment_review"
	if proof.PaymentTerminal {
		reason = "provider_closed"
	}
	return s.closePurchase(ctx, tx, id, reason, proof, func(t *gorm.DB, order PurchaseOrder) error {
		if order.SupplierID != supplier {
			return organization.ErrForbidden
		}
		return s.Organization.RequirePermission(ctx, t, actor, supplier, "payments.manage")
	})
}

// ClosePurchaseForPaymentWindow is called under the same order-payment lock
// used to check for recorded receipts and any competing attempts.
func (s *Service) ClosePurchaseForPaymentWindow(ctx context.Context, tx *gorm.DB, supplier, id string, proof commerce.PaymentClosureProof) error {
	expired := proof.ReservationExpired && !proof.VerifiedUnpaid && !proof.PaymentTerminal
	ended := proof.VerifiedUnpaid && proof.PaymentTerminal && !proof.ReservationExpired
	if tx == nil || (!expired && !ended) || proof.VerifiedFullyRefunded {
		return commerce.ErrPaymentUnknown
	}
	reason := "provider_closed"
	if proof.ReservationExpired {
		reason = "reservation_expired"
	}
	return s.closePurchase(ctx, tx, id, reason, proof, func(t *gorm.DB, order PurchaseOrder) error {
		if order.SupplierID != supplier {
			return organization.ErrForbidden
		}
		return nil
	})
}

func (s *Service) closePurchase(ctx context.Context, tx *gorm.DB, id, reason string, proof commerce.PaymentClosureProof, authorize func(*gorm.DB, PurchaseOrder) error) error {
	if (!proof.VerifiedUnpaid && !proof.VerifiedFullyRefunded && !proof.ReservationExpired) || strings.TrimSpace(proof.EvidenceReference) == "" {
		return commerce.ErrPaymentUnknown
	}
	return s.within(ctx, tx, func(t *gorm.DB) error {
		if e := payments.LockOrderPayment(t, id); e != nil {
			return e
		}
		var o PurchaseOrder
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&o, "id=?", id).Error; e != nil {
			return e
		}
		if e := authorize(t, o); e != nil {
			return e
		}
		if o.Status == "closed" {
			return nil
		}
		if o.Status != "awaiting_payment" || o.AllocatedMoney.Sign() > 0 {
			return commerce.ErrOrderState
		}
		now, e := businessTime(ctx, t)
		if e != nil {
			return e
		}
		if proof.ReservationExpired && (reason != "reservation_expired" || now.Before(o.HoldExpiresAt)) {
			return commerce.ErrPaymentUnknown
		}
		if e := s.Lock(ctx, t, o.BuyerID); e != nil {
			return e
		}
		if e := t.Model(&PurchaseOrder{}).Where("id=?", id).Updates(map[string]any{"status": "closed", "closed_at": now, "closure_reason": reason, "closure_evidence": proof.EvidenceReference}).Error; e != nil {
			return e
		}
		return t.Model(&SalesCommitment{}).Where("order_id=? AND status='active'", id).Updates(map[string]any{"status": "released", "updated_at": now}).Error
	})
}

// quoteExitPolicy translates the business choice into the sole accepted rule.
// Schema versions and references are generated by the service, never by a form.
func quoteExitPolicy(policy string, raw json.RawMessage) (string, error) {
	policy = strings.TrimSpace(policy)
	if policy != "" && policy != "non_refundable" {
		return "", ErrExitTerms
	}
	if len(raw) > 0 && string(raw) != "null" {
		var terms ProcurementExitTerms
		if json.Unmarshal(raw, &terms) != nil || (terms.Version != 0 && terms.Version != 1) || terms.VoluntaryRefund || terms.Method != "non_refundable" {
			return "", ErrExitTerms
		}
	}
	return "non_refundable", nil
}

func ProcurementExitPolicySummary(_ string) string {
	return "剩余采购余额不退。停止经营时自行承担经营责任；渠道客户由所属品牌承接。"
}

func ProcurementExitTermsSummary(raw json.RawMessage) string {
	t, err := ParseProcurementExitTerms(raw)
	if err != nil {
		return "原成交退出规则待核实"
	}
	policy := "non_refundable"
	if t.VoluntaryRefund {
		policy = t.Method
	}
	return ProcurementExitPolicySummary(policy)
}

// PurchaseFromReceipt turns one verified, unallocated offline payment into one
// purchase order. Creation, allocation and inventory delivery commit together.
func (s *Service) PurchaseFromReceipt(ctx context.Context, tx *gorm.DB, collector *commerce.Service, actor, supplier, quoteID, receiptID, key string) (PurchaseOrder, error) {
	var out PurchaseOrder
	if collector == nil {
		return out, ErrConflict
	}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if e := s.Organization.RequirePermission(ctx, t, actor, supplier, "cooperation.manage"); e != nil {
			return e
		}
		if e := s.Organization.RequirePermission(ctx, t, actor, supplier, "payments.manage"); e != nil {
			return e
		}
		q, e := s.GetPurchaseQuote(ctx, t, actor, supplier, quoteID)
		if e != nil {
			return e
		}
		if q.SupplierID != supplier {
			return organization.ErrForbidden
		}
		receipt, e := collector.GetReceipt(ctx, t, supplier, receiptID)
		if e != nil {
			return e
		}
		if receipt.VerifiedOrderID != nil {
			return commerce.ErrReceiptRestricted
		}
		// Receipt identity is part of the command, so a changed receipt cannot replay
		// an earlier purchase even if it has the same amount.
		out, e = s.createPurchaseOrder(ctx, t, actor, q.BuyerID, q.ID, "receipt:"+receiptID, receipt.GrossMoney.Sub(receipt.PaymentFeeMoney), true)
		if e != nil {
			return e
		}
		out, e = s.FundPurchase(ctx, t, collector, actor, out.ID, receiptID, key, receipt.GrossMoney.Sub(receipt.PaymentFeeMoney))
		if e != nil {
			return e
		}
		_, e = s.FulfillPurchase(ctx, t, out.ID, actor)
		if e != nil {
			return e
		}
		return t.First(&out, "id=?", out.ID).Error
	})
	return out, err
}

// MarkUndeliveredPurchaseRefund holds a paid purchase that has not received ATG
// so delivery cannot start while the refund is open.
func (s *Service) MarkUndeliveredPurchaseRefund(ctx context.Context, tx *gorm.DB, supplier, orderID string) (PurchaseOrder, PurchaseAllocation, error) {
	var out PurchaseOrder
	var allocation PurchaseAllocation
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		o, a, e := s.lockUndeliveredPurchase(t, supplier, orderID)
		if e != nil {
			return e
		}
		if o.Status == "paid" {
			o.Status = "exception"
			if e = t.Save(&o).Error; e != nil {
				return e
			}
		}
		out, allocation = o, a
		return nil
	})
	return out, allocation, err
}

// ClearUndeliveredPurchaseRefund lets a cancelled request be delivered again.
func (s *Service) ClearUndeliveredPurchaseRefund(ctx context.Context, tx *gorm.DB, supplier, orderID string) error {
	return s.within(ctx, tx, func(t *gorm.DB) error {
		o, _, e := s.lockUndeliveredPurchase(t, supplier, orderID)
		if e != nil {
			return e
		}
		if o.Status != "exception" {
			return nil
		}
		o.Status = "paid"
		return t.Save(&o).Error
	})
}

// CloseUndeliveredPurchase frees the reserved supply after the receipt funds
// have been moved to the refund payout.
func (s *Service) CloseUndeliveredPurchase(ctx context.Context, tx *gorm.DB, supplier, orderID string) error {
	return s.within(ctx, tx, func(t *gorm.DB) error {
		o, _, e := s.lockUndeliveredPurchase(t, supplier, orderID)
		if e != nil {
			return e
		}
		if o.Status != "exception" {
			return commerce.ErrOrderState
		}
		if e = s.Lock(ctx, t, o.BuyerID); e != nil {
			return e
		}
		released := t.Model(&SalesCommitment{}).Where("order_id=? AND status='active'", o.ID).Update("status", "released")
		if released.Error != nil {
			return released.Error
		}
		if released.RowsAffected != 1 {
			return commerce.ErrOrderState
		}
		o.Status = "closed"
		now, e := businessTime(ctx, t)
		if e != nil {
			return e
		}
		o.ClosedAt = &now
		o.ClosureReason = "refunded"
		return t.Save(&o).Error
	})
}

func (s *Service) lockUndeliveredPurchase(tx *gorm.DB, supplier, orderID string) (PurchaseOrder, PurchaseAllocation, error) {
	var o PurchaseOrder
	if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&o, "id=? AND supplier_id=?", orderID, supplier).Error; e != nil {
		return o, PurchaseAllocation{}, e
	}
	if o.Status != "paid" && o.Status != "exception" || o.AllocatedMoney.Cmp(o.DueMoney) != 0 {
		return o, PurchaseAllocation{}, commerce.ErrOrderState
	}
	var lots int64
	if e := tx.Model(&ProcurementLot{}).Where("order_id=?", o.ID).Count(&lots).Error; e != nil {
		return o, PurchaseAllocation{}, e
	}
	if lots > 0 || o.Status == "completed" {
		return o, PurchaseAllocation{}, commerce.ErrOrderState
	}
	var a PurchaseAllocation
	if e := tx.Where("order_id=?", o.ID).Limit(1).Find(&a).Error; e != nil {
		return o, PurchaseAllocation{}, e
	}
	if a.ID == "" || a.AmountMoney.Cmp(o.DueMoney) != 0 {
		return o, PurchaseAllocation{}, commerce.ErrOrderState
	}
	return o, a, nil
}
