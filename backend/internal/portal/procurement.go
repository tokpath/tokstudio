package portal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type procurementCheckout struct {
	OrderID, BuyerID, ActorID, MerchantID string
	PaymentOrder                          json.RawMessage `gorm:"type:jsonb"`
	CreatedAt                             time.Time
}

func (procurementCheckout) TableName() string { return "portal_procurement_checkouts" }
func (a *Application) procurementResource(c *gin.Context, op organization.Operator, actor string, p gin.H, base string) {
	ctx := c.Request.Context()
	items := []any{}
	view := c.Query("view")
	if view == "" {
		view = "buyer"
		if op.Kind == organization.Platform {
			view = "supplier"
		}
	}
	if view != "buyer" && view != "supplier" {
		handleError(c, cooperation.ErrConflict)
		return
	}
	result, e := a.queryProcurement(c, actor, op.ID, view)
	if e != nil {
		handleError(c, e)
		return
	}
	quotes, orders, authorizations, attempts := result.Quotes, result.Orders, result.Authorizations, result.Attempts
	purchaseNotice, partnershipOpen := "", true
	if view == "buyer" && (len(quotes) > 0 || len(orders) > 0) {
		agreement, err := a.Organization.GetSupplyAgreement(ctx, nil, op.ID)
		if err != nil {
			handleError(c, err)
			return
		}
		partnershipOpen = agreement.Status == "active"
		models, err := a.Catalog.PublicCatalog(ctx, op.ID, time.Now())
		if err != nil {
			handleError(c, err)
			return
		}
		state, err := a.Organization.GetBusinessStatus(ctx, nil, op.ID)
		if err != nil {
			handleError(c, err)
			return
		}
		usable := false
		for _, model := range models {
			if model.Status != "available" {
				continue
			}
			configured := true
			for current := op; current.ParentOperatorID != nil; {
				_, err := (catalog.PriceResolver{Source: a.Catalog}).Resolve(ctx, catalog.PriceScope{Kind: "supply", SellerID: *current.ParentOperatorID, BuyerID: current.ID}, model.ID, time.Now())
				if errors.Is(err, catalog.ErrPriceUnavailable) || errors.Is(err, catalog.ErrUnboundedCoverage) {
					configured = false
					break
				}
				if err != nil {
					handleError(c, err)
					return
				}
				parent, err := a.Organization.GetOperator(ctx, nil, *current.ParentOperatorID)
				if err != nil {
					handleError(c, err)
					return
				}
				current = parent
			}
			usable = usable || configured
		}
		if !usable || !state.ModelUsage {
			purchaseNotice = "可先采购备货；当前暂不能调用模型。完成模型授权、上架和调用定价，并开放模型调用后即可使用。"
		}
	}
	for _, q := range quotes {
		v := values(q)
		v["record_kind"] = "quote"
		v["exit_policy_summary"] = cooperation.ProcurementExitTermsSummary(q.ExitTerms)
		a.procurementPartyNames(ctx, v, q.SupplierID, q.BuyerID)
		if q.ContractAttachmentID != "" {
			v["contract_url"] = "/api/v1/operators/" + op.ID + "/contracts/" + q.ContractAttachmentID + "/content"
		}
		status := "quote"
		if !q.Enabled {
			status = "disabled"
		}
		if q.ValidUntil != nil && !time.Now().Before(*q.ValidUntil) {
			status = "expired"
		}
		if len(q.GiftTiers) == 0 {
			status = "archived"
		}
		actions := []string{}
		if view == "supplier" && len(q.GiftTiers) > 0 {
			if q.Enabled {
				actions = []string{"offline_purchase", "disable_quote"}
			} else {
				actions = []string{"enable_quote"}
			}
		}
		if view == "buyer" && partnershipOpen && len(q.GiftTiers) > 0 && q.Enabled && (q.ValidUntil == nil || time.Now().Before(*q.ValidUntil)) {
			actions = []string{"purchase"}
		}
		if view == "buyer" {
			if len(actions) > 0 {
				v["purchase_notice"] = purchaseNotice
			}
			v["purchase_available"] = len(actions) > 0
			switch {
			case !q.Enabled:
				v["purchase_block_reason"] = "该报价已停用，请联系供货方确认。"
			case status == "expired":
				v["purchase_block_reason"] = "该报价已过期，请联系供货方更新报价。"
			case status == "archived":
				v["purchase_block_reason"] = "该报价已归档，请使用新的阶梯报价。"
			case !partnershipOpen:
				v["purchase_block_reason"] = "供货合作尚未开通或已暂停，请联系供货方确认合作状态。"
			}
		}
		row := entity(q.ID, status, 0, v)
		row["allowed_actions"] = actions
		items = append(items, row)
	}
	unpaidHold, deliveryHold, holdingOrders := result.Unpaid, result.Delivery, result.Holding
	for _, o := range orders {
		v := values(o)
		if view == "buyer" {
			v["purchase_notice"] = purchaseNotice
		}
		paymentEnded := !result.Now.Before(o.PaymentDeadline())
		if o.Status != "awaiting_payment" && o.ExpiresAt.Year() >= 9999 {
			delete(v, "expires_at")
			delete(v, "hold_expires_at")
		} else {
			v["expires_at"] = o.PaymentDeadline()
		}
		v["payment_deadline_passed"] = paymentEnded
		v["record_kind"] = "order"
		v["exit_policy_summary"] = cooperation.ProcurementExitTermsSummary(o.ExitTerms)
		a.procurementPartyNames(ctx, v, o.SupplierID, o.BuyerID)
		if o.ContractAttachmentID != "" {
			v["contract_url"] = "/api/v1/operators/" + op.ID + "/contracts/" + o.ContractAttachmentID + "/content"
		}
		held := o.PaidATG.Add(o.GiftATG)
		v["price_money"] = o.DueMoney
		v["reserved_atg"] = ledger.Zero()
		if purchaseOccupiesInventory(o) {
			v["reserved_atg"] = held
		}
		v["reserved_note"] = purchaseHoldNote(o, paymentEnded)
		v["payment_hold"] = purchasePaymentHold(o)
		automaticPayment, err := a.AutoReplenishments.UsesAutomaticPayment(ctx, nil, o.ID)
		if err != nil {
			handleError(c, err)
			return
		}
		if automaticPayment && o.Status == "awaiting_payment" {
			if !paymentEnded {
				v["reserved_note"] = "自动补货按原授权付款，请在自动补货中查看原交易结果。"
			}
		}
		actions := []string{}
		if o.Status == "awaiting_payment" || o.Status == "paid" {
			if view == "buyer" {
				actions = []string{"query_payment"}
				if o.Status == "awaiting_payment" {
					actions = []string{"checkout", "query_payment"}
				}
			} else {
				actions = []string{"fulfill"}
				if o.Status == "awaiting_payment" {
					actions = []string{"fund"}
				}
			}
			if !automaticPayment && view == "buyer" && o.Status == "awaiting_payment" {
				var checkout procurementCheckout
				found := a.DB.WithContext(ctx).Where("order_id=?", o.ID).Limit(1).Find(&checkout)
				if found.Error != nil {
					handleError(c, found.Error)
					return
				}
				if found.RowsAffected == 0 {
					actions = []string{"checkout"}
				} else {
					actions = []string{"query_payment"}
					v["merchant_id"] = checkout.MerchantID
					intent, err := a.Payments.PaymentIntent(ctx, o.SupplierID, checkout.MerchantID, o.ID)
					if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
						handleError(c, err)
						return
					}
					if err == nil {
						v["payment_state"] = intent.State
						if intent.AllowsMethodChange() {
							actions = append(actions, "checkout")
						}
						if !paymentEnded && intent.Driver == "kvoucher" && intent.Checkout != nil && o.AllocatedMoney.IsZero() {
							v["payment_order"] = procurementPaymentOrder(o, intent, *intent.Checkout, checkoutPaymentAction(intent, *intent.Checkout))
						}
					}
				}
			}
			if view == "supplier" && o.Status == "awaiting_payment" {
				driver, _, err := procurementPaymentState(ctx, a.DB, o)
				if err != nil {
					handleError(c, err)
					return
				}
				if driver != "" && driver != "manual" {
					actions = []string{}
				}
			}
			if automaticPayment && o.Status == "awaiting_payment" {
				actions = []string{}
			}
			if !automaticPayment && o.Status == "awaiting_payment" && o.AllocatedMoney.Sign() == 0 {
				canClose, err := a.purchasePaymentMayClose(ctx, a.DB, o)
				if err != nil {
					handleError(c, err)
					return
				}
				if canClose {
					actions = append(actions, "cancel")
				}
			}
			if o.Status == "awaiting_payment" {
				received, err := procurementReceiptClaimed(ctx, a.DB, o.ID)
				if err != nil {
					handleError(c, err)
					return
				}
				if received {
					actions = []string{}
					delete(v, "payment_order")
					v["reserved_note"] = "原付款存在收款记录，系统正在核实。请勿重复付款。"
				}
			}
		}
		if paymentEnded {
			actions = slices.DeleteFunc(actions, func(action string) bool { return action == "checkout" })
		}
		row := entity(o.ID, o.Status, 0, v)
		row["allowed_actions"] = actions
		items = append(items, row)
	}
	if view == "buyer" {
		for _, auth := range authorizations {
			v := values(auth)
			v["record_kind"] = "authorization"
			if q, err := a.Cooperation.GetPurchaseQuote(ctx, nil, actor, op.ID, auth.QuoteID); err == nil {
				v["name"] = q.Name
				v["gift_tiers"] = q.GiftTiers
				v["exit_policy_summary"] = cooperation.ProcurementExitTermsSummary(q.ExitTerms)
			}
			a.procurementPartyNames(ctx, v, auth.SupplierID, auth.BuyerID)
			row := entity(auth.ID, "authorization", auth.Version, v)
			row["allowed_actions"] = []string{"authorization", "cancel_authorization"}
			items = append(items, row)
		}
		for _, attempt := range attempts {
			v := values(attempt)
			v["record_kind"] = "replenishment_attempt"
			row := entity(attempt.ID, attempt.State, 0, v)
			row["allowed_actions"] = []string{}
			items = append(items, row)
		}
	}
	// Preserve SQL page order after projecting the different record types.
	byID := map[string]any{}
	for _, item := range items {
		if row, ok := item.(gin.H); ok {
			byID[fmt.Sprint(row["id"])] = item
		}
	}
	items = []any{}
	for _, k := range result.Keys {
		if row, ok := byID[k.ID]; ok {
			items = append(items, row)
		}
	}
	p["search_supported"], p["status_supported"], p["next_cursor"] = true, true, result.Next
	p["title"] = "采购与供货"
	p["description"] = "每笔采购订单须在创建后 20 分钟内完成整笔付款。系统最多预占供货库存 1 小时用于核实原付款，足额核实后交付。关闭后收到的款项按异常办理。"
	p["summary"] = []gin.H{
		{"label": "未付款占用", "value": unpaidHold.String(), "unit": "ATG", "detail": "付款限 20 分钟。无冲突的原通道确认拒绝或过期时立即释放，最多预占 1 小时核实付款。"},
		{"label": "待交付占用", "value": deliveryHold.String(), "unit": "ATG", "detail": "收款已经分配，库存仍占用到交付完成。"},
		{"label": "正在占用的订单", "value": strconv.Itoa(holdingOrders), "detail": "未付款或已付款未交付的采购订单数量。"},
	}
	p["items"] = items
	p["views"] = []gin.H{{"value": "buyer", "label": "我方采购"}, {"value": "supplier", "label": "我方供货"}}
	if op.Kind == organization.Platform {
		p["views"] = []gin.H{{"value": "supplier", "label": "我方供货"}}
	}
	if op.Kind == organization.Channel {
		p["views"] = []gin.H{{"value": "buyer", "label": "我方采购"}}
	}
	p["columns"] = []gin.H{col("record_kind", "记录类型", "text"), col("name", "报价或订单名称", "text"), col("buyer_name", "采购方", "text"), col("supplier_name", "供货方", "text"), col("reserved_atg", "占用供货库存", "atg"), col("reserved_note", "占用说明", "text"), col("expires_at", "付款截止", "datetime"), col("hold_expires_at", "预占截止", "datetime"), col("price_money", "成交结算币种", "money"), col("allocated_money", "已收款结算币种", "money"), col("gift_tiers", "分段赠送规则", "details"), col("paid_atg", "购买库存", "atg"), col("gift_atg", "赠送库存", "atg"), col("exit_policy_summary", "成交时的退出规则", "text"), col("terms_summary", "合作约定", "text"), col("contract_url", "合作合同", "link"), col("state", "执行状态", "status")}
	p["operations"] = []operation{{Name: "quote", Label: "向直属采购方发布供货报价", Description: "OEM 和渠道的剩余采购余额均不退。", Method: "POST", Path: base, Fields: []field{defaultField("action", "办理类型", "hidden", "quote"), f("buyer_id", "直属采购方", "text"), optional("name", "报价名称（留空自动命名）", "text"), defaultField("gift_tiers", "阶梯赠送", "json", []cooperation.PurchaseGiftTier{{FromMoney: ledger.Zero(), GiftPercent: ledger.Zero()}}), optional("terms_summary", "补充合作约定（可选）", "textarea"), supplyExitPolicyField(), optional("contract_attachment_id", "已上传合作合同（可选）", "text"), optional("valid_until", "报价截止时间", "datetime")}}, {Name: "authorization", Label: "设定有限自动补货授权", Method: "POST", Path: base, Fields: []field{defaultField("action", "办理类型", "hidden", "authorization"), f("quote_id", "已确认的供货报价", "text"), optional("supplier_id", "报价供货方", "hidden"), f("amount_money", "每次采购结算币种", "decimal"), f("trigger_available_atg", "采购可用库存低于ATG时触发", "decimal"), f("period_limit_money", "周期付款上限（含支付手续费）", "decimal"), selectField("period", "UTC自然周期", "month|月", "quarter|季", "year|年"), selectField("mode", "执行方式", "offline|仅建立待付订单", "automatic|已获授权Stripe自动扣款"), optional("merchant_id", "真实供货收款商户配置编号", "text"), optional("payment.payment_method", "Stripe已授权pm_编号", "password"), optional("payment.customer_ref", "Stripe已授权cus_编号", "password"), defaultField("consent_confirmed", "确认本次补货授权", "hidden", true), defaultField("enabled", "启用授权", "boolean", true), defaultField("expected_version", "当前授权版本", "hidden", 0)}, Confirmation: "我已确认每次采购金额、触发条件、阶梯赠送及周期总上限，并授权所选补货方式。付款结果未知时只核实原交易。"}}
	p["row_operations"] = []operation{{Name: "purchase", Label: "按金额采购", Method: "POST", Path: base + "/{id}/purchase", Fields: []field{f("amount_money", "本次采购结算币种", "decimal")}, Confirmation: "确认采购金额、分段赠送与退出条款。请在下单后 20 分钟内完成整笔付款。供货库存最多预占 1 小时用于核实原付款。"}, {Name: "disable_quote", Label: "停止按此报价下单", Method: "POST", Path: base + "/{id}/disable_quote", Fields: []field{}, Confirmation: "停止后，采购方不能再按这条报价创建新订单。已经创建的订单仍按原条款办理。"}, {Name: "enable_quote", Label: "恢复按此报价下单", Method: "POST", Path: base + "/{id}/enable_quote", Fields: []field{}, Confirmation: "恢复后，采购方可以继续按这条报价创建新订单。"}, {Name: "checkout", Label: "发起真实付款", Method: "POST", Path: base + "/{id}/checkout", Fields: []field{f("merchant_id", "付款方式", "text")}, Description: "每单使用一个付款方式和一笔足额付款。付款结果未知时查询原交易，不能另付一笔。足额核实后自动交付。"}, {Name: "query_payment", Label: "查询原付款与交付", Method: "POST", Path: base + "/{id}/query_payment", Fields: []field{}}, {Name: "fund", Label: "关联线下收款并交付", Permission: "payments.manage", Method: "POST", Path: base + "/{id}/fund", Fields: []field{f("receipt_id", "本方已核实的整笔收款", "text")}, Description: "只能关联一笔未分配且金额与订单完全一致的收款，核实后自动交付。"}, {Name: "fulfill", Label: "重试实际库存交付", Method: "POST", Path: base + "/{id}/fulfill", Fields: []field{}}, {Name: "cancel", Label: "取消未付款订单", Method: "POST", Path: base + "/{id}/cancel", Fields: []field{}, Confirmation: "确认取消这笔尚未分配收款的订单？取消后立即释放它占用的供货库存。"}, {Name: "cancel_authorization", Label: "停止未来自动补货", Method: "POST", Path: base + "/{id}/cancel_authorization", IncludeVersion: true, Fields: []field{}}}
	p["row_operations"] = append(p["row_operations"].([]operation), operation{Name: "offline_purchase", Label: "登记线下采购", Permission: "payments.manage", Method: "POST", Path: base + "/{id}/offline_purchase", Fields: []field{f("receipt_id", "本方已核实的整笔收款", "text"), f("amount_money", "采购本金 结算币种", "decimal"), f("external_method_id", "本次线下收款方式", "select")}, Description: "选择实际收款方式并填写采购本金。本金加支付手续费必须等于这笔实际收款总额，仅本金计算购买和赠送 ATG。"})
	methods, err := a.Payments.PublicMethods(ctx, op.ID)
	if err != nil {
		handleError(c, err)
		return
	}
	ops := p["row_operations"].([]operation)
	for i := range ops {
		if ops[i].Name != "offline_purchase" {
			continue
		}
		for j := range ops[i].Fields {
			if ops[i].Fields[j].Name != "external_method_id" {
				continue
			}
			for _, m := range methods {
				if m.Driver == "manual" && m.SettlementSupported {
					ops[i].Fields[j].Options = append(ops[i].Fields[j].Options, gin.H{"value": m.ID, "label": paymentMethodName(c, m), "fee_rule": gin.H{"driver": m.Driver, "fee_rule_id": m.FeeRuleID, "flat_fee_money": m.FlatFeeMoney, "fee_rate": m.FeeRate}})
				}
			}
		}
	}
	p["row_operations"] = ops

	ops = p["operations"].([]operation)
	for i := range ops[1].Fields {
		f := &ops[1].Fields[i]
		if f.Name == "merchant_id" || strings.HasPrefix(f.Name, "payment.") {
			f.VisibleWhen = &fieldVisibility{Field: "mode", Values: []string{"automatic"}}
		}
		if f.Name == "mode" {
			f.Default = "offline"
		}
	}
	p["operations"] = []operation{}
	if view == "supplier" && op.Kind != organization.Channel {
		p["operations"] = []operation{ops[0]}
	}
	if view == "buyer" && op.ParentOperatorID != nil {
		var authorizationCount int64
		if err := a.DB.WithContext(ctx).Model(&cooperation.ReplenishmentAuthorization{}).Where("buyer_id=?", op.ID).Count(&authorizationCount).Error; err != nil {
			handleError(c, err)
			return
		}
		if authorizationCount == 0 {
			p["operations"] = []operation{ops[1]}
		}
		revise := ops[1]
		revise.Label = "修订本方自动补货授权"
		revise.Fields = append([]field{f("id", "原补货授权编号", "hidden")}, revise.Fields...)
		for i := range revise.Fields {
			field := &revise.Fields[i]
			if field.Name == "action" {
				field.Kind = "hidden"
			}
			if field.Name == "merchant_id" || field.Name == "payment.payment_method" || field.Name == "payment.customer_ref" {
				field.VisibleWhen = &fieldVisibility{Field: "mode", Values: []string{"automatic"}}
			}
			if field.Name == "payment.payment_method" || field.Name == "payment.customer_ref" {
				field.Help = "修订同一收款配置的自动授权时，两项同时留空沿用原加密付款资料；更换收款配置或任一项时须重新填写完整资料。"
			}
		}
		revise.Description = "调整本方自动补货设置，每次保存均须确认新的采购范围和上限。敏感付款资料不回显。"
		p["row_operations"] = append(p["row_operations"].([]operation), revise)
	}
	a.resourceResponse(c, p)
}

