package portal

import (
	"context"
	"database/sql"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

type operatorReceipt struct {
	commerce.Receipt
	OriginalOrderID     *string         `json:"original_order_id,omitempty"`
	OrderAllocatedMoney *ledger.Decimal `json:"order_allocated_money,omitempty"`
	RefundedMoney       ledger.Decimal  `json:"refunded_money"`
	RefundInProgress    bool            `json:"refund_in_progress,omitempty"`
	ChannelFeeAmount    *string         `json:"channel_fee_amount,omitempty"`
	ChannelFeeCurrency  *string         `json:"channel_fee_currency,omitempty"`
	ProcessingStatus    string          `json:"-"`
	CanAllocate         bool            `json:"-"`
}

const receiptOrderLinksSQL = `
 SELECT a.receipt_id,a.operator_id,a.order_id,a.created_at,a.id FROM commerce_receipt_allocations a
 UNION ALL
 SELECT a.receipt_id,o.supplier_id,a.order_id,a.created_at,a.id FROM cooperation_purchase_allocations a
 JOIN cooperation_purchase_orders o ON o.id=a.order_id`

// Receipt progress is a projection of the underlying payment facts. The list
// filters this projection before limiting, and order detail uses the same rows.
// Allocated money includes the fee charged to the payer. Refund capacity tracks
// confirmed repayment regardless of who executed it or verified the channel fee.
func receiptProgressQuery(db *gorm.DB, operator string) *gorm.DB {
	base := db.Session(&gorm.Session{NewDB: true})
	rows := base.Table("commerce_receipts r").Where("r.operator_id=?", operator).
		Select(`r.*, COALESCE(r.verified_order_id,linked.order_id) AS original_order_id,
 progress.processing_status, returned.refunded_money, returned.refund_in_progress,
 channel.fee->>'amount' AS channel_fee_amount, channel.fee->>'currency' AS channel_fee_currency,
 (progress.processing_status='unallocated'
  AND (r.verified_order_id IS NULL OR (COALESCE(original.allocation_open,false)
      AND r.gross_money-r.payment_fee_money>=original.external_due_money
      AND (r.paid_at IS NOT NULL OR r.observed_at<=original.payment_expires_at)))
  AND NOT EXISTS (SELECT 1 FROM remediation_chargebacks c WHERE c.operator_id=r.operator_id AND c.receipt_id=r.id
      AND c.state IN ('disputed','invalid_payment'))) AS can_allocate`).
		Joins(`LEFT JOIN LATERAL (
 SELECT links.order_id FROM (` + receiptOrderLinksSQL + `) links
 WHERE r.verified_order_id IS NULL AND r.allocated_money>0 AND links.receipt_id=r.id AND links.operator_id=r.operator_id
 ORDER BY links.created_at,links.id LIMIT 1
 ) linked ON true`).
		Joins(`LEFT JOIN (` + receiptOrderWindowsSQL + `) original ON original.id=r.verified_order_id
 AND original.operator_id=r.operator_id AND r.allocated_money=0`).
		Joins(`LEFT JOIN LATERAL (
 SELECT COALESCE(sum(c.completed_money),0) AS settled_money, COALESCE(bool_or(c.state='reserved'),false) AS pending
 FROM remediation_refund_capacity c WHERE c.operator_id=r.operator_id AND c.receipt_id=r.id
 ) refunds ON true`).
		Joins(`LEFT JOIN LATERAL (
 SELECT (array_agg(f.fact->'merchant_fee' ORDER BY f.first_verified_at,f.id)
         FILTER (WHERE jsonb_typeof(f.fact->'merchant_fee')='object'))[1] AS fee,
        COALESCE(bool_or(i.kvoucher_terminal_status='refunded' OR review.order_id IS NOT NULL),false) AS refund_reported,
        COALESCE(bool_or(review.receipt_id=f.receipt_id),false) AS refund_verified
 FROM payments_verified_facts f
 LEFT JOIN payments_intents i ON i.merchant_id=f.merchant_id AND i.order_id=f.order_id AND i.operator_id=f.operator_id
 LEFT JOIN payments_kvoucher_review_resolutions review ON review.merchant_id=f.merchant_id AND review.order_id=f.order_id
  AND review.operator_id=f.operator_id AND review.terminal_status='refunded' AND review.outcome='refunded'
 WHERE f.kind='receipt' AND f.operator_id=r.operator_id::text AND f.receipt_id=r.id::text AND COALESCE(f.receipt_id,'')<>''
 ) channel ON true`).
		Joins(`CROSS JOIN LATERAL (SELECT
 CASE WHEN channel.refund_verified THEN r.gross_money ELSE refunds.settled_money END AS refunded_money,
 (NOT channel.refund_verified AND refunds.settled_money<r.gross_money AND (refunds.pending OR channel.refund_reported)) AS refund_in_progress
 ) returned`).
		Joins(`CROSS JOIN LATERAL (SELECT CASE
 WHEN returned.refunded_money>=r.gross_money THEN 'refunded'
 WHEN returned.refunded_money>0 THEN 'partially_refunded'
 WHEN returned.refund_in_progress THEN 'refund_in_progress'
 WHEN r.allocated_money>=r.gross_money THEN 'allocated'
 WHEN r.allocated_money>0 THEN 'partially_allocated'
 WHEN original.reservation_closed OR original.closed_at<=r.first_verified_at OR r.paid_at>original.payment_expires_at
      OR GREATEST(r.first_verified_at,COALESCE(r.allocation_ready_at,statement_timestamp()))>=original.hold_expires_at THEN 'late_payment_review'
 ELSE 'unallocated' END AS processing_status
 ) progress`)
	return base.Table("(?) receipt_progress", rows)
}

func (a *Application) operatorReceipts(ctx context.Context, operator, cursor, search, status string, allocatableOnly bool) ([]operatorReceipt, error) {
	if uuid.Validate(operator) != nil || (cursor != "" && uuid.Validate(cursor) != nil) {
		return nil, commerce.ErrInvalidInput
	}
	search, status = strings.TrimSpace(search), strings.TrimSpace(status)
	var rows []operatorReceipt
	read := func(db *gorm.DB) error {
		q := receiptProgressQuery(db, operator)
		if cursor != "" {
			q = q.Where("id>?", cursor)
		}
		if search != "" {
			term := "%" + strings.NewReplacer("\\", "\\\\", "%", "\\%", "_", "\\_").Replace(search) + "%"
			match := `id::text ILIKE ? OR provider ILIKE ? OR provider_receipt_id ILIKE ?
 OR payer_reference ILIKE ? OR recipient_reference ILIKE ? OR verification_evidence ILIKE ?`
			args := []any{term, term, term, term, term, term}
			if id, err := uuid.Parse(search); err == nil {
				match += ` OR id=? OR verified_order_id=? OR id IN (
 SELECT receipt_id FROM (` + receiptOrderLinksSQL + `) links WHERE links.operator_id=? AND links.order_id=?)`
				args = append(args, id, id, operator, id)
			}
			q = q.Where("("+match+")", args...)
		}
		// Narrow the receipt candidates before joining the payment facts. Refunds
		// take precedence, so the projected status still decides the final match.
		switch status {
		case "allocated":
			q = q.Where("allocated_money=gross_money")
		case "partially_allocated":
			q = q.Where("allocated_money>0 AND allocated_money<gross_money")
		case "unallocated", "late_payment_review":
			q = q.Where("allocated_money=0")
		}
		if status != "" {
			q = q.Where("processing_status=?", status)
		}
		if allocatableOnly {
			q = q.Where("allocated_money=0 AND can_allocate")
		}
		return q.Order("id").Limit(workspacePageSize + 1).Find(&rows).Error
	}
	db := a.DB.WithContext(ctx)
	if status == "" && !allocatableOnly {
		err := read(db)
		return rows, err
	}
	// PostgreSQL can overestimate a dynamic status filter and spend longer
	// compiling it than reading the page. Scope this setting to the filtered read.
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL jit = off").Error; err != nil {
			return err
		}
		return read(tx)
	}, &sql.TxOptions{ReadOnly: true})
	return rows, err
}

