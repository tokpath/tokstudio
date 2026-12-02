package payments

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

var ErrAwaitingSettlement = errors.New("verified original-currency payment awaits confirmed settlement amount")

// ErrAwaitingValuation remains an internal compatibility name.
var ErrAwaitingValuation = ErrAwaitingSettlement

type ReceiptAcceptanceFence interface {
	LockReceiptAcceptance(context.Context, *gorm.DB, string, string) error
}

// LockOrderPayment serializes checkout changes and closure against receipt recording.
func LockOrderPayment(tx *gorm.DB, orderID string) error {
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", orderPaymentLockKey(orderID)).Error
}

// TryLockOrderPayment is for callers that already hold the business lock.
// A payment command may hold this lock while waiting for that business lock.
func TryLockOrderPayment(tx *gorm.DB, orderID string) (bool, error) {
	var locked bool
	err := tx.Raw("SELECT pg_try_advisory_xact_lock(hashtextextended(?,0))", orderPaymentLockKey(orderID)).Row().Scan(&locked)
	return locked, err
}

func orderPaymentLockKey(orderID string) string {
	if id, err := uuid.Parse(orderID); err == nil {
		orderID = id.String()
	}
	return "order-payment:" + orderID
}

func (s *Service) lockReceiptAcceptance(ctx context.Context, tx *gorm.DB, operator, orderID string) error {
	if e := LockOrderPayment(tx, orderID); e != nil {
		return e
	}
	fence, ok := s.Authorize.(interface {
		LockOperatorResponsibility(context.Context, *gorm.DB, string) error
	})
	if !ok {
		return ErrNotConfigured
	}
	if e := fence.LockOperatorResponsibility(ctx, tx, operator); e != nil {
		return e
	}
	if domain, ok := s.Sink.(ReceiptAcceptanceFence); ok {
		return domain.LockReceiptAcceptance(ctx, tx, operator, orderID)
	}
	return nil
}

type receiptFactRow struct {
	AllocationReadyAt                                                                         *time.Time
	ID, MerchantID, OperatorID, OrderID, Kind, Fingerprint, ReceiptID, State, ValuationReason string
	Fact, Valuation                                                                           []byte
	ValuationVersion                                                                          int64
	ObservedAt, FirstVerifiedAt                                                               time.Time
}
type ReceiptValuationView struct {
	FactID     string     `json:"fact_id"`
	MerchantID string     `json:"merchant_id"`
	OrderID    string     `json:"order_id"`
	Driver     string     `json:"driver"`
	Money      Money      `json:"money"`
	PaidAt     *time.Time `json:"paid_at,omitempty"`
	ObservedAt time.Time  `json:"observed_at"`
	State      string     `json:"state"`
	Reason     string     `json:"reason"`
}
type ReceiptValuationConfirmation struct {
	BusinessKey         string         `json:"business_key"`
	SettlementAmount    ledger.Decimal `json:"settlement_amount"`
	PaidAt              *time.Time     `json:"paid_at,omitempty"`
	PaymentTimeEvidence string         `json:"payment_time_evidence"`
	EvidenceReference   string         `json:"evidence_reference"`
}
type ReceiptValuationResult struct {
	FactID    string      `json:"fact_id"`
	ReceiptID string      `json:"receipt_id,omitempty"`
	State     string      `json:"state"`
	Version   int64       `json:"version"`
	Value     *MoneyValue `json:"value,omitempty"`
}