func (a *Application) procurementCommand(c *gin.Context, op organization.Operator, actor string) {
	raw, ok := decodeConfiguration(c)
	if !ok {
		return
	}
	var kind struct {
		Action string `json:"action"`
	}
	if json.Unmarshal(raw, &kind) != nil {
		handleError(c, cooperation.ErrConflict)
		return
	}
	ctx := c.Request.Context()
	if kind.Action == "authorization" {
		var in cooperation.ReplenishmentAuthorizationInput
		if json.Unmarshal(raw, &in) != nil {
			handleError(c, cooperation.ErrConflict)
			return
		}
		in.BuyerID = op.ID
		var confirmation struct {
			Confirmed bool `json:"consent_confirmed"`
		}
		if json.Unmarshal(raw, &confirmation) != nil || !confirmation.Confirmed {
			handleError(c, organization.ErrInvalidInput)
			return
		}
		consentKey, _ := key(c)
		in.ConsentReference = "procurement-consent:" + actor + ":" + consentKey
		result, err := a.command(c, "procurement-authorization:"+op.ID, raw, func(tx *gorm.DB) (any, error) {
			svc, coop := *a.AutoReplenishments, *a.Cooperation
			coop.DB, svc.Cooperation = tx, &coop
			quote, err := a.Cooperation.GetPurchaseQuote(ctx, tx, actor, op.ID, in.QuoteID)
			if err != nil {
				return nil, err
			}
			if quote.BuyerID != op.ID || (in.SupplierID != "" && in.SupplierID != quote.SupplierID) {
				return nil, organization.ErrForbidden
			}
			in.SupplierID = quote.SupplierID
			out, err := svc.SaveAuthorization(ctx, actor, in)
			if errors.Is(err, cooperation.ErrConflict) {
				return nil, organization.ErrConflict
			}
			if errors.Is(err, cooperation.ErrReplenishment) {
				return nil, organization.ErrInvalidInput
			}
			return gin.H{"id": out.ID, "status": "authorized", "version": out.Version, "authorization": out}, err
		})
		jsonResponse(c, result, err)
		return
	}
	result, e := a.command(c, "procurement:"+op.ID, raw, func(tx *gorm.DB) (any, error) {
		if kind.Action != "quote" {
			return nil, cooperation.ErrConflict
		}
		var in cooperation.PurchaseQuote
		if json.Unmarshal(raw, &in) != nil {
			return nil, cooperation.ErrConflict
		}
		in.SupplierID = op.ID
		in.Enabled = true
		out, e := a.Cooperation.PublishPurchaseQuote(ctx, tx, actor, in)
		return commandResult(out.ID, "published"), e
	})
	jsonResponse(c, result, e)
}
func (a *Application) procurementAction(c *gin.Context, op organization.Operator, actor, action string) {
	ctx := c.Request.Context()
	id := c.Param("id")
	businessKey, _ := key(c)
	if action == "checkout" {
		a.procurementPayment(c, op, actor)
		return
	}
	if action == "open_payment" {
		a.openProcurementKVoucherPayment(c, op, actor)
		return
	}
	if action == "disable_quote" || action == "enable_quote" {
		var in struct{}
		if !body(c, &in) {
			return
		}
		quote, e := a.Cooperation.GetPurchaseQuote(ctx, nil, actor, op.ID, id)
		if e != nil {
			handleError(c, e)
			return
		}
		if quote.SupplierID != op.ID {
			handleError(c, organization.ErrForbidden)
			return
		}
		enabled := action == "enable_quote"
		if e = a.Cooperation.SetQuoteEnabled(ctx, nil, actor, id, enabled); e != nil {
			handleError(c, e)
			return
		}
		status := "disabled"
		if enabled {
			status = "quote"
		}
		c.JSON(200, commandResult(id, status))
		return
	}
	if action == "query_payment" {
		var in struct{}
		if !body(c, &in) {
			return
		}
		var cr procurementCheckout
		if e := a.DB.WithContext(ctx).First(&cr, "order_id=? AND buyer_id=?", id, op.ID).Error; e != nil {
			handleError(c, e)
			return
		}
		var order cooperation.PurchaseOrder
		if e := a.DB.WithContext(ctx).Select("supplier_id").Where("id=? AND buyer_id=?", id, op.ID).Take(&order).Error; e != nil {
			handleError(c, e)
			return
		}
		_, e := a.Payments.Reconcile(ctx, order.SupplierID, cr.MerchantID, id)
		if errors.Is(e, payments.ErrPaymentClosed) {
			c.JSON(200, gin.H{"id": id, "status": "payment_closed", "message": "原通道已关闭本次付款，未收到款项。"})
			return
		}
		if errors.Is(e, payments.ErrUnpaid) {
			c.JSON(200, commandResult(id, "pending_payment"))
			return
		}
		if e != nil {
			handleError(c, e)
			return
		}
		if e = a.DB.WithContext(ctx).Select("status").Where("id=? AND buyer_id=?", id, op.ID).Take(&order).Error; e != nil {
			handleError(c, e)
			return
		}
		if order.Status == "closed" {
			c.JSON(200, gin.H{"id": id, "status": "recorded", "message": "真实收款已保留，请在收款记录按异常办理。原采购订单已关闭。"})
			return
		}
		c.JSON(200, commandResult(id, "verified_pending_delivery"))
		return
	}
	var in struct {
		ReceiptID string         `json:"receipt_id"`
		MethodID  string         `json:"external_method_id"`
		FeeRuleID string         `json:"fee_rule_id"`
		Amount    ledger.Decimal `json:"amount_money"`
		Version   int64          `json:"version"`
	}
	if !body(c, &in) {
		return
	}
	raw, e := a.command(c, "procurement-action:"+op.ID+":"+id+":"+action, in, func(tx *gorm.DB) (any, error) {
		switch action {
		case "offline_purchase":
			m, e := a.Payments.WithDB(tx).Merchant(ctx, op.ID, in.MethodID)
			if e != nil {
				return nil, e
			}
			if m.Driver != "manual" || !m.Enabled {
				return nil, payments.ErrInvalid
			}
			settings, e := ledger.RequireMonetary(ctx, tx)
			if e != nil {
				return nil, e
			}
			fee, e := payments.CollectionFee(ctx, tx, op.ID, m.ID, in.FeeRuleID, in.Amount, settings.Currency)
			if e != nil {
				return nil, e
			}
			receipt, e := a.Commerce.GetReceipt(ctx, tx, op.ID, in.ReceiptID)
			if e != nil {
				return nil, e
			}
			if receipt.Provider != "manual" || receipt.GrossMoney.Cmp(fee.TotalMoney) != 0 {
				return nil, commerce.ErrWholePayment
			}
			if receipt.PaymentFeeMoney.Cmp(fee.FeeMoney) != 0 {
				if !receipt.PaymentFeeMoney.IsZero() {
					return nil, commerce.ErrWholePayment
				}
				if e = a.Commerce.AssignManualPaymentFee(ctx, tx, op.ID, receipt.ID, fee.FeeMoney); e != nil {
					return nil, e
				}
			}
			out, e := a.Cooperation.PurchaseFromReceipt(ctx, tx, a.Commerce, actor, op.ID, id, in.ReceiptID, businessKey)
			if e != nil {
				return nil, e
			}
			// Receipt identity also deduplicates submissions with a new command
			// key. Reuse its original checkout without rewriting accepted fees.
			var existing procurementCheckout
			if e = tx.Where("order_id=?", out.ID).Limit(1).Find(&existing).Error; e != nil {
				return nil, e
			}
			if existing.OrderID != "" {
				var saved payments.Order
				if json.Unmarshal(existing.PaymentOrder, &saved) != nil || existing.MerchantID != m.ID || saved.FeeQuote == nil || saved.FeeQuote.Currency != fee.Currency || saved.FeeQuote.AmountMoney.Cmp(fee.AmountMoney) != 0 || saved.FeeQuote.FeeMoney.Cmp(fee.FeeMoney) != 0 {
					return nil, payments.ErrConflict
				}
				return commandResult(out.ID, out.Status), nil
			}
			po := payments.Order{ID: out.ID, OperatorID: op.ID, MerchantID: m.ID, FeeQuote: fee, Money: payments.Money{Currency: settings.Currency, Amount: in.Amount}, SettlementMoney: payments.Money{Currency: settings.Currency, Amount: in.Amount}, AcceptedAt: out.CreatedAt, ExpiresAt: out.ExpiresAt}
			encoded, _ := json.Marshal(po)
			e = tx.Create(&procurementCheckout{OrderID: out.ID, BuyerID: out.BuyerID, ActorID: actor, MerchantID: m.ID, PaymentOrder: encoded, CreatedAt: time.Now().UTC()}).Error
			return commandResult(out.ID, out.Status), e
		case "purchase":
			q, e := a.Cooperation.GetPurchaseQuote(ctx, tx, actor, op.ID, id)
			if e != nil {
				return nil, e
			}
			if q.BuyerID != op.ID {
				return nil, organization.ErrForbidden
			}
			out, e := a.Cooperation.CreatePurchaseOrder(ctx, tx, actor, op.ID, id, businessKey, in.Amount)
			return commandResult(out.ID, out.Status), e
		case "cancel_authorization":
			var original cooperation.ReplenishmentAuthorization
			if err := tx.Where("id=? AND buyer_id=?", id, op.ID).Take(&original).Error; err != nil {
				return nil, err
			}
			svc := *a.AutoReplenishments
			copyCoop := *a.Cooperation
			copyCoop.DB = tx
			svc.Cooperation = &copyCoop
			e := svc.CancelAuthorization(ctx, actor, op.ID, in.Version)
			if errors.Is(e, cooperation.ErrConflict) {
				e = organization.ErrConflict
			}
			return commandResult(id, "cancelled"), e
		case "cancel":
			if err := payments.LockOrderPayment(tx, id); err != nil {
				return nil, err
			}
			reason := "经营方确认取消未付款采购订单"
			o, e := a.Cooperation.GetPurchase(ctx, tx, actor, op.ID, id)
			if e != nil {
				return nil, e
			}
			if o.BuyerID != op.ID && o.SupplierID != op.ID {
				return nil, organization.ErrForbidden
			}
			automaticPayment, e := a.AutoReplenishments.UsesAutomaticPayment(ctx, tx, id)
			if e != nil {
				return nil, e
			}
			if automaticPayment {
				return nil, payments.ErrConflict
			}
			canClose, err := a.purchasePaymentMayClose(ctx, tx, o)
			if err != nil {
				return nil, err
			}
			if !canClose {
				return nil, payments.ErrOutcomeUnknown
			}
			e = a.Cooperation.ClosePurchase(ctx, tx, actor, id, commerce.PaymentClosureProof{VerifiedUnpaid: true, EvidenceReference: reason})
			return commandResult(id, "closed"), e
		case "fund", "fulfill":
			o, e := a.Cooperation.GetPurchase(ctx, tx, actor, op.ID, id)
			if e != nil {
				return nil, e
			}
			if o.SupplierID != op.ID {
				return nil, organization.ErrForbidden
			}
			if action == "fund" {
				allocation, e := a.allocatePurchaseReceipt(ctx, tx, actor, o, in.ReceiptID, businessKey)
				if e != nil {
					return nil, e
				}
				if allocation.DeliveryPending {
					result := allocation.result("paid")
					result["id"] = id
					return result, nil
				}
				return commandResult(id, "completed"), nil
			}
			e = a.fulfillProcurementOrder(ctx, tx, o, actor)
			return commandResult(id, "completed"), e
		}
		return nil, cooperation.ErrConflict
	})
	jsonResponse(c, raw, e)
}
func (a *Application) procurementPayment(c *gin.Context, op organization.Operator, actor string) {
	var in struct {
		MerchantID string `json:"merchant_id"`
		FeeRuleID  string `json:"fee_rule_id"`
	}
	if !body(c, &in) {
		return
	}
	ctx := c.Request.Context()
	id := c.Param("id")
	o, e := a.Cooperation.GetPurchase(ctx, nil, actor, op.ID, id)
	if e != nil {
		handleError(c, e)
		return
	}
	if o.BuyerID != op.ID {
		handleError(c, organization.ErrForbidden)
		return
	}
	if e = requireOpenProcurementOrder(ctx, a.DB, o); e != nil {
		handleError(c, e)
		return
	}
	id = o.ID
	var unpaidCheckout payments.IntentView
	var previous procurementCheckout
	if err := a.DB.WithContext(ctx).Where("order_id=?", id).Limit(1).Find(&previous).Error; err != nil {
		handleError(c, err)
		return
	}
	if previous.MerchantID != "" && previous.MerchantID != in.MerchantID {
		intent, err := a.Payments.PaymentIntent(ctx, o.SupplierID, previous.MerchantID, id)
		if err == nil && intent.State == "created" {
			if _, err = a.Payments.Reconcile(ctx, o.SupplierID, previous.MerchantID, id); errors.Is(err, payments.ErrUnpaid) {
				unpaidCheckout = intent
			} else if !errors.Is(err, payments.ErrPaymentClosed) {
				handleError(c, commerce.ErrPaymentUnknown)
				return
			}
		}
	}
	var saved procurementCheckout
	e = a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := payments.LockOrderPayment(tx, id); e != nil {
			return e
		}
		if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&o, "id=?", id).Error; e != nil {
			return e
		}
		automaticPayment, err := a.AutoReplenishments.UsesAutomaticPayment(ctx, tx, id)
		if err != nil {
			return err
		}
		if automaticPayment {
			return payments.ErrConflict
		}
		q := tx.Where("order_id=?", id).Limit(1).Find(&saved)
		if q.Error != nil {
			return q.Error
		}
		if err := requireOpenProcurementOrder(ctx, tx, o); err != nil {
			return err
		}
		if received, err := procurementReceiptClaimed(ctx, tx, id); err != nil {
			return err
		} else if received {
			return commerce.ErrPaymentUnknown
		}
		svc := a.Payments.WithDB(tx)
		if q.RowsAffected > 0 {
			if saved.MerchantID == in.MerchantID {
				return nil
			}
			intent, err := svc.PaymentIntent(ctx, o.SupplierID, saved.MerchantID, id)
			if err != nil || !intent.AllowsMethodChange() || (intent.State == "created" && !sameCheckedPayment(intent, unpaidCheckout)) {
				return commerce.ErrPaymentUnknown
			}
		}
		methods, e := svc.PublicMethods(ctx, o.SupplierID)
		if e != nil {
			return e
		}
		currency := ""
		for _, method := range methods {
			if method.ID == in.MerchantID {
				currency = method.Currency
			}
		}
		if currency == "" {
			return payments.ErrNotConfigured
		}
		money, val, e := paymentValue(ctx, tx, currency, o.DueMoney)
		if e != nil {
			return e
		}
		po := payments.Order{ID: id, OperatorID: o.SupplierID, MerchantID: in.MerchantID, Money: money, SettlementMoney: payments.Money{Currency: val.Currency, Amount: o.DueMoney}, AcceptedAt: o.CreatedAt, ExpiresAt: o.PaymentDeadline(), Description: "TokenHub procurement " + id, NotifyURL: a.Config.PublicBaseURL + "/v1/payments/webhooks/" + in.MerchantID}
		fee, e := payments.CollectionFee(ctx, tx, o.SupplierID, in.MerchantID, in.FeeRuleID, o.DueMoney, val.Currency)
		if e != nil {
			return e
		}
		if original, err := svc.PaymentIntent(ctx, o.SupplierID, in.MerchantID, id); err == nil {
			fee = original.FeeQuote
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		po.FeeQuote = fee
		encoded, _ := json.Marshal(po)
		saved = procurementCheckout{OrderID: id, BuyerID: op.ID, ActorID: actor, MerchantID: in.MerchantID, PaymentOrder: encoded, CreatedAt: time.Now().UTC()}
		if q.RowsAffected > 0 {
			return tx.Model(&procurementCheckout{}).Where("order_id=?", id).Updates(map[string]any{"merchant_id": saved.MerchantID, "payment_order": saved.PaymentOrder, "actor_id": actor}).Error
		}
		return tx.Create(&saved).Error
	})
	if e != nil {
		handleError(c, e)
		return
	}
	var po payments.Order
	if e = json.Unmarshal(saved.PaymentOrder, &po); e != nil {
		handleError(c, e)
		return
	}
	var checkout payments.Checkout
	if original, err := a.Payments.PaymentIntent(ctx, po.OperatorID, po.MerchantID, id); err == nil && original.Checkout != nil {
		checkout = *original.Checkout
	} else {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			po.ExpiresAt = o.PaymentDeadline()
		}
		checkout, e = a.Payments.Create(ctx, po.OperatorID, po.MerchantID, po)
	}
	if e != nil {
		if errors.Is(e, payments.ErrOutcomeUnknown) {
			if original, err := a.Payments.PaymentIntent(ctx, po.OperatorID, po.MerchantID, id); err == nil && original.Driver == "kvoucher" {
				c.JSON(200, commandResult(id, "pending_verification"))
				return
			}
		}
		handleError(c, e)
		return
	}
	intent, e := a.Payments.PaymentIntent(ctx, po.OperatorID, saved.MerchantID, id)
	if e != nil {
		handleError(c, e)
		return
	}
	if e = requireOpenProcurementOrder(ctx, a.DB, o); e != nil {
		handleError(c, e)
		return
	}
	action := checkoutPaymentAction(intent, checkout)
	if e := a.simplifyOfflineAction(ctx, po.OperatorID, intent.Driver, checkout.FeeQuote, action); e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, gin.H{"id": id, "status": checkout.State, "message": "Pay the original checkout, then verify actual receipt and delivery.", "order": procurementPaymentOrder(o, intent, checkout, action)})
}
func (a *Application) deliverProcurementReceipt(ctx context.Context, supplier, orderID, receiptID string) error {
	var order cooperation.PurchaseOrder
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		order, err = a.applyVerifiedProcurementReceipt(ctx, tx, cooperation.PurchaseOrder{ID: orderID, SupplierID: supplier}, receiptID)
		return err
	})
	if errors.Is(err, commerce.ErrDeliveryReview) || errors.Is(err, commerce.ErrLatePayment) || errors.Is(err, commerce.ErrWholePayment) {
		// The actual receipt is already durable and remains unallocated for finance.
		return nil
	}
	if err != nil {
		return err
	}
	if order.Status != "paid" {
		return nil
	}
	// Receipt allocation is durable. A delivery retry works against the paid order.
	err = a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var order cooperation.PurchaseOrder
		if err := tx.Where("id=? AND supplier_id=?", orderID, supplier).Take(&order).Error; err != nil {
			return err
		}
		return a.fulfillProcurementOrder(ctx, tx, order, "verified-procurement-worker")
	})
	if errors.Is(err, commerce.ErrDeliveryReview) {
		return nil
	}
	return err
}

