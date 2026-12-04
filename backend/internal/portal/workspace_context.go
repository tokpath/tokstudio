package portal

import (
	"database/sql"
	"errors"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/remediation"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

// A workspace is a read projection of exact business relationships. Its sections
// do not broaden membership or financial permissions, and never accept a client
// supplied customer/operator relationship as proof of ownership.
type workspaceSection struct {
	Resource           string                  `json:"resource"`
	Title              string                  `json:"title"`
	Page               gin.H                   `json:"page"`
	Filters            *customerSectionFilters `json:"filters,omitempty"`
	ManualKOLGrantedAt *time.Time              `json:"manual_kol_granted_at,omitempty"`
}
type workspaceContext struct {
	SubjectOperations []operation        `json:"subject_operations,omitempty"`
	Subject           gin.H              `json:"subject"`
	Sections          []workspaceSection `json:"sections"`
	NextActions       []string           `json:"next_actions"`
}

const workspacePageSize = 50

func validContextID(c *gin.Context) bool {
	if _, e := uuid.Parse(c.Param("id")); e != nil {
		fail(c, 400, "invalid_id", "业务记录编号无效", false)
		return false
	}
	return true
}
func validContextCursor(c *gin.Context, cursor string) bool {
	if cursor != "" {
		if _, e := uuid.Parse(cursor); e != nil {
			fail(c, 400, "invalid_cursor", "分页位置无效，请重新查询", false)
			return false
		}
	}
	return true
}
func validContextSelection(c *gin.Context) bool {
	return validContextID(c) && validContextCursor(c, c.Query("cursor"))
}
func contextRows[T any](q *gorm.DB, cursor string) ([]T, error) {
	if cursor != "" {
		q = q.Where("id < ?", cursor)
	}
	var rows []T
	err := q.Order("id DESC").Limit(workspacePageSize + 1).Find(&rows).Error
	return rows, err
}
func contextPage[T any](title string, rows []T, columns []gin.H, convert func(T) gin.H) gin.H {
	p := page(title)
	items := []any{}
	for i, row := range rows {
		if i == workspacePageSize {
			break
		}
		items = append(items, convert(row))
	}
	p["items"], p["columns"] = items, columns
	p["description"] = "仅显示与当前记录直接关联、且你有权查看的业务事实。"
	if len(rows) > workspacePageSize {
		p["next_cursor"] = items[workspacePageSize-1].(gin.H)["id"]
	}
	return p
}
func (a *Application) contextSection(c *gin.Context, tx *gorm.DB, actor, op, resource string) bool {
	if requested := c.Query("section"); requested != "" && requested != resource {
		return false
	}
	if a.Organization.RequirePermission(c.Request.Context(), tx, actor, op, permissionFor(resource)) == nil {
		return true
	}
	// Match the order-list read scope without granting sales mutations.
	if resource == "orders" && a.Organization.RequirePermission(c.Request.Context(), tx, actor, op, "payments.manage") == nil {
		return true
	}
	if resource == "refunds" && a.Organization.RequirePermission(c.Request.Context(), tx, actor, op, "payments.manage") == nil {
		return true
	}
	return resource == "exits" && (a.Organization.RequirePermission(c.Request.Context(), tx, actor, op, "payments.manage") == nil || a.Organization.RequirePermission(c.Request.Context(), tx, actor, op, "refunds.manage") == nil)
}
func (a *Application) appendContextSection(c *gin.Context, out *workspaceContext, resource, title string, p gin.H) {
	a.prepareResourcePage(c, p, resource)
	out.Sections = append(out.Sections, workspaceSection{Resource: resource, Title: title, Page: p})
}
func (a *Application) appendCustomerContextSection(c *gin.Context, out *workspaceContext, resource, title string, p gin.H, next string) {
	if next != "" {
		p["next_cursor"] = next
	}
	a.appendContextSection(c, out, resource, title, p)
	filters := customerSectionSearches[resource].filters
	out.Sections[len(out.Sections)-1].Filters = &filters
}
func orderContextRow(row commerce.Order) gin.H {
	v := values(row)
	v["paid_money"] = row.InternalMoney.Add(row.CommissionMoney).Add(row.ExternalAllocatedMoney)
	r := entity(row.ID, row.Status, 1, v)
	r["allowed_actions"] = []string{}
	if row.Status == "paid" || row.Status == "paid_pending_delivery" || row.Status == "partially_paid" || row.Status == "pending_payment" || row.Status == "pending" {
		r["allowed_actions"] = []string{"fulfill"}
	}
	return r
}
func contextOrderOperations(op string) []operation {
	return []operation{{Name: "fulfill", Label: "核实资金并重试交付", Method: "POST", Path: "/api/v1/operators/" + op + "/orders/{id}/fulfill", Fields: []field{}, Permission: "sales.manage", Confirmation: "只重试原订单交付。系统将重新校验足额收款、活动资格与可售空间，不会再次收取客户资金。"}}
}
func (a *Application) customerContext(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "customers")
	if !ok || !validContextID(c) {
		return
	}
	filters, ok := parseCustomerContextQuery(c)
	if !ok {
		return
	}
	ctx, customerID := c.Request.Context(), c.Param("id")
	out := workspaceContext{Sections: []workspaceSection{}, NextActions: []string{}}
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		own, err := a.Organization.CurrentOwnership(ctx, tx, customerID)
		if err != nil {
			return err
		}
		if own.OperatorID != op.ID {
			return organization.ErrForbidden
		}
		customer, err := a.Organization.GetCustomer(ctx, tx, customerID)
		if err != nil {
			return err
		}
		profile, err := a.partnerCustomerDTO(ctx, tx, op.ID, customer)
		if err != nil {
			return err
		}
		out.Subject = entity(customer.ID, customer.Status, own.Version, gin.H{"name": customer.DisplayName, "email": profile.Email, "email_verified": profile.EmailVerified, "external_user_id": profile.ExternalUserID, "registered_at": customer.RegisteredAt, "ownership_version": own.Version})
		if a.contextSection(c, tx, actor, op.ID, "orders") {
			rows, next, err := customerContextRows(tx.Table("commerce_orders").Where("operator_id=? AND customer_id=?", op.ID, customerID), "orders", filters, func(r commerce.Order) (time.Time, string) { return r.CreatedAt, r.ID })
			if err != nil {
				return err
			}
			p := contextPage("购买与交付", rows, []gin.H{col("id", "订单", "text"), col("kind", "类型", "text"), col("due_money", "应付", "money"), col("paid_money", "已付", "money"), col("status", "交付状态", "status"), col("created_at", "创建时间", "datetime")}, orderContextRow)
			p["row_operations"] = contextOrderOperations(op.ID)
			a.appendCustomerContextSection(c, &out, "orders", "购买与交付", p, next)
		}
		if a.contextSection(c, tx, actor, op.ID, "assets") {
			accounts := tx.Scopes(ledger.BusinessAccountScope).Where("operator_id=? AND owner_id=?", op.ID, customerID)
			rows, next, err := customerContextRows(accounts, "assets", filters, func(r ledger.Account) (time.Time, string) { return r.CreatedAt, r.ID })
			if err != nil {
				return err
			}
			accountIDs := make([]string, 0, len(rows))
			for _, row := range rows {
				accountIDs = append(accountIDs, row.ID)
			}
			grants, now, err := a.Ledger.AccountGrants(ctx, tx, op.ID, accountIDs)
			if err != nil {
				return err
			}
			commission, err := a.accountCommissionAvailability(ctx, tx, op.ID, rows)
			if err != nil {
				return err
			}
			p := contextPage("客户资产", rows, []gin.H{col("purpose", "资产用途", "text"), col("unit", "单位", "text"), col("balance", "账面余额", "decimal"), col("held", "占用", "decimal"), col("available", "可用", "decimal"), col("created_at", "创建时间", "datetime")}, func(r ledger.Account) gin.H {
				v := values(r)
				v["available"], _ = accountAvailability(r, grants[r.ID], now, commission)
				return entity(r.ID, "open", r.Version, v)
			})
			a.appendCustomerContextSection(c, &out, "assets", "客户资产", p, next)
		}
		// Customer support can see this customer's retail service facts, never
		// provider costs, routes, payloads, secrets, or other operators' requests.
		if filters.section == "" || filters.section == "requests" {
			rows, next, err := customerContextRows(tx.Where("operator_id=? AND customer_id=?", op.ID, customerID), "requests", filters, func(r usage.Request) (time.Time, string) { return r.AcceptedAt, r.ID })
			if err != nil {
				return err
			}
			canCorrect := a.Organization.RequirePermission(ctx, tx, actor, op.ID, "refunds.manage") == nil
			p := contextPage("模型调用", rows, []gin.H{col("model_id", "公开模型", "text"), col("operation", "调用类型", "text"), col("status", "状态", "status"), col("charged_atg", "原扣费", "atg"), col("net_charged_atg", "冲正后净扣费", "atg"), col("accepted_at", "受理时间", "datetime")}, func(r usage.Request) gin.H {
				row := entity(r.ID, r.Status, 1, gin.H{"model_id": r.ModelID, "operation": r.Operation, "charged_atg": r.ChargedATG, "net_charged_atg": r.ChargedATG.Sub(r.CorrectedChargedATG), "accepted_at": r.AcceptedAt, "reason": r.Reason})
				row["allowed_actions"] = []string{}
				if canCorrect && r.Status == "completed" && r.ActualATG.Cmp(r.CorrectedATG) > 0 {
					row["allowed_actions"] = []string{"correct_charge"}
				}
				return row
			})
			if canCorrect {
				p["row_operations"] = []operation{chargeCorrectionOperation(op.ID)}
			}
			a.appendCustomerContextSection(c, &out, "requests", "模型调用", p, next)
		}
		if a.contextSection(c, tx, actor, op.ID, "commissions") {
			rows, err := contextRows[incentives.CommissionEntry](tx.Table("incentives_commission_entries").Where("operator_id=? AND beneficiary_id=?", op.ID, customerID), c.Query("cursor"))
			if err != nil {
				return err
			}
			p := contextPage("推广收益", rows, []gin.H{col("order_id", "来源订单", "text"), col("hop", "邀请层级", "text"), col("amount_money", "应计", "money"), col("reversed_money", "已冲正", "money"), col("status", "状态", "status"), col("confirm_at", "确认时间", "datetime")}, func(r incentives.CommissionEntry) gin.H { return entity(r.ID, r.Status, 1, r) })
			var qualification incentives.Qualification
			if err := tx.Table("incentives_qualification_accounts").Where("operator_id=? AND customer_id=?", op.ID, customerID).Find(&qualification).Error; err != nil {
				return err
			}
			state := "尚未取得"
			if qualification.AcquiredAt != nil {
				state = "已正式取得"
			}
			p["summary"] = []gin.H{{"label": "已确认真实支出", "value": qualification.ConfirmedMoney.String(), "unit": "MONEY"}, {"label": "分佣资格", "value": state, "detail": "资格累计包含确认的到期购买价值；佣金仅来自实际有偿调用。"}}
			promotion, err := a.Incentives.FunctionStateForOperator(ctx, tx, actor, op.ID, customerID)
			if err != nil {
				return err
			}
			base := "/api/v1/operators/" + op.ID + "/marketing"
			function := promotionFunctionOperation(base, customerID)
			for i := range function.Fields {
				if function.Fields[i].Name == "status" {
					function.Fields[i].Default = promotion.Status
				}
				if function.Fields[i].Name == "release_blocked" {
					function.Fields[i].Default = promotion.ReleaseBlocked
				}
			}
			operations := []operation{function}
			if customer.Status == "active" && qualification.AcquiredAt == nil {
				operations = append(operations, grantKOLQualificationOperation(base, customerID))
			}
			p["operations"] = operations
			p["summary"] = append(p["summary"].([]gin.H), gin.H{"label": "推广功能", "value": map[string]string{"active": "正常应计", "suspended": "暂停应计（可恢复）", "terminated": "永久停止（不可恢复）"}[promotion.Status]})
			a.appendContextSection(c, &out, "commissions", "推广收益", p)
			if qualification.AcquisitionSource == "manual" {
				out.Sections[len(out.Sections)-1].ManualKOLGrantedAt = qualification.AcquiredAt
			}
		}
		for _, section := range []struct {
			resource, wallet, title, holdLabel string
		}{
			{"withdrawals", "commission", "佣金提现", "佣金占用"},
			{"balance-withdrawals", "balance", "余额提现", "支付余额占用"},
		} {
			if !a.contextSection(c, tx, actor, op.ID, section.resource) {
				continue
			}
			query := tx.Table("incentives_withdrawals").Where("operator_id=? AND customer_id=? AND wallet=?", op.ID, customerID, section.wallet)
			rows, next, err := customerContextRows(query, section.resource, filters, func(r incentives.Withdrawal) (time.Time, string) { return r.CreatedAt, r.ID })
			if err != nil {
				return err
			}
			p := contextPage(section.title, rows, []gin.H{col("amount_money", "总额", "money"), col("fee_money", "手续费", "money"), col("net_money", "实付", "money"), col("recipient_reference", "收款资料", "text"), col("status", "状态", "status"), col("created_at", "申请时间", "datetime")}, func(r incentives.Withdrawal) gin.H {
				row := entity(r.ID, r.Status, 1, r)
				row["allowed_actions"] = withdrawalAllowedActions(r.Status)
				return row
			})
			p["row_operations"] = withdrawalRowOperations("/api/v1/operators/"+op.ID+"/"+section.resource, section.holdLabel)
			a.appendCustomerContextSection(c, &out, section.resource, section.title, p, next)
		}
		if a.contextSection(c, tx, actor, op.ID, "invoices") {
			rows, next, err := customerContextRows(tx.Where("operator_id=? AND customer_id=?", op.ID, customerID), "invoices", filters, func(r operations.Invoice) (time.Time, string) { return r.CreatedAt, r.ID })
			if err != nil {
				return err
			}
			p := contextPage("客户票据", rows, []gin.H{col("amount_money", "金额", "money"), col("state", "状态", "status"), col("invoice_reference", "凭证编号", "text"), col("created_at", "申请时间", "datetime")}, func(r operations.Invoice) gin.H {
				row := entity(r.ID, r.State, 1, r)
				row["allowed_actions"] = invoiceIssuanceActions(r.State)
				return row
			})
			p["row_operations"] = invoiceIssuanceOperations("/api/v1/operators/" + op.ID + "/invoices")
			a.appendCustomerContextSection(c, &out, "invoices", "客户票据", p, next)
		}
		if a.contextSection(c, tx, actor, op.ID, "refunds") {
			rows, next, err := customerContextRows(tx.Where("operator_id=? AND customer_id=?", op.ID, customerID), "refunds", filters, func(r remediation.Case) (time.Time, string) { return r.CreatedAt, r.ID })
			if err != nil {
				return err
			}
			p := refundContextPage(op.ID, rows)
			p["columns"] = append(p["columns"].([]gin.H), col("created_at", "申请时间", "datetime"))
			a.appendCustomerContextSection(c, &out, "refunds", "退款与异常", p, next)
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		handleError(c, err)
		return
	}
	for _, section := range out.Sections {
		if err := a.projectResourceLabels(c, section.Page, section.Resource); err != nil {
			handleError(c, err)
			return
		}
	}
	if err := a.projectResourceLabels(c, gin.H{"items": []any{out.Subject}}, "orders"); err != nil {
		handleError(c, err)
		return
	}
	c.JSON(200, out)
}
func refundContextPage(op string, rows []remediation.Case) gin.H {
	return contextPage("退款与异常", rows, []gin.H{col("kind", "类型", "text"), col("amount_money", "结算币种责任", "money"), col("state", "状态", "status"), col("reason", "原因", "text"), col("manage_url", "办理", "link")}, func(r remediation.Case) gin.H {
		v := values(r)
		v["manage_url"] = "/manage/" + op + "/refunds?record=" + r.ID
		row := entity(r.ID, r.State, 1, v)
		row["allowed_actions"] = []string{}
		return row
	})
}
func (a *Application) orderContext(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "orders")
	if !ok || !validContextSelection(c) {
		return
	}
	ctx, orderID := c.Request.Context(), c.Param("id")
	out := workspaceContext{Sections: []workspaceSection{}, NextActions: []string{}}
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var order commerce.Order
		if err := tx.Table("commerce_orders").Where("id=? AND operator_id=?", orderID, op.ID).Take(&order).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return a.supplyOrderContext(c, tx, actor, op.ID, orderID, &out)
			}
			return err
		}
		out.Subject = orderContextRow(order)
		reservationClosed := order.Status == "closed" && (order.ClosedForPaymentExpiry || order.ClosedForReservationExpiry || order.ClosedForPaymentTerminal)
		if !reservationClosed && a.Organization.RequirePermission(ctx, tx, actor, op.ID, "sales.manage") == nil {
			out.SubjectOperations = contextOrderOperations(op.ID)
		}
		switch order.Status {
		case "pending", "pending_payment", "partially_paid":
			out.NextActions = append(out.NextActions, "核实收款并分配到此订单，足额后交付。")
		case "paid", "paid_pending_delivery":
			out.NextActions = append(out.NextActions, "客户已足额付款，核实可售空间并完成原订单交付。")
		case "fulfilled", "completed":
			out.NextActions = append(out.NextActions, "权益已交付，可查看下方生效时间与额度来源。")
		default:
			nextAction := "按原交易事实处理当前状态，避免再次收款。"
			if reservationClosed {
				nextAction = orderExceptionReceiptDescription
			}
			out.NextActions = append(out.NextActions, nextAction)
		}
		cursor := c.Query("cursor")
		if (c.Query("section") == "" || c.Query("section") == "payments" || c.Query("section") == "receipt-valuations") && a.Organization.RequirePermission(ctx, tx, actor, op.ID, permissionFor("payments")) == nil {
			type linkedReceipt struct {
				commerce.Receipt
				OrderAllocatedMoney ledger.Decimal `json:"order_allocated_money"`
			}
			q := tx.Table("commerce_receipts AS r").Select("r.*, COALESCE(x.order_allocated_money,0) AS order_allocated_money").Joins("LEFT JOIN (SELECT receipt_id, SUM(amount_money) AS order_allocated_money FROM commerce_receipt_allocations WHERE operator_id=? AND order_id=? GROUP BY receipt_id) x ON x.receipt_id=r.id", op.ID, orderID).Where("r.operator_id=?", op.ID)
			if reservationClosed {
				q = q.Where("(x.receipt_id IS NOT NULL OR r.verified_order_id=?)", orderID)
			} else {
				q = q.Where("x.receipt_id IS NOT NULL")
			}
			rows, err := contextRows[linkedReceipt](q, cursor)
			if err != nil {
				return err
			}
			p := contextPage("关联收款", rows, []gin.H{col("provider", "通道", "text"), col("gross_money", "关联订单金额（含经营方手续费）", "money"), col("payment_fee_money", "已收支付手续费", "money"), col("fee_money", "己方收款手续费", "money"), col("received_amount", "实际到账金额", "text"), col("received_currency", "实际到账币种", "text"), col("order_allocated_money", "分配至此单", "money"), col("original_amount", "原币收款总额（扣手续费前）", "text"), col("currency", "币种", "text"), col("verification_evidence", "核实证据", "text"), col("paid_at", "实际付款时间", "datetime")}, func(r linkedReceipt) gin.H {
				v := values(r)
				v["order_id"] = orderID
				return entity(r.ID, r.FeeStatus, 1, v)
			})
			p["operations"] = []operation{}
			if reservationClosed {
				p["operations"] = []operation{orderExceptionReceiptOperation("/api/v1/operators/"+op.ID, order.ID)}
			} else if order.Status == "pending" && order.ExternalAllocatedMoney.IsZero() {
				p["operations"] = []operation{{Name: "receipt", Label: "登记本单线下收款", Method: "POST", Path: "/api/v1/operators/" + op.ID + "/payments", Fields: manualReceiptFields(), Permission: "payments.manage", Description: "核实到账后登记本单收款，系统自动关联并跟进交付。"}, {Name: "allocate_existing", Label: "关联已核实收款", Method: "POST", Path: "/api/v1/operators/" + op.ID + "/order-context/" + orderID + "/allocate", Fields: []field{f("receipt_id", "选择已核实收款", "text")}, Permission: "payments.manage", Description: "整笔关联一笔与本单外部应付金额相同的收款。"}}
			}
			a.appendContextSection(c, &out, "payments", "关联收款", p)
			facts, err := a.Payments.PendingReceiptObligations(ctx, tx, op.ID, []string{orderID})
			if err != nil {
				return err
			}
			fp := page("原币待核实")
			fi := []any{}
			for _, r := range facts {
				v := values(r)
				v["manage_url"] = "/manage/" + op.ID + "/payments?section=pending"
				fi = append(fi, entity(r.FactID, r.State, 0, v))
			}
			fp["items"] = fi
			fp["columns"] = []gin.H{col("money", "已收到原币", "details"), col("reason", "待核实原因", "text"), col("observed_at", "观察时间", "datetime"), col("manage_url", "办理", "link")}
			a.appendContextSection(c, &out, "receipt-valuations", "原币待核实", fp)
		}
		if a.contextSection(c, tx, actor, op.ID, "assets") {
			rows, err := contextRows[ledger.Grant](tx.Where("operator_id=? AND order_id=?", op.ID, orderID), cursor)
			if err != nil {
				return err
			}
			p := contextPage("交付权益", rows, []gin.H{col("total", "发放总额", "atg"), col("consumed", "已使用", "atg"), col("expired", "已到期", "atg"), col("cancelled", "已撤销", "atg"), col("effective_at", "生效时间", "datetime"), col("expires_at", "到期时间", "datetime")}, func(r ledger.Grant) gin.H { return entity(r.ID, "issued", 1, r) })
			a.appendContextSection(c, &out, "assets", "交付权益", p)
		}
		if a.contextSection(c, tx, actor, op.ID, "refunds") {
			rows, err := contextRows[remediation.Case](tx.Where("operator_id=? AND order_id=?", op.ID, orderID), cursor)
			if err != nil {
				return err
			}
			a.appendContextSection(c, &out, "refunds", "退款与异常", refundContextPage(op.ID, rows))
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		handleError(c, err)
		return
	}
	for _, section := range out.Sections {
		if err := a.projectResourceLabels(c, section.Page, section.Resource); err != nil {
			handleError(c, err)
			return
		}
	}
	if err := a.projectResourceLabels(c, gin.H{"items": []any{out.Subject}}, "orders"); err != nil {
		handleError(c, err)
		return
	}
	c.JSON(200, out)
}

// This contextual command delegates to the same receipt allocation domain
// operation as the existing payments route; it introduces no payment behavior.
func (a *Application) allocateOrderReceipt(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "payments")
	if !ok || !validContextSelection(c) {
		return
	}
	var input struct {
		ReceiptID string `json:"receipt_id"`
	}
	if !body(c, &input) {
		return
	}
	businessKey, ok := key(c)
	if !ok {
		return
	}
	var result salesReceiptAllocation
	err := a.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		var err error
		result, err = a.allocateWholeSalesReceipt(c.Request.Context(), tx, actor, op.ID, input.ReceiptID, c.Param("id"), businessKey)
		return err
	})
	if err != nil {
		handleError(c, err)
		return
	}
	out := result.result("allocated")
	if !result.DeliveryPending {
		out["message"] = "原收款已分配，请查看当前订单交付状态。"
	}
	c.JSON(200, out)
}