func receiptExecutionValue(o Order, f Fact) (MoneyValue, string) {
	settlement := o.Settlement()
	if f.ExecutionValue != nil {
		v := *f.ExecutionValue
		if v.Currency != settlement.Currency || v.Amount.Sign() <= 0 || !v.Amount.Valid() || (v.OriginalMoney.Currency != f.Money.Currency || v.OriginalMoney.Amount.Cmp(f.Money.Amount) != 0) || strings.TrimSpace(v.EvidenceReference) == "" || (v.Currency == f.Money.Currency && v.Amount.Cmp(f.Money.Amount) != 0) {
			return MoneyValue{}, "settlement_confirmation_invalid"
		}
		return v, ""
	}
	if q := o.PaymentQuote; q != nil {
		amountMatches := q.PayMoney.Amount.Cmp(f.Money.Amount) == 0 || (f.Driver != "manual" && f.Money.Amount.Cmp(q.PayMoney.Amount) > 0)
		if q.SettlementMoney.Currency != settlement.Currency || q.SettlementMoney.Amount.Cmp(settlement.Amount) != 0 || q.PayMoney.Currency != f.Money.Currency || !amountMatches {
			return MoneyValue{}, "quoted_payment_amount_mismatch"
		}
		if f.OccurredAt != nil && f.OccurredAt.After(q.ExpiresAt) {
			return MoneyValue{}, "payment_after_quote_expiry"
		}
		value, err := (Valuation{Currency: settlement.Currency, Amount: settlement.Amount, Source: "payment-quote:" + q.ID + "; source:" + q.Source}).Convert(f.Money, time.Time{})
		if err != nil {
			return MoneyValue{}, "settlement_confirmation_invalid"
		}
		return value, ""
	}
	if f.Money.Currency == settlement.Currency {
		if f.Driver != "manual" && o.Money.Amount.Sign() > 0 && f.Money.Amount.Cmp(o.Money.Amount) >= 0 {
			// Provider payer surcharges are not extra customer entitlement.
			// This value funds the order; actual net receipt is recorded separately.
			value := nativeValue(f.Money, "Verified payment for the submitted order")
			value.Amount, value.Valuation.Amount = settlement.Amount, settlement.Amount
			return value, ""
		}
		return nativeValue(f.Money, "Verified receipt in the order settlement currency"), ""
	}
	return MoneyValue{}, "settlement_amount_unconfirmed"
}

func (s *Service) recordReceiptValuation(ctx context.Context, tx *gorm.DB, m Merchant, o Order, f Fact, value MoneyValue, key, hash, timeEvidence, evidence, actor string) error {
	now, e := databaseTime(ctx, tx)
	if e != nil {
		return e
	}
	raw, _ := json.Marshal(value)
	v, _ := json.Marshal(value.Valuation)
	if e = tx.Table("payments_receipt_valuations").Create(map[string]any{"id": uuid.NewString(), "fact_id": f.ID, "operator_id": m.OperatorID, "version": 1, "business_key": key, "fingerprint": hash, "paid_at": f.OccurredAt, "payment_time_evidence": timeEvidence, "valuation": string(v), "value": string(raw), "evidence_reference": evidence, "verified_by": actor, "created_at": now}).Error; e != nil {
		return e
	}
	state := "verified"
	if value.Amount.Sign() <= 0 {
		state = "awaiting_settlement"
	}
	if e = tx.Table("payments_verified_facts").Where("id=?", f.ID).Updates(map[string]any{"valuation": string(raw), "valuation_version": 1, "valuation_reason": "", "state": state}).Error; e != nil {
		return e
	}
	return nil
}

// The verified money and valuation commit even if later receipt matching fails.
// Recovery retries this stored fact; it never asks the payer to pay again.
func (s *Service) attachReceiptDurably(ctx context.Context, tx *gorm.DB, m Merchant, o Order, f Fact, value MoneyValue) error {
	if err := recordReceiptReadiness(ctx, tx, o, &f, value); err != nil {
		return err
	}
	e := tx.Transaction(func(t *gorm.DB) error { return s.attachReceipt(ctx, t, m, o, f, value) })
	if e == nil {
		return nil
	}
	if update := tx.Table("payments_verified_facts").Where("id=?", f.ID).Update("state", "verified_pending_receipt").Error; update != nil {
		return update
	}
	if update := tx.Table("payments_intents").Where("merchant_id=? AND order_id=?", m.ID, o.ID).Update("state", "verified_pending_receipt").Error; update != nil {
		return update
	}
	return e
}

