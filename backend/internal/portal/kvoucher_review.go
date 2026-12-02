package portal

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/payments"
)

type kvoucherReviewCursor struct {
	OrderID, MerchantID string
	CheckedAt           time.Time
}

func (a *Application) kvoucherReviewResource(c *gin.Context, operator, actor, base string, page gin.H) {
	ctx := c.Request.Context()
	canRefund := a.Organization.RequirePermission(ctx, nil, actor, operator, "refunds.manage") == nil
	q := a.DB.WithContext(ctx).Table("payments_intents i").
		Select("i.order_id,i.merchant_id,i.provider_id,i.kvoucher_terminal_status AS status,i.kvoucher_terminal_checked_at AS checked_at,f.id IS NOT NULL AS has_fact,COALESCE(f.receipt_id,'') AS receipt_id,r.verification").
		Joins(`LEFT JOIN payments_verified_facts f ON f.id='kvoucher:'||i.merchant_id||':receipt:'||i.provider_id
 AND f.operator_id=i.operator_id AND f.order_id=i.order_id AND f.kind='receipt'`).
		Joins(`LEFT JOIN payments_kvoucher_review_resolutions r ON r.merchant_id=i.merchant_id AND r.order_id=i.order_id AND r.terminal_status=i.kvoucher_terminal_status`).
		Where("i.operator_id=? AND i.kvoucher_terminal_checked_at IS NOT NULL", operator).
		Where("i.state<>'closed' OR i.kvoucher_terminal_status='refunded' OR f.id IS NOT NULL").
		Where("r.order_id IS NULL OR (r.outcome='refunded' AND r.receipt_id IS NULL AND COALESCE(f.receipt_id,'')<>'')")
	if search := strings.TrimSpace(c.Query("q")); search != "" {
		q = q.Where("(i.order_id=? OR i.provider_id=?)", search, search)
	}
	if cursor := c.Query("cursor"); cursor != "" {
		var after kvoucherReviewCursor
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(raw, &after) != nil || after.CheckedAt.IsZero() || after.OrderID == "" || after.MerchantID == "" {
			handleError(c, organization.ErrInvalidInput)
			return
		}
		q = q.Where("(i.kvoucher_terminal_checked_at,i.order_id,i.merchant_id)<(?,?,?)", after.CheckedAt, after.OrderID, after.MerchantID)
	}
	var rows []struct {
		OrderID, MerchantID, ProviderID, Status, ReceiptID string
		HasFact                                            bool
		CheckedAt                                          time.Time
		Verification                                       []byte
	}
	if err := q.Order("i.kvoucher_terminal_checked_at DESC,i.order_id DESC,i.merchant_id DESC").Limit(51).Scan(&rows).Error; err != nil {
		handleError(c, err)
		return
	}
	if len(rows) > 50 {
		rows = rows[:50]
		last := rows[49]
		raw, _ := json.Marshal(kvoucherReviewCursor{OrderID: last.OrderID, MerchantID: last.MerchantID, CheckedAt: last.CheckedAt})
		page["next_cursor"] = base64.RawURLEncoding.EncodeToString(raw)
	}
	items := []any{}
	for _, row := range rows {
		status := map[string]string{"rejected": "已拒绝", "refunded": "已退款", "expired": "已过期"}[row.Status]
		v := gin.H{
			"name": row.OrderID, "order_id": row.OrderID, "provider_id": row.ProviderID, "channel_status": status, "checked_at": row.CheckedAt,
			"manage_url": "/manage/" + operator + "/orders?record=" + row.OrderID,
		}
		actions := []string{}
		if row.Status == "refunded" && canRefund && (!row.HasFact || row.ReceiptID != "") {
			actions = append(actions, "confirm_kvoucher_refund")
			if len(row.Verification) != 0 {
				var proof payments.KVoucherReviewVerification
				if err := json.Unmarshal(row.Verification, &proof); err != nil {
					handleError(c, err)
					return
				}
				v["reference"], v["evidence"], v["money"], v["occurred_at"] = proof.Reference, proof.Evidence, proof.Money, proof.OccurredAt
			}
		} else if !row.HasFact && (row.Status == "expired" || row.Status == "rejected") {
			actions = append(actions, "confirm_kvoucher_unpaid")
		}
		item := entity(row.OrderID+":"+row.MerchantID, "pending_verification", 1, v)
		item["allowed_actions"] = actions
		items = append(items, item)
	}
	page["search_supported"], page["status_supported"] = true, false
	page["description"] = "KVoucher 已返回终态。请按原订单和通道编号核对实际收款及退款。"
	page["items"] = items
	page["columns"] = []gin.H{col("order_id", "原订单", "text"), col("provider_id", "通道交易编号", "text"), col("channel_status", "通道状态", "text"), col("checked_at", "最近核实时间", "datetime"), col("manage_url", "查看订单详情", "link")}
	refs := []field{f("reference", "通道核实流水或凭证编号", "text"), f("evidence", "原交易核实依据", "textarea")}
	page["row_operations"] = []operation{
		{Name: "confirm_kvoucher_unpaid", Label: "确认未收款并结案", Method: "POST", Path: base + "/{id}/confirm_kvoucher_unpaid", Fields: refs,
			Confirmation: "已核实原通道没有收款，且不会再处理该付款。待付原订单可关闭并释放占用。"},
		{Name: "confirm_kvoucher_refund", Label: "登记通道已退回的款项", Method: "POST", Path: base + "/{id}/confirm_kvoucher_refund", Fields: append([]field{
			defaultField("money.currency", "通道退款币种", "hidden", "MYR"), f("money.amount", "通道实际退款金额", "decimal"), f("occurred_at", "通道完成退款时间", "datetime"),
		}, refs...), Confirmation: "已核实原通道向原付款人足额退回款项。此操作只登记原交易的真实退款。"},
	}
	a.resourceResponse(c, page)
}
