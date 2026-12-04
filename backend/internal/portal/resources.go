package portal

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

type field struct {
	LookupURL   string           `json:"lookup_url,omitempty"`
	VisibleWhen *fieldVisibility `json:"visible_when,omitempty"`
	Name        string           `json:"name"`
	Label       string           `json:"label"`
	Kind        string           `json:"kind"`
	DerivedFrom string           `json:"derived_from,omitempty"`
	Required    bool             `json:"required,omitempty"`
	Help        string           `json:"help,omitempty"`
	Options     []gin.H          `json:"options,omitempty"`
	Default     any              `json:"default_value,omitempty"`
}
type operation struct {
	Name, Label, Method, Path             string
	Fields                                []field
	Description, Confirmation, Permission string
	IncludeVersion                        bool
}

func (o operation) MarshalJSON() ([]byte, error) {
	return json.Marshal(gin.H{"name": o.Name, "label": o.Label, "method": o.Method, "path": o.Path, "fields": businessFields(o), "description": o.Description, "confirmation": o.Confirmation, "permission": o.Permission, "include_version": o.IncludeVersion})
}
func optional(name, label, kind string) field { return field{Name: name, Label: label, Kind: kind} }
func selectField(name, label string, options ...string) field {
	v := f(name, label, "select")
	for _, option := range options {
		parts := strings.SplitN(option, "|", 2)
		text := parts[0]
		if len(parts) > 1 {
			text = parts[1]
		}
		v.Options = append(v.Options, gin.H{"value": parts[0], "label": text})
	}
	return v
}
func defaultField(name, label, kind string, value any) field {
	v := f(name, label, kind)
	v.Default = value
	return v
}
func f(name, label, kind string) field {
	return field{Name: name, Label: label, Kind: kind, Required: true}
}
func jsonField(help string) field {
	v := f("configuration", "配置 JSON", "json")
	v.Help = help
	return v
}
func page(title string) gin.H {
	return gin.H{"title": title, "description": "当前经营范围的真实记录；金额按原始高精度十进制展示", "items": []any{}, "columns": []gin.H{}, "operations": []operation{}, "row_operations": []operation{}}
}
func values(v any) gin.H {
	raw, _ := json.Marshal(v)
	var out gin.H
	_ = json.Unmarshal(raw, &out)
	return out
}
func entity(id, status string, version int64, v any) gin.H {
	return gin.H{"id": id, "status": status, "version": version, "values": values(v)}
}
func col(key, label, kind string) gin.H { return gin.H{"key": key, "label": label, "kind": kind} }
func (a *Application) referrals(c *gin.Context) {
	id := subject(c)
	ctx := c.Request.Context()
	op, customer := id.Customer.Ownership.OperatorID, id.Customer.Customer.ID
	overview, e := a.Incentives.PromotionOverview(ctx, nil, op, customer)
	if e != nil {
		handleError(c, e)
		return
	}
	policy, e := a.Incentives.CurrentPolicy(ctx, nil, op)
	if e != nil {
		handleError(c, e)
		return
	}
	code, e := a.Organization.CustomerInvite(ctx, nil, customer)
	if e != nil {
		handleError(c, e)
		return
	}
	scheme := "https"
	if !a.Config.IsProduction() {
		scheme = "http"
	}
	c.JSON(200, gin.H{"invite_code": code, "invite_url": scheme + "://" + a.requestHost(c) + "/register?invite=" + code, "direct_count": overview.DirectInvites, "indirect_count": overview.IndirectInvites, "qualified": overview.Qualification.AcquiredAt != nil, "function_status": overview.FunctionState.Status, "confirmed_money": overview.Qualification.ConfirmedMoney, "pending_money": overview.PendingConsumptionMoney, "threshold_money": policy.QualificationThreshold(), "direct_rate": policy.DirectRate, "indirect_rate": policy.IndirectRate})
}
func (a *Application) customerWorkspace(c *gin.Context) {
	id := subject(c)
	ctx := c.Request.Context()
	op, customer := id.Customer.Ownership.OperatorID, id.Customer.Customer.ID
	resource := c.Param("resource")
	p := page(resource)
	switch resource {
	case "refunds":
		a.customerWithdrawalWorkspace(c, p, op, customer, "balance")
		return
	case "topups":
		p["title"] = "结算币种 充值"
		rows, e := a.Commerce.ListCustomerOrdersPage(ctx, nil, customer, c.Query("cursor"), "topup", 50)
		if e != nil {
			handleError(c, e)
			return
		}
		paymentByOrder, e := a.customerOrderPayments(ctx, customer, rows)
		if e != nil {
			handleError(c, e)
			return
		}
		items := []any{}
		for _, o := range rows {
			payment := paymentByOrder[o.ID]
			v := values(o)
			v["status"] = payment.Status
			v["has_verified_receipt"] = payment.HasVerifiedReceipt
			v["can_reconcile_payment"] = payment.canReconcile()
			v["reservation_closed"] = o.Status == "closed" && payment.Status == "expired"
			if payment.PaymentState != "" {
				v["payment_state"] = payment.PaymentState
			}
			items = append(items, gin.H{"id": o.ID, "status": payment.Status, "version": int64(1), "values": v})
		}
		p["items"] = items
		p["columns"] = []gin.H{col("id", "订单", "text"), col("due_money", "应付", "money"), col("external_allocated_money", "已分配", "money"), col("created_at", "创建时间", "datetime")}
		methods, e := a.Payments.PublicMethods(ctx, op)
		if e != nil {
			handleError(c, e)
			return
		}
		options := []gin.H{}
		for _, m := range methods {
			options = append(options, gin.H{"value": m.ID, "label": paymentMethodName(c, m), "fee_rule": gin.H{"driver": m.Driver, "fee_rule_id": m.FeeRuleID, "flat_fee_money": m.FlatFeeMoney, "fee_rate": m.FeeRate}})
		}
		if len(options) > 0 {
			method := f("external_method_id", "收款方式", "select")
			method.Options = options
			p["operations"] = []operation{{Name: "topup", Label: "创建充值订单", Method: "POST", Path: "/api/v1/me/topups", Fields: []field{f("amount_money", "充值金额 结算币种", "decimal"), method}, Confirmation: "确认按当前经营方收款方式创建充值订单。支付完成并核实后才进入 结算币种 余额。"}}
		}
	case "activities":
		rows, e := a.Incentives.OwnCampaigns(ctx, nil, op, customer)
		if e != nil {
			handleError(c, e)
			return
		}
		policy, e := a.Incentives.CurrentPolicy(ctx, nil, op)
		if e != nil {
			handleError(c, e)
			return
		}
		actionErr := a.Organization.RequireUnfrozen(ctx, nil, id.Customer.Customer.BrandID, op, customer, string(organization.Activity))
		if actionErr != nil && !errors.Is(actionErr, organization.ErrFrozen) {
			handleError(c, actionErr)
			return
		}
		businessErr := a.Organization.RequireBusiness(ctx, nil, op, organization.Activity)
		if businessErr != nil && !businessUnavailable(businessErr) {
			handleError(c, businessErr)
			return
		}
		restricted := actionErr != nil || businessErr != nil || id.Customer.Customer.Status == "closing"
		p["activity_restricted"] = restricted
		now := time.Now()
		items := []any{}
		for _, row := range rows {
			v := values(row.Version)
			v["kind"] = row.Campaign.Kind
			v["used_uses"], v["reserved_uses"] = row.Campaign.UsedUses, row.Campaign.ReservedUses
			status := kolCampaignStatus(row.Version, now, policy.DirectRate, restricted)
			items = append(items, entity(row.Campaign.ID, status, row.Version.Version, v))
		}
		p["title"] = "我的 KOL 活动"
		p["items"] = items
		p["columns"] = []gin.H{col("package_id", "套餐", "text"), col("gift_atg", "赠送", "atg"), col("concession_rate", "本人佣金让利比例", "decimal"), col("starts_at", "开始", "datetime"), col("ends_at", "结束", "datetime")}
		p["operations"] = []operation{{Name: "publish", Label: "发布或修订活动", Method: "POST", Path: "/api/v1/me/activities", Fields: []field{jsonField("经营范围及活动归属由服务器确定；填写 campaign_id、package_id、gift_atg、concession_rate、starts_at、ends_at、per_customer_limit、enabled、expected_version 等实际条款。")}, Confirmation: "确认按当前资格及让利额度发布，活动只对有效直属受邀客户生效。"}}
	case "credit-sources":
		at, beforeID, e := organization.ParseAuditCursor(c.Query("cursor"))
		if e != nil {
			handleError(c, e)
			return
		}
		rows, e := a.Ledger.PageCustomerGrants(ctx, nil, op, customer, at, beforeID, 50)
		if e != nil {
			handleError(c, e)
			return
		}
		items := []any{}
		for _, g := range rows {
			items = append(items, entity(g.ID, "issued", 1, g))
		}
		events := make([]organization.AuditEvent, len(rows))
		for i, g := range rows {
			events[i] = organization.AuditEvent{ID: g.ID, CreatedAt: g.CreatedAt}
		}
		p["title"] = "ATG 来源与期限"
		p["description"] = "按发放时间从新到旧查看每一笔额度来源。"
		p["items"] = items
		p["next_cursor"] = organization.NextAuditCursor(events, 50)
		p["columns"] = []gin.H{col("order_id", "来源订单", "text"), col("total", "总额", "atg"), col("consumed", "已消费", "atg"), col("expired", "已过期", "atg"), col("cancelled", "已取消", "atg"), col("created_at", "发放时间", "datetime"), col("expires_at", "到期", "datetime")}
	case "withdrawals":
		a.customerWithdrawalWorkspace(c, p, op, customer, "commission")
		return
	case "account":
		email, e := a.Organization.CustomerEmail(ctx, nil, customer)
		if e != nil {
			handleError(c, e)
			return
		}
		p["title"] = "账号与安全"
		p["items"] = []any{entity(customer, id.Customer.Customer.Status, id.Customer.Customer.Version, gin.H{"email": email, "display_name": id.Customer.Customer.DisplayName, "brand_id": id.Customer.Customer.BrandID, "operator_id": op})}
		p["columns"] = []gin.H{col("email", "已验证邮箱", "text"), col("display_name", "显示名称", "text"), col("brand_id", "品牌身份范围", "text"), col("operator_id", "当前服务经营方", "text")}
		p["operations"] = []operation{{Name: "change_email", Label: "变更邮箱", Method: "POST", Path: "/api/v1/me/account/email-changes", Fields: []field{f("current_password", "当前密码", "password"), f("new_email", "新邮箱", "email")}, Description: "向新邮箱发送验证，完成后撤销旧凭据；邀请关系与资产保持连续。"}}
		customerState := id.Customer.Customer.Status
		actions := []string{}
		switch customerState {
		case "active":
			actions = []string{"stop", "begin_close"}
		case "stopped":
			actions = []string{"resume", "begin_close"}
		case "closing":
			actions = []string{"complete_close", "waive"}
		}
		accountRow := p["items"].([]any)[0].(gin.H)
		accountRow["allowed_actions"] = actions
		waiver := field{Name: "waiver_evidence", Label: "本人明确放弃剩余购买、赠送和外部 ATG 的确认（可选）", Kind: "textarea", Help: "留空会保留全部 ATG。填写表示本人明确放弃剩余 ATG。支付余额在注销清算中另行处理。"}
		p["row_operations"] = []operation{{Name: "stop", Label: "停止使用服务", Method: "POST", Path: "/api/v1/me/account/lifecycle/stop", IncludeVersion: true, Fields: []field{optional("evidence", "补充说明（可选）", "textarea")}, Confirmation: "停用Key及未来续费，保留全部资产、推广资格和历史佣金。恢复使用后需本人明确重新启用Key与续费。"}, {Name: "resume", Label: "恢复使用", Method: "POST", Path: "/api/v1/me/account/lifecycle/resume", IncludeVersion: true, Fields: []field{optional("evidence", "补充说明（可选）", "textarea")}}, {Name: "begin_close", Label: "开始注销清算", Method: "POST", Path: "/api/v1/me/account/lifecycle/begin-close", IncludeVersion: true, Fields: []field{optional("evidence", "补充说明（可选）", "textarea"), waiver}, Confirmation: "开始注销会停止调用、续费与未来分佣。办结其他清算事项后，可结清支付余额，或明确放弃剩余支付余额并注销。"}, {Name: "complete_close", Label: "核实清算并完成注销", Method: "POST", Path: "/api/v1/me/account/lifecycle/complete-close", IncludeVersion: true, Fields: []field{optional("evidence", "补充说明（可选）", "textarea")}, Confirmation: "完成后撤销登录凭据。服务器逐项校验清算，不能通过点击抹去未结资产。"}}

		rowOps := p["row_operations"].([]operation)
		rowOps = append(rowOps, operation{Name: "waive", Label: "本人明确放弃剩余ATG", Method: "POST", Path: "/api/v1/me/account/waive-credits", IncludeVersion: true, Fields: []field{f("waiver_evidence", "本人明确放弃购买、赠送和外部 ATG 的确认", "textarea")}, Confirmation: "仅注销清算中可执行。将撤销全部未使用的购买、赠送和外部 ATG。系统保留本次放弃的记录。"})
		p["row_operations"] = rowOps
		if customerState == "closing" {
			var closureChecks []organization.Requirement
			var wallet ledger.Account
			if e := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				var err error
				closureChecks, err = a.CheckClose(ctx, tx, organization.CustomerLifecycleInput{CustomerID: customer, OperatorID: op, ActorID: customer})
				if err != nil {
					return err
				}
				wallet, err = a.Ledger.FindAccount(ctx, tx, op, customer, "customer:money")
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil
				}
				return err
			}); e != nil {
				handleError(c, e)
				return
			}
			summary := []gin.H{}
			canWaive := wallet.Balance.Sign() > 0 && wallet.Held.IsZero()
			if wallet.Balance.Sign() > 0 {
				summary = append(summary, gin.H{"label": "剩余支付余额", "value": wallet.Balance.String(), "unit": "MONEY"})
			}
			for _, check := range closureChecks {
				state := "待处理"
				if check.Ready {
					state = "已满足"
				} else if check.Code != "money_balance" {
					canWaive = false
				}
				summary = append(summary, gin.H{"label": check.Description, "value": state})
			}
			if canWaive {
				accountRow["allowed_actions"] = append(actions, "waive_balance_close")
				p["row_operations"] = append(p["row_operations"].([]operation), operation{
					Name: "waive_balance_close", Label: "放弃剩余余额并注销", Method: "POST", Path: "/api/v1/me/account/lifecycle/complete-close", IncludeVersion: true,
					Fields:       []field{defaultField("waive_balance_money", "已确认放弃的支付余额", "hidden", wallet.Balance.String())},
					Confirmation: "我同意永久放弃页面显示的全部剩余支付余额，并完成注销。该余额将无法取回。",
				})
			}
			p["summary"] = summary
		}

	default:
		if a.customerOperationsWorkspace(c, resource, p) {
			return
		}
		fail(c, 409, "capability_not_ready", "此业务正在等待必要领域配置或接线，尚不可办理", false)
		return
	}
	a.resourceResponse(c, p)
}
func (a *Application) operatorRoutes(r *gin.RouterGroup) {
	r.GET("/customer-invitation", a.channelCustomerInvitation)
	r.GET("/customer-context/:id", a.customerContext)
	r.POST("/marketing/customers/:id/kol-qualification", a.grantCustomerKOLQualification)
	r.GET("/order-context/:id", a.orderContext)
	r.POST("/order-context/:id/allocate", a.allocateOrderReceipt)
	r.GET("/refunds/:id/destination", a.staffRefundDestination)
	r.GET("/reports/financial", a.financialReport)
	r.GET("/notifications/unread-count", a.staffUnreadNotifications)
	r.GET("/notifications/notices", a.staffNotificationNotices)
	r.POST("/notifications/read-all", a.readAllStaffNotifications)
	r.GET("/references/:reference", a.references)
	r.GET("/:resource/:id/files", a.invoiceFiles)
	r.GET("/:resource/:id/files/:fileID", a.downloadInvoiceFile)
	r.GET("/evidence/:id/content", a.downloadEvidence)
	r.GET("/contracts/:id/content", a.downloadContract)
	r.POST("/invoices/:id/files", a.uploadInvoiceFile)
	r.DELETE("/invoices/:id/files/:fileID", a.deleteInvoiceFile)
	r.POST("/:resource/:id/replacement", a.replaceInvoice)
	r.POST("/mail/test", a.testMail)
	r.POST("/branding/logo", a.uploadLogo)
	r.POST("/subscription-pools/oauth/start", a.subscriptionOAuthStart)
	r.GET("/branding/assets/:id/content", a.ownLogo)
	r.GET("/:resource", a.operatorResource)
	r.POST("/:resource", a.operatorCommand)
	r.POST("/:resource/:id/:action", a.operatorRowCommand)
	r.GET("/exports/:id/download", a.downloadExport)
}
func permissionFor(resource string) string {
	switch resource {
	case "overview", "reports":
		return "reports.view"
	case "customers":
		return "customers.read"
	case "plans", "orders", "pricing":
		return "sales.manage"
	case "payments", "payment-methods", "payment-quotes", "valuations", "receipt-valuations", "evidence":
		return "payments.manage"
	case "marketing", "commissions", "gifts":
		return "marketing.manage"
	case "assets", "ledger":
		return "ledger.read"
	case "operators":
		return "organization.read"
	case "procurement", "coverage", "exits", "procurement-invoices", "contracts":
		return "cooperation.manage"
	case "branding", "channel-themes":
		return "branding.manage"
	case "domains":
		return "organization.read"
	case "staff":
		return "staff.read"
	case "business-status":
		return "business.manage"
	case "catalog", "providers", "routes", "bifrost", "subscription-pools":
		return "catalog.manage"
	case "mail":
		return "branding.manage"
	case "requests", "jobs", "supplier-costs":
		return "platform.manage"
	case "notifications", "alerts":
		return "operations.manage"
	case "exports":
		return "reports.export"
	case "invoices":
		return "invoices.manage"
	case "reconciliation":
		return "reports.view"
	case "restrictions":
		return "security.manage"
	case "withdrawals", "balance-withdrawals":
		return "withdrawals.manage"
	case "takeovers":
		return "cooperation.manage"
	case "refunds", "disputes":
		return "refunds.manage"
	}
	return ""
}
func (a *Application) staffScope(c *gin.Context, resource string) (organization.Operator, string, bool) {
	actor := subject(c).Staff.ID
	op, e := a.Organization.GetOperator(c.Request.Context(), nil, c.Param("operatorId"))
	if e != nil {
		handleError(c, e)
		return op, actor, false
	}
	if (resource == "alerts" || resource == "procurement-invoices") && op.Kind == organization.Platform {
		fail(c, 404, "not_found", "经营资源不存在", false)
		return op, actor, false
	}
	permission := permissionFor(resource)
	if permission == "" {
		fail(c, 404, "not_found", "经营资源不存在", false)
		return op, actor, false
	}
	if strings.HasPrefix(permission, "platform.") || permission == "catalog.manage" || resource == "payment-quotes" {
		if op.ID != a.Installation.OperatorID {
			fail(c, 403, "platform_required", "此能力只由平台维护", false)
			return op, actor, false
		}

	}
	e = a.Organization.RequirePermission(c.Request.Context(), nil, actor, op.ID, permission)
	if errors.Is(e, organization.ErrForbidden) && resource == "overview" && c.Request.Method == "GET" {
		e = a.Organization.RequirePermission(c.Request.Context(), nil, actor, op.ID, "reports.summary")
		if e == nil {
			c.Set("overview_summary_only", true)
		}
	}
	if resource == "notifications" && (c.Request.Method == "GET" || c.Request.Method == "POST" && c.Param("action") == "read") {
		_, e = a.Operations.UnreadNotificationCount(c.Request.Context(), actor, op.ID)
	}

	// Finance may inspect exact orders to allocate receipts, without receiving
	// permission to publish products or force delivery. Writes still use sales.manage.
	if e != nil && resource == "orders" && c.Request.Method == "GET" {
		e = a.Organization.RequirePermission(c.Request.Context(), nil, actor, op.ID, "payments.manage")
	}
	// Exit inventory stays with cooperation. Approving a supply failure needs
	// refund authority, and paying that refund needs payment authority. Retail
	// channel execution is likewise a payment action inside the refund workspace.
	if resource == "takeovers" && c.Request.Method == "GET" {
		e = a.Organization.RequireTakeoverRead(c.Request.Context(), nil, actor, op.ID)
	}
	if e != nil && resource == "refunds" {
		e = a.Organization.RequirePermission(c.Request.Context(), nil, actor, op.ID, "payments.manage")
	}
	if e != nil {
		handleError(c, e)
		return op, actor, false
	}
	return op, actor, true
}
func tagOperationPermissions(ops []operation, permission string, names ...string) []operation {
	allowed := map[string]bool{}
	for _, name := range names {
		allowed[name] = true
	}
	for i := range ops {
		if allowed[ops[i].Name] {
			ops[i].Permission = permission
		}
	}
	return ops
}
func (a *Application) permitAny(c *gin.Context, actor, operator string, permissions ...string) error {
	var last error = organization.ErrForbidden
	for _, permission := range permissions {
		last = a.Organization.RequirePermission(c.Request.Context(), nil, actor, operator, permission)
		if last == nil || !errors.Is(last, organization.ErrForbidden) {
			return last
		}
	}
	return last
}
func (a *Application) operatorResource(c *gin.Context) {
	resource := c.Param("resource")
	op, actor, ok := a.staffScope(c, resource)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	p := page(resource)
	base := "/api/v1/operators/" + op.ID + "/" + resource
	items := []any{}
	switch resource {
	case "receipt-valuations":
		a.receiptValuationsResource(c, op, actor)
		return
	case "gifts":
		a.manualGiftsResource(c, op, actor, p, base)
		return
	case "takeovers":
		a.takeoverResource(c, op, actor)
		return
	case "evidence", "assets":
		fail(c, 404, "not_found", "页面不存在", false)
		return
	case "procurement-invoices":
		a.procurementInvoicesResource(c, op, actor, p, base)
		return
	case "restrictions":
		a.restrictionsResource(c, op, actor, p, base)
		return
	case "bifrost":
		a.modelSettingsResource(c, p, base)
		return
	case "subscription-pools":
		a.subscriptionPoolsResource(c, op)
		return
	case "supplier-costs":
		a.actualCostResource(c, op, actor, p, base)
		return
	case "mail":
		a.mailResource(c, op, p, base)
		return
	case "exits":
		a.exitsResource(c, op, actor, p, base)
		return
	case "requests":
		a.platformRequestsResource(c, op, actor, p)
		return
	case "disputes":
		a.disputesResource(c, op, actor, p, base)
		return
	case "contracts":
		a.contractResource(c, op, actor, p, base)
		return
	case "procurement":
		a.procurementResource(c, op, actor, p, base)
		return
	case "customers":
		p["search_supported"], p["status_supported"] = true, true
		rows, e := a.Organization.ListCustomersInScope(ctx, nil, actor, op.ID, 51, c.Query("cursor"), c.Query("q"), c.Query("status"))
		if e != nil {
			handleError(c, e)
			return
		}
		if len(rows) > 50 {
			rows = rows[:50]
			p["next_cursor"] = rows[49].Customer.ID
		}
		for _, row := range rows {
			items = append(items, entity(row.Customer.ID, row.Customer.Status, row.Ownership.Version, gin.H{"email": row.Email, "email_verified": row.EmailVerified, "name": row.Customer.DisplayName, "registered_at": row.Customer.RegisteredAt, "ownership_version": row.Ownership.Version}))
		}
		p["columns"] = []gin.H{col("email", "邮箱", "text"), col("name", "名称", "text"), col("registered_at", "注册", "datetime")}
	case "plans":
		monetary, e := ledger.GetMonetary(ctx, a.DB)
		if e != nil {
			handleError(c, e)
			return
		}
		rows := []commerce.Package{}
		e = a.DB.WithContext(ctx).Table("commerce_packages").Where("operator_id=?", op.ID).Order("arbitrary_amount DESC,created_at,id").Find(&rows).Error
		if e != nil {
			handleError(c, e)
			return
		}
		for _, row := range rows {
			v := values(row)
			if row.SourceOperatorID != nil {
				source, e := a.Organization.GetOperator(ctx, nil, *row.SourceOperatorID)
				if e != nil {
					handleError(c, e)
					return
				}
				v["source_operator_name"] = source.Name
			}
			ver := int64(0)
			if row.CurrentQuoteID != nil {
				q, e := a.Commerce.GetQuote(ctx, nil, *row.CurrentQuoteID)
				if e != nil {
					handleError(c, e)
					return
				}
				for k, value := range values(q) {
					v[k] = value
				}
				if row.ArbitraryAmount {
					delete(v, "price_money")
					delete(v, "paid_atg")
				}
				if monetary.Status == "locked" && !q.PurchaseAmountMatches(monetary.Snapshot()) {
					v["purchase_amount_out_of_date"] = true
				}
				ver = q.Version
			}
			items = append(items, entity(row.ID, "configured", ver, v))
		}
		p["columns"] = []gin.H{col("name", "名称", "text"), col("price_money", "价格", "money"), col("paid_atg", "购买", "atg"), col("gift_atg", "赠送", "atg"), col("period", "有效期", "text"), col("terms_summary", "服务约定", "text"), col("new_purchase_enabled", "新购", "boolean"), col("renewal_enabled", "续费", "boolean")}
		p["operations"] = []operation{{Name: "publish", Label: "创建套餐", Method: "POST", Path: base, Description: "填写售价、赠送额度和有效期。购买额度按售价和全系统 ATG 基础比例自动计算。保存即发布，已有订单按成交时条款履约。", Fields: []field{jsonField("")}}}
	case "orders":
		p["search_supported"], p["status_supported"] = true, true
		rows, e := a.salesOrders(ctx, op.ID, c.Query("cursor"), c.Query("q"), c.Query("status"), 51, false)
		if e != nil {
			handleError(c, e)
			return
		}
		if len(rows) > 50 {
			rows = rows[:50]
			p["next_cursor"] = rows[49].cursor()
		}
		for _, row := range rows {
			items = append(items, row.row())
		}
		p["columns"] = []gin.H{col("kind", "业务类型", "text"), col("counterparty_name", "客户或采购方", "text"), col("due_money", "应付", "money"), col("external_allocated_money", "外部已分配", "money"), col("paid_atg", "购买权益", "atg"), col("created_at", "创建", "datetime")}
		p["row_operations"] = []operation{{Name: "fulfill", Label: "重试交付", Permission: "sales.manage", Method: "POST", Path: base + "/{id}/fulfill", Fields: []field{}, Confirmation: "核实原订单资金、覆盖及资格后重试，不能跳过付款条件。"}}
		p["row_operations"] = append(p["row_operations"].([]operation), operation{Name: "fulfill_supply", Label: "重试供货交付", Permission: "payments.manage", Method: "POST", Path: base + "/{id}/fulfill_supply", Fields: []field{}})
	case "payment-quotes":
		a.paymentQuoteSettingsResource(c, op, p, base)
		return
	case "payment-methods":
		a.paymentMethodRules(c, op, p, base)
		return
	case "payments":
		if c.Query("view") == "kvoucher-review" {
			a.kvoucherReviewResource(c, op.ID, actor, base, p)
			return
		}
		p["search_supported"], p["status_supported"] = true, true
		rows, e := a.Commerce.OperatorReceipts(ctx, nil, op.ID, c.Query("cursor"), 51, c.Query("q"), c.Query("status"))
		if e != nil {
			handleError(c, e)
			return
		}
		if len(rows) > 50 {
			rows = rows[:50]
			p["next_cursor"] = rows[49].ID
		}
		windows, e := a.operatorReceiptOrderWindows(ctx, op.ID, rows)
		if e != nil {
			handleError(c, e)
			return
		}
		for _, row := range rows {
			item := entity(row.ID, row.FeeStatus, 1, row)
			late := row.VerifiedOrderID != nil && windows[*row.VerifiedOrderID].needsLatePaymentReview(row)
			if late {
				item["values"].(gin.H)["receipt_review_status"] = "late_payment_review"
			}
			actions := []string{}
			if row.AllocatedMoney.IsZero() && !late {
				actions = append(actions, "allocate")
			}
			item["allowed_actions"] = actions
			items = append(items, item)
		}
		p["columns"] = []gin.H{col("id", "收款", "text"), col("verified_order_id", "原订单", "text"), col("receipt_review_status", "办理状态", "status"), col("provider", "通道", "text"), col("gross_money", "关联订单金额（含经营方手续费）", "money"), col("payment_fee_money", "已收支付手续费", "money"), col("fee_money", "己方收款手续费", "money"), col("received_amount", "实际到账金额", "text"), col("received_currency", "实际到账币种", "text"), col("allocated_money", "已分配", "money"), col("paid_at", "实际付款时间", "datetime")}
		p["operations"] = []operation{{Name: "receipt", Label: "登记人工核实收款", Method: "POST", Path: base, Fields: []field{jsonField("provider、provider_receipt_id、gross_money、currency、original_amount、recipient_reference、payer_reference、verification_evidence、paid_at 等原始事实。")}}}
		p["row_operations"] = []operation{{Name: "allocate", Label: "关联原订单", Method: "POST", Path: base + "/{id}/allocate", Fields: []field{f("order_id", "原订单", "text")}, Description: "整笔收款关联一个金额一致的订单，足额后自动交付。"}}
	case "valuations":
		fail(c, 404, "not_found", "汇率配置已移除", false)
		return
	case "ledger":
		p["views"] = []gin.H{{"value": "accounts", "label": "资产账户"}, {"value": "journals", "label": "记账流水"}}
		p["description"] = "资产账户列出每个主体名下的余额和占用。记账流水列出改变这些余额的入账记录。收款、退款和提现在各自的办理页处理，不在这里办理。"
		if c.Query("view") == "journals" {
			a.ledgerJournalsResource(c, op, p)
			return
		}
		if c.Query("view") != "" && c.Query("view") != "accounts" {
			handleError(c, organization.ErrInvalidInput)
			return
		}
		a.ledgerAccountsResource(c, op, p)
		return
	case "operators":
		rows, e := a.Organization.Children(ctx, nil, op.ID)
		if e != nil {
			handleError(c, e)
			return
		}
		childIDs := make([]string, 0, len(rows))
		for _, row := range rows {
			childIDs = append(childIDs, row.ID)
		}
		owned := map[string]bool{}
		if len(childIDs) > 0 {
			var existing []struct{ OperatorID string }
			if e := a.DB.WithContext(ctx).Table("organization_staff_memberships").Select("DISTINCT operator_id").Where("operator_id IN ? AND role='owner'", childIDs).Scan(&existing).Error; e != nil {
				handleError(c, e)
				return
			}
			for _, membership := range existing {
				owned[membership.OperatorID] = true
			}
		}
		for _, row := range rows {
			item := entity(row.ID, row.Lifecycle, 1, row)
			item["allowed_actions"] = []string{}
			if !owned[row.ID] && row.Lifecycle != "exiting" && row.Lifecycle != "terminated" {
				item["allowed_actions"] = []string{"invite_owner"}
			}
			items = append(items, item)
		}
		p["columns"] = []gin.H{col("name", "经营方", "text"), col("kind", "类型", "text"), col("legal_name", "经营主体", "text"), col("brand_id", "品牌", "text")}
		p["operations"] = []operation{{Name: "create", Label: "建立 OEM / 渠道", Method: "POST", Path: base, Fields: []field{jsonField("合作类型、经营方名称、实际经营主体；OEM 另填品牌名称。可选合作约定、退出规则和合同。供货关系随创建生效，营业项目仍须单独开放。")}}}
		if op.Kind == organization.OEM {
			create := p["operations"].([]operation)[0]
			create.Label = "建立直属渠道"
			fields := businessFields(create)
			create.Fields = []field{}
			for _, input := range fields {
				if input.Name == "brand_name" || input.Name == "api_base_url" {
					continue
				}
				if input.Name == "kind" {
					input = defaultField("kind", "合作类型", "hidden", "channel")
				}
				create.Fields = append(create.Fields, input)
			}
			p["operations"] = []operation{create}
		} else if op.Kind == organization.Channel {
			p["operations"] = []operation{}
		}
		p["row_operations"] = []operation{{Name: "invite_owner", Label: "开通首位负责人", Method: "POST", Path: base + "/{id}/invite_owner", Fields: ownerAccessFields(true), Description: "为直属经营方开通首位负责人。可手动交付登录信息或发送邮件邀请；已有账号须本人接受邀请。重新邀请后，上一封未接受的邀请失效。"}}
	case "coverage":
		a.coverageResource(c, op, base, p)
		return
	case "marketing":
		a.marketingResource(c, op, actor, base, p)
		return
	case "commissions":
		p["search_supported"], p["status_supported"] = false, false
		policy, e := a.Incentives.CurrentPolicy(ctx, nil, op.ID)
		if e != nil && !errors.Is(e, incentives.ErrNotReady) {
			handleError(c, e)
			return
		}
		withdrawal, withdrawalErr := a.Incentives.CurrentWithdrawalPolicy(ctx, nil, op.ID)
		if withdrawalErr != nil && !errors.Is(withdrawalErr, incentives.ErrNotReady) {
			handleError(c, withdrawalErr)
			return
		}
		if e == nil {
			shown := values(policy)
			shown["threshold_money"] = policy.QualificationThreshold()
			delete(shown, "direct_rate")
			delete(shown, "indirect_rate")
			shown["direct_percent"] = ratePercentage(policy.DirectRate)
			shown["indirect_percent"] = ratePercentage(policy.IndirectRate)
			shown["confirmation_days"] = policyDays(policy.ConfirmationSeconds)
			shown["reward_validity_days"] = policyDays(policy.RewardValiditySeconds)
			if withdrawalErr == nil {
				shown["minimum_money"] = withdrawal.MinimumMoney
			}
			items = append(items, entity(policy.ID, "effective", policy.Version, shown))
		}
		fields := businessFields(operation{Path: base, Fields: []field{jsonField("threshold_money、direct_percent、indirect_percent、confirmation_days、invitee_atg、inviter_atg、reward_validity_days、kol_cross_activity_limit、minimum_money、expected_version")}})
		if withdrawalErr == nil {
			for i := range fields {
				if fields[i].Name == "minimum_money" {
					fields[i].Default = withdrawal.MinimumMoney
				}
			}
		}
		p["columns"] = []gin.H{col("threshold_money", "资格门槛", "money"), col("direct_percent", "直接邀请佣金 %", "decimal"), col("indirect_percent", "间接邀请佣金 %", "decimal"), col("confirmation_days", "确认等待天数", "text"), col("reward_validity_days", "注册奖励有效天数", "text"), col("invitee_atg", "受邀奖励", "atg"), col("inviter_atg", "邀请奖励", "atg"), col("kol_cross_activity_limit", "同一 KOL 跨活动每人限次", "text"), col("minimum_money", "佣金最低提现 结算币种", "money")}
		p["operations"] = []operation{{Name: "policy", Label: "设置邀请与分佣规则", Method: "POST", Path: base, Fields: fields, Description: "注册赠送、资格门槛、两级佣金和佣金最低提现额度在此统一设置。比例填写百分数，例如 15 表示 15%。提现手续费由申请人承担，审批为单人。提高门槛不影响已取得的资格，已有订单保留成交规则。"}}
	case "business-status":
		row, e := a.Organization.GetBusinessStatus(ctx, nil, op.ID)
		if e != nil {
			handleError(c, e)
			return
		}
		v := values(row)
		readiness := []gin.H{}
		destinations := map[string]string{"verification_mail": "mail", "reward_coverage": "coverage", "package": "plans", "payment": "payment-methods", "catalog_pricing": "pricing", "coverage": "coverage"}
		for _, feature := range []organization.BusinessFeature{organization.Registration, organization.NewPurchase, organization.Renewal, organization.ModelUsage, organization.Activity, organization.Settlement} {
			requirements, err := a.Check(ctx, nil, op, feature)
			if err != nil {
				handleError(c, err)
				return
			}
			checks := []gin.H{}
			for _, requirement := range requirements {
				resource := destinations[requirement.Code]
				hint := ""
				if requirement.Code == "monetary_foundation" {
					resource = "business-status"
					if op.Kind != organization.Platform {
						resource = ""
						hint = "等待平台负责人完成清算币种和 ATG 基础比例设置并生效。"
					}
				}
				if requirement.Code == "verification_mail" && op.Kind == organization.Channel {
					resource = ""
					hint = "等待所属品牌方配置可用的邮件服务。"
				}
				checks = append(checks, gin.H{"code": requirement.Code, "description": requirement.Description, "ready": requirement.Ready, "resource": resource, "action_hint": hint})
			}
			readiness = append(readiness, gin.H{"feature": feature, "requirements": checks})
		}
		v["readiness"] = readiness
		history, e := a.businessSettingHistory(c, op.ID)
		if e != nil {
			handleError(c, e)
			return
		}
		v["change_history"] = history
		items = append(items, entity(op.ID, op.Lifecycle, row.Version, v))
		p["columns"] = []gin.H{col("registration", "注册", "boolean"), col("new_purchase", "新购", "boolean"), col("renewal", "续费", "boolean"), col("model_usage", "调用", "boolean"), col("activity", "营销", "boolean"), col("settlement", "结算", "boolean")}
		p["search_supported"], p["status_supported"] = false, false
		p["operations"] = []operation{{Name: "set", Label: "调整营业开关", Method: "POST", Path: base, Fields: []field{jsonField("feature(registration/new_purchase/renewal/model_usage/activity/settlement)、enabled、expected_version；只有通过真实依赖检查才会开放。")}}}
	case "branding", "channel-themes":
		a.brandingResource(c, op, actor, resource, base, p)
		return
	case "jobs":
		a.jobsResource(c, p, base)
		return
	case "domains":
		a.domainResource(c, op, actor, p, base)
		return
	case "staff":
		rows, e := a.Organization.ListMemberships(ctx, nil, actor, op.ID)
		if e != nil {
			handleError(c, e)
			return
		}
		membershipIDs, staffIDs := make([]string, 0, len(rows)), make([]string, 0, len(rows))
		for _, row := range rows {
			membershipIDs = append(membershipIDs, row.ID)
			staffIDs = append(staffIDs, row.StaffID)
		}
		details, e := a.staffMembershipDetails(ctx, op.ID, membershipIDs, staffIDs)
		if e != nil {
			handleError(c, e)
			return
		}
		for _, row := range rows {
			person := details.people[row.StaffID]
			v := values(row)
			v["display_name"], v["email"] = person.DisplayName, person.Email
			v["grants"] = strings.Join(details.grants[row.ID], ",")
			v["change_history"] = append([]settingChange{}, details.history[row.StaffID]...)
			items = append(items, entity(row.ID, row.Status, 1, v))
		}
		p["columns"] = []gin.H{col("display_name", "人员", "text"), col("email", "邮箱", "text"), col("role", "角色", "text"), col("status", "状态", "status")}
		grants, e := a.staffGrantField(c, actor, op)
		if e != nil {
			handleError(c, e)
			return
		}
		p["row_operations"] = []operation{{Name: "membership", Label: "调整当前成员角色", Method: "POST", Path: base + "/{id}/membership", Fields: []field{selectField("role", "角色", "owner|负责人", "operations|运营", "finance|财务", "support|客服", "readonly|只读", "custom|明确自定义"), selectField("status", "成员状态", "active|启用", "suspended|停用"), grants}, Confirmation: "仅调整当前经营方成员；最后一位负责人不能被移除。"}}
		p["operations"] = []operation{{Name: "invite", Label: "开通或邀请经营人员", Method: "POST", Path: base, Fields: ownerAccessFields(false), Description: "为新账号设置初始密码并手动交付，或选择邮件邀请。已有账号保留原密码，由本人接受邀请加入当前经营方。"}}
	case "refunds":
		a.refundStaffResource(c, op, actor, p, base)
		return
	case "withdrawals":
		a.withdrawalStaffResource(c, op, actor, p, base, "commission")
		return
	case "balance-withdrawals":
		a.withdrawalStaffResource(c, op, actor, p, base, "balance")
		return
	case "catalog", "providers", "routes", "pricing":
		if a.catalogResource(c, op, actor, resource, p, base) {
			return
		}
	default:
		if a.operatorOperationsResource(c, op, actor, resource, p, base) {
			return
		}
		fail(c, 409, "capability_not_ready", "此业务尚未完成必要配置或应用接线", false)
		return
	}
	p["items"] = items
	a.resourceResponse(c, p)
}

func ownerAccessFields(owner bool) []field {
	mode := selectField("delivery_mode", "开通方式", "manual|手动开通并交付", "email|发送邮件邀请")
	mode.Default = "manual"
	password := optional("initial_password", "新账号初始密码", "password")
	password.VisibleWhen = &fieldVisibility{Field: "delivery_mode", Values: []string{"manual"}}
	role := selectField("role", "角色", "owner|负责人", "operations|运营", "finance|财务", "support|客服", "readonly|只读")
	if owner {
		role = defaultField("role", "角色", "hidden", "owner")
	}
	return []field{mode, f("email", "登录邮箱", "email"), optional("display_name", "人员姓名", "text"), password, role}
}