func (a *Application) applyVerifiedProcurementReceipt(ctx context.Context, tx *gorm.DB, order cooperation.PurchaseOrder, receiptID string) (cooperation.PurchaseOrder, error) {
	if err := requireKVoucherDeliveryAllowed(ctx, tx, order.SupplierID, order.ID, receiptID); err != nil {
		return order, err
	}
	receipt, err := a.Commerce.GetReceipt(ctx, tx, order.SupplierID, receiptID)
	if err != nil {
		return order, err
	}
	if receipt.Provider == "manual" {
		automatic, err := a.AutoReplenishments.UsesAutomaticPayment(ctx, tx, order.ID)
		if err != nil {
			return order, err
		}
		if automatic {
			return order, commerce.ErrReceiptRestricted
		}
	}
	if err = a.validateCollectionReceipt(ctx, tx, order.SupplierID, order.ID, &receipt); err != nil {
		return order, err
	}
	return a.Cooperation.ApplyVerifiedPurchaseReceipt(ctx, tx, a.Commerce, order.ID, receiptID, "verified-procurement:"+receiptID, receipt.GrossMoney.Sub(receipt.PaymentFeeMoney))
}

func (a *Application) fulfillProcurementOrder(ctx context.Context, tx *gorm.DB, order cooperation.PurchaseOrder, actor string) error {
	if order.Status != "completed" {
		if err := requireKVoucherDeliveryAllowed(ctx, tx, order.SupplierID, order.ID, ""); err != nil {
			return err
		}
	}
	_, err := a.Cooperation.FulfillPurchase(ctx, tx, order.ID, actor)
	return err
}