func (r operatorReceipt) row(feeProof gin.H, showAllocation bool) gin.H {
	item := entity(r.ID, r.ProcessingStatus, 1, r)
	v := item["values"].(gin.H)
	if r.ProcessingStatus == "late_payment_review" {
		v["receipt_review_status"] = r.ProcessingStatus
	}
	for k, value := range feeProof {
		v[k] = value
	}
	actions := []string{}
	if showAllocation && r.CanAllocate {
		actions = append(actions, "allocate")
	}
	if r.CanConfirmReceiptFee() {
		actions = append(actions, confirmReceiptFeeAction)
	}
	item["allowed_actions"] = actions
	return item
}

func (a *Application) receiptProgressFeeProofs(ctx context.Context, tx *gorm.DB, operator string, rows []operatorReceipt) (map[string]gin.H, error) {
	var ids []string
	for _, row := range rows {
		if row.OriginalFeeAmount != nil {
			ids = append(ids, row.ID)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return a.operatorReceiptFeeProofs(ctx, tx, operator, ids)
}

func (a *Application) operatorReceiptsResource(c *gin.Context, operator, base string, p gin.H) {
	ctx := c.Request.Context()
	rows, err := a.operatorReceipts(ctx, operator, c.Query("cursor"), c.Query("q"), c.Query("status"), false)
	if err != nil {
		handleError(c, err)
		return
	}
	if len(rows) > workspacePageSize {
		rows = rows[:workspacePageSize]
		p["next_cursor"] = rows[workspacePageSize-1].ID
	}
	feeProofs, err := a.receiptProgressFeeProofs(ctx, nil, operator, rows)
	if err != nil {
		handleError(c, err)
		return
	}
	items := make([]any, 0, len(rows))
	for _, row := range rows {
		items = append(items, row.row(feeProofs[row.ID], true))
	}
	p["search_supported"], p["status_supported"] = true, true
	p["status_options"] = []gin.H{
		{"value": "unallocated", "label": "未关联订单"},
		{"value": "partially_allocated", "label": "部分关联订单"},
		{"value": "allocated", "label": "已关联订单"},
		{"value": "late_payment_review", "label": "超期收款待处理"},
		{"value": "refund_in_progress", "label": "退款处理中"},
		{"value": "partially_refunded", "label": "部分退款"},
		{"value": "refunded", "label": "已退款"},
	}
	p["items"] = items
	p["columns"] = []gin.H{
		col("id", "收款", "text"), col("original_order_id", "原订单", "text"), col("provider", "通道", "text"),
		col("gross_money", "收款总额（含向付款方收取的手续费）", "money"), col("payment_fee_money", "向付款方收取的手续费", "money"),
		col("received_amount", "已登记到账金额", "text"), col("received_currency", "实际到账币种", "text"),
		col("allocated_money", "已分配", "money"), col("paid_at", "实际付款时间", "datetime"),
	}
	p["operations"] = []operation{{Name: "receipt", Label: "登记人工核实收款", Method: "POST", Path: base, Fields: manualReceiptFields()}}
	p["row_operations"] = []operation{{Name: "allocate", Label: "关联原订单", Method: "POST", Path: base + "/{id}/allocate", Fields: []field{f("order_id", "原订单", "text")}, Description: "整笔收款关联一个金额一致的订单，足额后自动交付。"}, confirmReceiptFeeOperation(base)}
	a.resourceResponse(c, p)
}

func (a *Application) orderReceiptsPage(c *gin.Context, tx *gorm.DB, operator, orderID, title string, rows []operatorReceipt, columns []gin.H) (gin.H, error) {
	feeProofs, err := a.receiptProgressFeeProofs(c.Request.Context(), tx, operator, rows)
	if err != nil {
		return nil, err
	}
	p := contextPage(title, rows, columns, func(r operatorReceipt) gin.H {
		item := r.row(feeProofs[r.ID], false)
		item["values"].(gin.H)["order_id"] = orderID
		return item
	})
	p["row_operations"] = []operation{confirmReceiptFeeOperation("/api/v1/operators/" + operator + "/payments")}
	return p, nil
}
