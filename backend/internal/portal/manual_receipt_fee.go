package portal

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

const confirmReceiptFeeAction = "confirm_receipt_fee"

func confirmReceiptFeeOperation(base string) operation {
	amount := f("original_fee_amount", "收款方承担的银行／支付通道费（收款原币）", "decimal")
	amount.Help = "填写银行或支付通道就本笔收款向本方收取的费用。确认无费用时填写 0。"
	evidence := f("evidence", "核实依据", "textarea")
	evidence.Help = "填写银行回单、通道账单等凭证的编号或核实说明。"
	return operation{Name: confirmReceiptFeeAction, Label: "确认收款方承担的费用", Method: "POST",
		Path: base + "/{id}/" + confirmReceiptFeeAction, Fields: []field{amount, evidence}, Permission: "payments.manage",
		Description: "按本笔真实收款币种登记已核实的费用。", DetailOnly: true}
}

func (a *Application) confirmReceiptFee(c *gin.Context, operator, actor string) {
	var in struct {
		OriginalFeeAmount *ledger.Decimal `json:"original_fee_amount"`
		Evidence          string          `json:"evidence"`
	}
	if !body(c, &in) {
		return
	}
	receiptID := c.Param("id")
	ctx := c.Request.Context()
	raw, err := a.command(c, "receipt-fee:"+operator+":"+receiptID, in, func(tx *gorm.DB) (any, error) {
		out, err := a.Commerce.ConfirmManualReceiptFee(ctx, tx, commerce.ManualReceiptFeeInput{
			OperatorID: operator, ReceiptID: receiptID, ActorID: actor, Evidence: in.Evidence, OriginalFeeAmount: in.OriginalFeeAmount,
		})
		return commandResult(out.ID, "confirmed"), err
	})
	jsonResponse(c, raw, err)
}

func (a *Application) operatorReceiptFeeProofs(ctx context.Context, tx *gorm.DB, operator string, receiptIDs []string) (map[string]gin.H, error) {
	proofs, err := a.Commerce.OperatorReceiptFeeProofs(ctx, tx, operator, receiptIDs)
	if err != nil {
		return nil, err
	}
	out := make(map[string]gin.H, len(proofs))
	for _, proof := range proofs {
		out[proof.ReceiptID] = gin.H{"receipt_fee_evidence": proof.Evidence,
			"receipt_fee_verified_by": proof.VerifiedBy, "receipt_fee_verified_at": proof.VerifiedAt}
	}
	return out, nil
}