var _ commerce.Order

func procurementPaymentOrder(order cooperation.PurchaseOrder, intent payments.IntentView, checkout payments.Checkout, action gin.H) gin.H {
	return gin.H{
		"monetary_snapshot": order.MonetarySnapshot, "id": order.ID, "status": checkout.State, "kind": "procurement",
		"payment_state": intent.State, "method_change_allowed": intent.State == "created" && order.Status == "awaiting_payment" && order.AllocatedMoney.IsZero(),
		"operator_name": order.SupplierID, "amount_money": order.DueMoney, "paid_money": order.AllocatedMoney,
		"created_at": order.CreatedAt, "expires_at": order.PaymentDeadline(), "hold_expires_at": order.HoldExpiresAt,
		"fee_quote": checkout.FeeQuote, "payment_action": action,
	}
}

func (a *Application) procurementPartyNames(ctx context.Context, v gin.H, supplierID, buyerID string) {
	if supplier, err := a.Organization.GetOperator(ctx, nil, supplierID); err == nil {
		v["supplier_name"] = supplier.Name
	}
	if buyer, err := a.Organization.GetOperator(ctx, nil, buyerID); err == nil {
		v["buyer_name"] = buyer.Name
	}
}

func purchaseOccupiesInventory(o cooperation.PurchaseOrder) bool {
	return o.Status == "awaiting_payment" || o.Status == "paid" || o.Status == "exception" && o.AllocatedMoney.Sign() > 0
}