func recordReceiptReadiness(ctx context.Context, tx *gorm.DB, o Order, f *Fact, value MoneyValue) error {
	if f.Kind != "receipt" || f.AllocationReadyAt != nil || value.Amount.Cmp(o.Settlement().Amount) < 0 ||
		(o.FeeQuote != nil && value.Amount.Cmp(o.FeeQuote.TotalMoney) != 0) {
		return nil
	}
	timing := f.ObservedAt
	if f.OccurredAt != nil {
		timing = *f.OccurredAt
	}
	if timing.IsZero() || timing.After(o.ExpiresAt) {
		return nil
	}
	readyAt := f.FirstVerifiedAt
	if !f.initialVerification {
		var err error
		readyAt, err = databaseTime(ctx, tx)
		if err != nil {
			return err
		}
	}
	f.AllocationReadyAt = &readyAt
	return tx.Table("payments_verified_facts").Where("id=? AND allocation_ready_at IS NULL", f.ID).Update("allocation_ready_at", readyAt).Error
}

func (s *Service) PendingReceiptValuations(ctx context.Context, actor, operator, cursor string, limit int, filters ...string) ([]ReceiptValuationView, string, error) {
	out := []ReceiptValuationView{}
	if s.Authorize == nil {
		return out, "", ErrForbidden
	}
	if e := s.Authorize.RequirePermission(ctx, s.DB, actor, operator, "payments.manage"); e != nil {
		return out, "", e
	}
	if limit < 1 || limit > 200 {
		limit = 100
	}
	q := s.DB.WithContext(ctx).Table("payments_verified_facts").Where("operator_id=? AND kind='receipt' AND state='awaiting_settlement'", operator)
	if len(filters) > 0 && strings.TrimSpace(filters[0]) != "" {
		term := "%" + strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(strings.TrimSpace(filters[0])) + "%"
		q = q.Where("(id::text ILIKE ? OR order_id::text ILIKE ? OR merchant_id::text ILIKE ? OR fact::text ILIKE ? OR valuation_reason ILIKE ?)", term, term, term, term, term)
	}
	if len(filters) > 1 && strings.TrimSpace(filters[1]) != "" {
		q = q.Where("state=?", strings.TrimSpace(filters[1]))
	}

	if cursor != "" {
		id, e := base64.RawURLEncoding.DecodeString(cursor)
		if e != nil || len(id) == 0 {
			return out, "", ErrInvalid
		}
		q = q.Where("id>?", string(id))
	}
	var rows []receiptFactRow
	if e := q.Order("id").Limit(limit + 1).Find(&rows).Error; e != nil {
		return out, "", e
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = base64.RawURLEncoding.EncodeToString([]byte(rows[len(rows)-1].ID))
	}
	for _, row := range rows {
		var f Fact
		if json.Unmarshal(row.Fact, &f) != nil {
			return out, "", ErrInvalid
		}
		out = append(out, ReceiptValuationView{FactID: f.ID, MerchantID: row.MerchantID, OrderID: row.OrderID, Driver: f.Driver, Money: f.Money, PaidAt: f.OccurredAt, ObservedAt: f.ObservedAt, State: row.State, Reason: row.ValuationReason})
	}
	return out, next, nil
}

