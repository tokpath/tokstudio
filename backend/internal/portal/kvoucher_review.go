package portal

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

type kvoucherReviewCursor struct {
	OrderID, MerchantID string
	CheckedAt           time.Time
}

func (a *Application) kvoucherReviewResource(c *gin.Context, operator string, page gin.H) {
	q := a.DB.WithContext(c.Request.Context()).Table("payments_intents").
		Select("order_id,merchant_id,provider_id,kvoucher_terminal_status AS status,kvoucher_terminal_checked_at AS checked_at").
		Where("operator_id=? AND state IN ('created','outcome_unknown') AND kvoucher_terminal_checked_at IS NOT NULL", operator)
	if search := strings.TrimSpace(c.Query("q")); search != "" {
		q = q.Where("(order_id=? OR provider_id=?)", search, search)
	}
	if cursor := c.Query("cursor"); cursor != "" {
		var after kvoucherReviewCursor
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(raw, &after) != nil || after.CheckedAt.IsZero() || after.OrderID == "" || after.MerchantID == "" {
			handleError(c, organization.ErrInvalidInput)
			return
		}
		q = q.Where("(kvoucher_terminal_checked_at,order_id,merchant_id)<(?,?,?)", after.CheckedAt, after.OrderID, after.MerchantID)
	}
	var rows []struct {
		OrderID, MerchantID, ProviderID, Status string
		CheckedAt                               time.Time
	}
	if err := q.Order("kvoucher_terminal_checked_at DESC,order_id DESC,merchant_id DESC").Limit(51).Scan(&rows).Error; err != nil {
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
		item := entity(row.OrderID+":"+row.MerchantID, "pending_verification", 1, gin.H{
			"name": row.OrderID, "order_id": row.OrderID, "provider_id": row.ProviderID, "channel_status": status, "checked_at": row.CheckedAt,
			"manage_url": "/manage/" + operator + "/orders?record=" + row.OrderID,
		})
		item["allowed_actions"] = []string{}
		items = append(items, item)
	}
	page["search_supported"], page["status_supported"] = true, false
	page["description"] = "KVoucher 已返回终态。请按原订单和通道编号核对实际收款及退款。"
	page["items"] = items
	page["columns"] = []gin.H{col("order_id", "原订单", "text"), col("provider_id", "通道交易编号", "text"), col("channel_status", "通道状态", "text"), col("checked_at", "最近核实时间", "datetime"), col("manage_url", "查看订单详情", "link")}
	a.resourceResponse(c, page)
}
