package commerce

import (
	"context"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const manualReceiptFeeConfirmed = "receipt.manual_fee_confirmed"

type ManualReceiptFeeInput struct {
	OperatorID, ReceiptID, ActorID, Evidence string
	OriginalFeeAmount                        *ledger.Decimal
}

func staffManualReceipt(provider, verifiedBy string) bool {
	staff, ok := strings.CutPrefix(verifiedBy, "staff:")
	return ok && strings.TrimSpace(staff) != "" && (provider == "manual" || strings.HasPrefix(provider, "manual:"))
}

func (r Receipt) CanConfirmReceiptFee() bool {
	return r.OriginalFeeAmount == nil && staffManualReceipt(r.Provider, r.VerifiedBy) &&
		(r.SettlementNetAmount == nil || r.SettlementCurrency == r.Currency)
}

// ConfirmManualReceiptFee adds independently verified evidence for the
// collector's fee. The original amount and order funding remain fixed.
func (s *Service) ConfirmManualReceiptFee(ctx context.Context, tx *gorm.DB, in ManualReceiptFeeInput) (out Receipt, err error) {
	in.Evidence = strings.TrimSpace(in.Evidence)
	if !validID(in.OperatorID) || !validID(in.ReceiptID) || !validID(in.ActorID) || in.Evidence == "" ||
		in.OriginalFeeAmount == nil || !in.OriginalFeeAmount.Valid() || in.OriginalFeeAmount.Sign() < 0 {
		return out, ErrInvalidInput
	}
	fee := *in.OriginalFeeAmount
	err = s.within(ctx, tx, func(tx *gorm.DB) error {
		if err := s.org.RequirePermission(ctx, tx, in.ActorID, in.OperatorID, "payments.manage"); err != nil {
			return err
		}
		var r receiptRow
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&r, "id=? AND operator_id=?", in.ReceiptID, in.OperatorID).Error; err != nil {
			return err
		}
		if !staffManualReceipt(r.Provider, r.VerifiedBy) {
			return ErrOrderState
		}
		gross, err := ledger.ParseDecimal(r.OriginalAmount)
		if err != nil || fee.Cmp(gross) > 0 {
			return ErrInvalidInput
		}
		if r.OriginalFeeAmount != nil {
			if r.OriginalFeeAmount.Cmp(fee) != 0 {
				return ErrConflict
			}
			out = Receipt(r)
			return nil
		}
		net := gross.Sub(fee)
		base, err := ledger.GetMonetary(ctx, tx)
		if err != nil {
			return err
		}
		if r.Currency == base.Currency && r.FeeStatus == "confirmed" &&
			(r.FeeMoney == nil || r.NetMoney == nil || r.FeeMoney.Cmp(fee) != 0 || r.NetMoney.Cmp(net) != 0) {
			return ErrConflict
		}

		previousNet := r.SettlementNetAmount
		verifiedBy := "staff:" + in.ActorID
		if previousNet == nil {
			// Older offline receipts may not have a native settlement posting.
			if err := s.RecordReceiptSettlement(ctx, tx, r.ID, r.Currency, net, verifiedBy); err != nil {
				return err
			}
		} else {
			if r.SettlementCurrency != r.Currency || (previousNet.Cmp(net) != 0 && previousNet.Cmp(gross) != 0) {
				return ErrConflict
			}
			// Earlier manual registration credited gross when the fee was unknown.
			// Keep the original journal and post only the change to actual cash.
			if err := s.postNativeReceiptCash(ctx, tx, r.Currency, net.Sub(*previousNet), ledger.Posting{
				OperatorID: r.OperatorID, BusinessKey: "receipt-native-fee:" + r.ID, Kind: "merchant_fee",
				SourceID: r.ID, ActorID: verifiedBy, Reason: "本方收款手续费已核实",
			}); err != nil {
				return err
			}
		}
		updates := map[string]any{"original_fee_amount": fee, "original_net_amount": net,
			"settlement_currency": r.Currency, "settlement_net_amount": net}
		r.OriginalFeeAmount, r.OriginalNetAmount = &fee, &net
		r.SettlementCurrency, r.SettlementNetAmount = r.Currency, &net
		if r.Currency == base.Currency {
			updates["fee_status"], updates["fee_money"], updates["net_money"] = "confirmed", fee, net
			r.FeeStatus, r.FeeMoney, r.NetMoney = "confirmed", &fee, &net
		}
		if err := tx.Model(&r).Updates(updates).Error; err != nil {
			return err
		}
		out = Receipt(r)
		return s.event(tx, r.OperatorID, r.ID, manualReceiptFeeConfirmed, map[string]any{
			"actor_id": in.ActorID, "evidence": in.Evidence, "currency": r.Currency,
			"before": map[string]any{"original_fee_amount": nil, "received_amount": previousNet},
			"after":  map[string]any{"original_fee_amount": fee, "received_amount": net},
		})
	})
	return
}

type ReceiptFeeProof struct {
	ReceiptID, Evidence, VerifiedBy string
	VerifiedAt                      time.Time
}

// OperatorReceiptFeeProofs reads private evidence for an already authorized
// payments workspace. Generic receipt reads do not include these records.
func (s *Service) OperatorReceiptFeeProofs(ctx context.Context, tx *gorm.DB, operator string, receiptIDs []string) ([]ReceiptFeeProof, error) {
	var rows []ReceiptFeeProof
	if len(receiptIDs) == 0 {
		return rows, nil
	}
	err := s.dbFor(ctx, tx).Table("commerce_events").
		Select("aggregate_id AS receipt_id,payload->>'evidence' AS evidence,payload->>'actor_id' AS verified_by,created_at AS verified_at").
		Where("operator_id=? AND aggregate_id IN ? AND kind='receipt.manual_fee_confirmed'", operator, receiptIDs).Scan(&rows).Error
	return rows, err
}