func (s *Service) ConfirmReceiptValuation(ctx context.Context, actor, operator, factID string, in ReceiptValuationConfirmation) (ReceiptValuationResult, error) {
	out := ReceiptValuationResult{FactID: factID}
	if s.Authorize == nil || in.BusinessKey == "" || len(in.BusinessKey) > 512 || strings.TrimSpace(in.EvidenceReference) == "" {
		return out, ErrInvalid
	}
	if in.PaidAt != nil {
		at := in.PaidAt.UTC()
		in.PaidAt = &at
	}
	hash := fingerprint(in)
	var pendingErr error
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := s.Authorize.RequirePermission(ctx, tx, actor, operator, "payments.manage"); e != nil {
			return e
		}
		var identity struct{ OrderID string }
		if e := tx.Table("payments_verified_facts").Where("id=? AND operator_id=? AND kind='receipt'", factID, operator).Select("order_id").Take(&identity).Error; e != nil {
			return e
		}
		if e := s.lockReceiptAcceptance(ctx, tx, operator, identity.OrderID); e != nil {
			return e
		}
		if e := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", factID).Error; e != nil {
			return e
		}
		var row receiptFactRow
		if e := tx.Table("payments_verified_facts").Where("id=? AND operator_id=? AND kind='receipt'", factID, operator).Take(&row).Error; e != nil {
			return e
		}
		var f Fact
		if json.Unmarshal(row.Fact, &f) != nil {
			return ErrInvalid
		}
		f.proof = true
		f.FirstVerifiedAt = row.FirstVerifiedAt
		f.AllocationReadyAt = row.AllocationReadyAt
		copy := *s
		copy.DB = tx
		m, e := copy.Merchant(ctx, operator, row.MerchantID)
		if e != nil {
			return e
		}
		o, e := copy.loadOrder(ctx, m, row.OrderID)
		if e != nil {
			return e
		}
		var old struct{ FactID, Fingerprint string }
		q := tx.Table("payments_receipt_valuations").Where("operator_id=? AND business_key=?", operator, in.BusinessKey).Limit(1).Find(&old)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected > 0 {
			if old.FactID != factID || old.Fingerprint != hash {
				return ErrConflict
			}
			var value MoneyValue
			if json.Unmarshal(row.Valuation, &value) != nil {
				return ErrInvalid
			}
			if row.ReceiptID == "" {
				pendingErr = s.attachReceiptDurably(ctx, tx, m, o, f, value)
			}
		} else {
			if row.ValuationVersion != 0 || row.ReceiptID != "" || row.State != "awaiting_settlement" {
				return ErrConflict
			}
			if in.PaidAt != nil {
				if in.PaidAt.IsZero() {
					return ErrInvalid
				}
				if f.OccurredAt != nil && !f.OccurredAt.Equal(*in.PaidAt) {
					return ErrConflict
				}
				if f.OccurredAt == nil {
					if strings.TrimSpace(in.PaymentTimeEvidence) == "" {
						return ErrInvalid
					}
					f.OccurredAt = in.PaidAt
					f.Evidence, _ = json.Marshal(map[string]any{"provider_evidence": json.RawMessage(f.Evidence), "payment_time_confirmation": map[string]any{"evidence_reference": in.PaymentTimeEvidence, "verified_by": "staff:" + actor, "paid_at": in.PaidAt}})
				}
			}
			now, e := databaseTime(ctx, tx)
			if e != nil {
				return e
			}
			if f.OccurredAt != nil && f.OccurredAt.After(now.Add(5*time.Minute)) {
				return ErrInvalid
			}
			confirmation := EnsureValuationIdentity(Valuation{Currency: o.Settlement().Currency, Amount: in.SettlementAmount, Source: in.EvidenceReference}, "receipt:"+operator+":"+factID, o.Settlement().Currency)
			if f.Money.Currency == o.Settlement().Currency {
				if !in.SettlementAmount.IsZero() && in.SettlementAmount.Cmp(f.Money.Amount) != 0 {
					return ErrConflict
				}
				confirmation.Amount = f.Money.Amount
			}
			value, e := confirmation.Convert(f.Money, time.Time{})
			if e != nil {
				return e
			}
			value.VerifiedBy = "staff:" + actor
			raw, _ := json.Marshal(f)
			if e = tx.Table("payments_verified_facts").Where("id=?", f.ID).Update("fact", string(raw)).Error; e != nil {
				return e
			}
			if e = s.recordReceiptValuation(ctx, tx, m, o, f, value, in.BusinessKey, hash, in.PaymentTimeEvidence, in.EvidenceReference, "staff:"+actor); e != nil {
				return e
			}
			pendingErr = s.attachReceiptDurably(ctx, tx, m, o, f, value)
		}
		if e = tx.Table("payments_verified_facts").Where("id=?", factID).Take(&row).Error; e != nil {
			return e
		}
		out.State, out.ReceiptID, out.Version = row.State, row.ReceiptID, row.ValuationVersion
		if string(row.Valuation) != "null" && len(row.Valuation) > 0 {
			var value MoneyValue
			if json.Unmarshal(row.Valuation, &value) != nil {
				return ErrInvalid
			}
			out.Value = &value
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	return out, pendingErr
}
