package usage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type ChargeCorrectionInput struct {
	OperatorID  string         `json:"operator_id"`
	RequestID   string         `json:"request_id"`
	BusinessKey string         `json:"business_key"`
	ActorID     string         `json:"actor_id"`
	Evidence    string         `json:"evidence"`
	AmountATG   ledger.Decimal `json:"amount_atg"`
}
type ChargeCorrection struct {
	ID          string         `json:"id"`
	RequestID   string         `json:"request_id"`
	OperatorID  string         `json:"operator_id"`
	BusinessKey string         `json:"business_key"`
	Fingerprint string         `json:"-"`
	AmountATG   ledger.Decimal `json:"amount_atg"`
	ReturnedATG ledger.Decimal `json:"returned_atg"`

	Reversals json.RawMessage `gorm:"type:jsonb" json:"reversals"`
	Evidence  string          `json:"evidence"`
	ActorID   string          `json:"actor_id"`
	CreatedAt time.Time       `json:"created_at"`
}

func (ChargeCorrection) TableName() string { return "usage_charge_corrections" }

// CorrectCustomerCharge corrects the retail charge and original Key window.
// A usage correction does not change the purchase or the resulting commission.
func (s *Service) CorrectCustomerCharge(ctx context.Context, tx *gorm.DB, in ChargeCorrectionInput) (ChargeCorrection, error) {
	var out ChargeCorrection
	if !in.AmountATG.Valid() || in.AmountATG.Sign() <= 0 || in.BusinessKey == "" || len(in.BusinessKey) > 150 || in.Evidence == "" {
		return out, ErrConflict
	}
	e := s.within(ctx, tx, func(t *gorm.DB) error {
		if e := s.Organization.RequirePermission(ctx, t, in.ActorID, in.OperatorID, "payments.manage"); e != nil {
			return e
		}
		var req Request
		if e := t.First(&req, requestByID, in.RequestID).Error; e != nil {
			return e
		}
		own, e := s.Organization.CurrentOwnership(ctx, t, req.CustomerID)
		if e != nil {
			return e
		}
		if _, e = s.Organization.LockOwnership(ctx, t, req.CustomerID, in.OperatorID, own.Version); e != nil {
			return e
		}
		var key Key
		if e = t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&key, "id=?", req.KeyID).Error; e != nil {
			return e
		}
		if e = t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&req, "id=? AND accepted_at=?", req.ID, req.AcceptedAt).Error; e != nil {
			return e
		}
		e = t.First(&out, "request_id=? AND business_key=?", in.RequestID, in.BusinessKey).Error
		if e == nil {
			if out.Fingerprint != s.fingerprint(in) {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		if req.Status != "completed" && req.Status != "failed" || req.CorrectedATG.Add(in.AmountATG).Cmp(req.ActualATG) > 0 {
			return ErrConflict
		}
		at, e := s.businessTime(t)
		if e != nil {
			return e
		}
		// A reduction first eliminates an unpaid merchant shortfall. Return only
		// the amount the customer would not owe after the corrected total.
		newActual := req.ActualATG.Sub(req.CorrectedATG).Sub(in.AmountATG)
		targetReturned := req.ChargedATG.Sub(newActual)
		if targetReturned.Sign() < 0 {
			targetReturned = ledger.Zero()
		}
		toReturn := targetReturned.Sub(req.CorrectedChargedATG)
		var settlement Settlement
		if e = json.Unmarshal(req.Settlement, &settlement); e != nil {
			return e
		}
		correctionID := uuid.NewString()
		// Correct only the two actual sources. A prior shortfall is resolved
		// before any return. The original issuance price/commission is unaffected.
		reversals := []string{}
		if toReturn.Sign() > 0 {
			available := req.ChargedATG.Sub(req.CorrectedChargedATG)
			external := ledger.Zero()
			if id := settlement.Customer.ExternalEntryID; id != nil {
				external, e = s.Ledger.ExternalUsageReversible(ctx, t, *id, req.CustomerID, req.ID)
				if e != nil {
					return e
				}
			}
			if external.Cmp(available) > 0 {
				return ErrConflict
			}
			parts, err := ledger.Proportional(toReturn, []ledger.Decimal{available.Sub(external), external})
			if err != nil {
				return err
			}
			if parts[0].Sign() > 0 {
				j, err := s.Ledger.IssueCredit(ctx, t, ledger.CreditInput{OperatorID: in.OperatorID, CustomerID: req.CustomerID, BusinessKey: "correction:" + correctionID, SourceID: req.ID, ActorID: in.ActorID, Reason: in.Evidence, Kind: "usage_correction", Amount: parts[0]})
				if err != nil {
					return err
				}
				reversals = append(reversals, j.ID)
			}
			if parts[1].Sign() > 0 {
				entry, err := s.Ledger.ReverseExternalUsage(ctx, t, in.OperatorID, req.CustomerID, req.ID, *settlement.Customer.ExternalEntryID, correctionID, in.ActorID, in.Evidence, parts[1], at)
				if err != nil {
					return err
				}
				reversals = append(reversals, entry.JournalID)
			}
		}
		b, _ := json.Marshal(reversals)
		out = ChargeCorrection{ID: correctionID, RequestID: req.ID, OperatorID: in.OperatorID, BusinessKey: in.BusinessKey, Fingerprint: s.fingerprint(in), AmountATG: in.AmountATG, ReturnedATG: toReturn, Reversals: b, Evidence: in.Evidence, ActorID: in.ActorID, CreatedAt: at}
		if e = t.Create(&out).Error; e != nil {
			return e
		}
		return t.Model(&Request{}).Where("id=? AND accepted_at=?", req.ID, req.AcceptedAt).Updates(map[string]any{"corrected_atg": req.CorrectedATG.Add(in.AmountATG), "corrected_charged_atg": targetReturned}).Error
	})
	return out, e
}