func purchaseHoldNote(o cooperation.PurchaseOrder, paymentEnded bool) string {
	switch {
	case o.Status == "awaiting_payment" && o.AllocatedMoney.Sign() > 0:
		return "收款异常，等待核实处理"
	case o.Status == "awaiting_payment" && paymentEnded:
		return "付款已截止，系统仅核实原付款。"
	case o.Status == "awaiting_payment":
		return "待整笔付款，未核实足额原付款时最多预占 1 小时。"
	case o.Status == "paid":
		return "已付款，持续占用直到交付完成"
	case o.Status == "exception" && o.AllocatedMoney.Sign() > 0:
		return "已核实付款，等待异常处理。"
	default:
		return "已释放，不再占用供货库存"
	}
}

func purchasePaymentHold(o cooperation.PurchaseOrder) string {
	switch o.Status {
	case "awaiting_payment":
		return "下单后 20 分钟内付款"
	case "paid":
		return "已付清，占用到交付完成"
	default:
		return "订单已结束，不再等待付款"
	}
}

func (a *Application) purchasePaymentMayClose(ctx context.Context, tx *gorm.DB, order cooperation.PurchaseOrder) (bool, error) {
	if open, err := payments.HasOpenOnlinePayment(ctx, tx, order.SupplierID, order.ID); err != nil || open {
		return false, err
	}
	if received, err := procurementReceiptClaimed(ctx, tx, order.ID); err != nil || received {
		return false, err
	}
	driver, state, err := procurementPaymentState(ctx, tx, order)
	return driver == "" || driver == "manual" || state == "closed" || state == "failed", err
}

func procurementPaymentState(ctx context.Context, tx *gorm.DB, order cooperation.PurchaseOrder) (driver, state string, err error) {
	var row struct{ Driver, State string }
	err = tx.WithContext(ctx).Raw(`SELECT COALESCE(m.driver,'unknown') AS driver,COALESCE(i.state,'') AS state FROM portal_procurement_checkouts c
 LEFT JOIN payments_merchants m ON m.id=c.merchant_id::text AND m.operator_id=?
 LEFT JOIN payments_intents i ON i.merchant_id=m.id AND i.order_id=c.order_id::text AND i.operator_id=m.operator_id
 WHERE c.order_id=?`, order.SupplierID, order.ID).Scan(&row).Error
	return row.Driver, row.State, err
}
