package portal

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/gin-gonic/gin"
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
	DetailOnly                            bool
}

func (o operation) MarshalJSON() ([]byte, error) {
	out := gin.H{"name": o.Name, "label": o.Label, "method": o.Method, "path": o.Path, "fields": businessFields(o), "description": o.Description, "confirmation": o.Confirmation, "permission": o.Permission, "include_version": o.IncludeVersion}
	if o.DetailOnly {
		out["detail_only"] = true
	}
	return json.Marshal(out)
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
func (a *Application) customerWorkspace(c *gin.Context) {
	id := subject(c)
	ctx := c.Request.Context()
	op, customer := id.Customer.Ownership.OperatorID, id.Customer.Customer.ID
	resource := c.Param("resource")
	p := page(resource)
	switch resource {
	case "credit-sources":
		at, beforeID, e := organization.ParseAuditCursor(c.Query("cursor"))
		if e != nil {
			handleError(c, e)
			return
		}
		rows, e := a.Ledger.CreditMovements(ctx, nil, customer, at, beforeID, ledger.MovementFilter{Direction: c.Query("direction"), Wallet: c.Query("wallet"), EntryID: c.Query("record")}, 51)
		if e != nil {
			handleError(c, e)
			return
		}
		items := []any{}
		events := make([]organization.AuditEvent, len(rows))
		for i, g := range rows {
			if i < 50 {
				items = append(items, entity(g.ID, "", 1, g))
			}
			events[i] = organization.AuditEvent{ID: g.ID, CreatedAt: g.CreatedAt}
		}
		p["title"] = "ATG 余额明细"
		p["description"] = "按时间查看普通余额和外部余额的每笔变动。"
		p["items"] = items
		if len(events) > 50 {
			p["next_cursor"] = organization.NextAuditCursor(events[:50], 50)
		}
		p["columns"] = []gin.H{col("created_at", "时间", "datetime"), col("wallet", "账户", "text"), col("kind", "变动类型", "text"), col("amount_atg", "变动 ATG", "atg"), col("balance_after_atg", "变动后余额", "atg"), col("order_id", "来源订单", "text"), col("request_id", "请求编号", "text")}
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
		if a.Config.Casdoor.enabled() {
			p["operations"] = []operation{}
		}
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
		waiver := field{Name: "waiver_evidence", Label: "本人明确放弃剩余购买、赠送和外部 ATG 的确认（可选）", Kind: "textarea", Help: "留空会保留全部 ATG。填写表示本人明确放弃剩余 ATG。"}
		p["row_operations"] = []operation{{Name: "stop", Label: "停止使用服务", Method: "POST", Path: "/api/v1/me/account/lifecycle/stop", IncludeVersion: true, Fields: []field{optional("evidence", "补充说明（可选）", "textarea")}, Confirmation: "停用所有模型 Key，保留 ATG、推广资格和佣金。恢复使用后需手动重新启用 Key。"}, {Name: "resume", Label: "恢复使用", Method: "POST", Path: "/api/v1/me/account/lifecycle/resume", IncludeVersion: true, Fields: []field{optional("evidence", "补充说明（可选）", "textarea")}}, {Name: "begin_close", Label: "开始注销清算", Method: "POST", Path: "/api/v1/me/account/lifecycle/begin-close", IncludeVersion: true, Fields: []field{optional("evidence", "补充说明（可选）", "textarea"), waiver}, Confirmation: "注销前须处理未完成的订单和收款，结清佣金。开始注销后将停止模型调用和后续分佣。"}, {Name: "complete_close", Label: "核实清算并完成注销", Method: "POST", Path: "/api/v1/me/account/lifecycle/complete-close", IncludeVersion: true, Fields: []field{optional("evidence", "补充说明（可选）", "textarea")}, Confirmation: "完成后撤销登录凭据。服务器逐项校验清算，不能通过点击抹去未结资产。"}}

		rowOps := p["row_operations"].([]operation)
		rowOps = append(rowOps, operation{Name: "waive", Label: "本人明确放弃剩余ATG", Method: "POST", Path: "/api/v1/me/account/waive-credits", IncludeVersion: true, Fields: []field{f("waiver_evidence", "本人明确放弃购买、赠送和外部 ATG 的确认", "textarea")}, Confirmation: "仅注销清算中可执行。将撤销全部未使用的购买、赠送和外部 ATG。系统保留本次放弃的记录。"})
		p["row_operations"] = rowOps
		if customerState == "closing" {
			var closureChecks []organization.Requirement
			if e := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				var err error
				closureChecks, err = a.CheckClose(ctx, tx, organization.CustomerLifecycleInput{CustomerID: customer, OperatorID: op, ActorID: customer})
				return err
			}); e != nil {
				handleError(c, e)
				return
			}
			summary := []gin.H{}
			for _, check := range closureChecks {
				state := "待处理"
				if check.Ready {
					state = "已满足"
				}
				summary = append(summary, gin.H{"label": check.Description, "value": state})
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
	a.operatorATGRoutes(r)
	r.GET("/supplier-model-directory", a.supplierModelDirectory)
	r.POST("/supplier-model-batches", a.saveSupplierModelBatch)
	r.POST("/public-model-batches", a.createPublicModelBatch)
	r.GET("/model-pools", a.modelPools)
	r.POST("/model-pools", a.saveModelPool)
	r.POST("/model-group-content", a.editPoolContent)
	r.GET("/model-pools/:poolId", a.modelPools)
	r.DELETE("/model-pools/:poolId", a.deleteModelPool)
	r.POST("/model-pools/:poolId/copy", a.copyModelPool)
	r.GET("/model-pools/:poolId/models", a.modelPoolModels)
	r.POST("/model-pools/:poolId/listing", a.setPoolListing)
	r.POST("/model-pools/:poolId/authorization", a.setPoolAuthorization)
	r.GET("/supplier-connections", a.supplierConnections)
	r.POST("/supplier-connections", a.saveSupplierConnection)
	r.GET("/supplier-connections/:connectionId/delete-preview", a.previewSupplierConnectionDeletion)
	r.POST("/supplier-connections/:connectionId/delete", a.deleteSupplierConnection)
	r.GET("/supplier-connections/:connectionId/models", a.supplierConnectionModels)
	r.POST("/supplier-connections/:connectionId/models", a.addSupplierConnectionModels)
	r.POST("/supplier-connections/:connectionId/discover", a.discoverSupplierConnection)
	r.POST("/supplier-connections/:connectionId/verify", a.verifySupplierConnection)
	r.GET("/customer-invitation", a.channelCustomerInvitation)
	r.GET("/customer-context/:id", a.customerContext)
	r.POST("/marketing/customers/:id/kol-qualification", a.grantCustomerKOLQualification)
	r.GET("/reports/financial", a.financialReport)
	r.GET("/reports/calls", a.operatorCalls)
	r.GET("/reports/supplier-quality", a.supplierQuality)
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
	r.GET("/branding/assets/:id/content", a.ownLogo)
	r.GET("/:resource", a.operatorResource)
	r.POST("/:resource", a.operatorCommand)
	r.POST("/:resource/:id/:action", a.operatorRowCommand)
	r.POST("/exports/preview", a.previewExport)
	r.GET("/exports/:id/download", a.downloadExport)
}
func permissionFor(resource string) string {
	switch resource {
	case "overview", "reports":
		return "reports.view"
	case "customers", "calls":
		return "customers.read"
	case "orders", "pricing":
		return "sales.manage"
	case "payments", "evidence":
		return "payments.manage"
	case "marketing", "commissions", "gifts":
		return "marketing.manage"
	case "assets", "ledger":
		return "ledger.read"
	case "operators":
		return "organization.read"
	case "procurement", "procurement-invoices", "exits", "contracts":
		return "cooperation.manage"
	case "branding", "channel-themes":
		return "branding.manage"
	case "domains":
		return "organization.read"
	case "staff":
		return "staff.read"
	case "business-status":
		return "business.manage"
	case "catalog", "providers", "routes", "bifrost":
		return "catalog.manage"
	case "mail":
		return "branding.manage"
	case "requests", "jobs", "supplier-costs":
		return "platform.manage"
	case "notifications":
		return "operations.manage"
	case "exports":
		return "reports.export"
	case "invoices":
		return "invoices.manage"
	case "restrictions":
		return "security.manage"
	case "withdrawals":
		return "withdrawals.manage"
	case "takeovers":
		return "cooperation.manage"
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
	permission := permissionFor(resource)
	if permission == "" || resource == "procurement-invoices" && op.Kind == organization.Platform {
		fail(c, 404, "not_found", "经营资源不存在", false)
		return op, actor, false
	}
	if strings.HasPrefix(permission, "platform.") || permission == "catalog.manage" {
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
	if e != nil && (resource == "orders" || resource == "procurement" || resource == "calls") && c.Request.Method == "GET" {
		e = a.Organization.RequirePermission(c.Request.Context(), nil, actor, op.ID, "payments.manage")
	}
	if resource == "takeovers" && c.Request.Method == "GET" {
		e = a.Organization.RequireTakeoverRead(c.Request.Context(), nil, actor, op.ID)
	}
	if e != nil {
		handleError(c, e)
		return op, actor, false
	}
	return op, actor, true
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
	case "takeovers":
		a.takeoverResource(c, op, actor)
		return
	case "evidence", "assets":
		fail(c, 404, "not_found", "页面不存在", false)
		return
	case "restrictions":
		a.restrictionsResource(c, op, actor, p, base)
		return
	case "bifrost":
		a.modelSettingsResource(c, p, base)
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
	case "procurement-invoices":
		a.procurementInvoicesResource(c, op, actor, p, base)
		return
	case "contracts":
		a.contractResource(c, op, actor, p, base)
		return
	case "customers":
		p["search_supported"], p["status_supported"] = true, true
		rows, next, e := a.customerDirectory(ctx, actor, op.ID, c.Query("q"), c.Query("status"), c.Query("cursor"), 50, false)
		if e != nil {
			handleError(c, e)
			return
		}
		if next != "" {
			p["next_cursor"] = next
		}
		external := false
		for _, row := range rows {
			external = external || row.ExternalUserID != ""
			items = append(items, entity(row.ID, row.Status, row.Version, gin.H{"email": row.Email, "email_verified": row.EmailVerified, "name": row.DisplayName, "external_user_id": row.ExternalUserID, "registered_at": row.RegisteredAt, "ownership_version": row.Version}))
		}
		cols := []gin.H{col("name", "名称", "text"), col("email", "邮箱", "text")}
		if external {
			cols = append(cols, col("external_user_id", "外部用户 ID", "text"))
		}
		p["columns"] = append(cols, col("registered_at", "注册", "datetime"))
	case "ledger":
		p["views"] = []gin.H{{"value": "accounts", "label": "资产账户"}, {"value": "journals", "label": "记账流水"}}
		p["description"] = "查看 ATG 账户、预留和记账流水。"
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
		p["row_operations"] = []operation{a.staffInviteOperation(true, base+"/{id}/invite_owner")}
	case "business-status":
		row, e := a.Organization.GetBusinessStatus(ctx, nil, op.ID)
		if e != nil {
			handleError(c, e)
			return
		}
		v := values(row)
		readiness := []gin.H{}
		destinations := map[string]string{"verification_mail": "mail", "reward_coverage": "procurement", "payment": "sales", "catalog_pricing": "pricing", "inventory": "procurement"}
		features := []organization.BusinessFeature{organization.Registration, organization.NewPurchase, organization.ModelUsage, organization.Activity}
		if op.Kind == organization.Platform {
			features = []organization.BusinessFeature{organization.ModelUsage}
		}
		for _, feature := range features {
			requirements, err := a.Check(ctx, nil, op, feature)
			if err != nil {
				handleError(c, err)
				return
			}
			checks := []gin.H{}
			for _, requirement := range requirements {
				resource := destinations[requirement.Code]
				hint := ""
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
		p["columns"] = []gin.H{col("registration", "注册", "boolean"), col("new_purchase", "购买 ATG", "boolean"), col("model_usage", "调用", "boolean"), col("activity", "营销", "boolean"), col("settlement", "结算", "boolean")}
		p["search_supported"], p["status_supported"] = false, false
		p["operations"] = []operation{{Name: "set", Label: "调整营业开关", Method: "POST", Path: base, Fields: []field{jsonField("营业开关")}}}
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
		p["operations"] = []operation{a.staffInviteOperation(false, base)}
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

func (a *Application) staffInviteOperation(owner bool, path string) operation {
	op := operation{Name: "invite", Label: "开通或邀请经营人员", Method: "POST", Path: path, Description: "为新账号设置初始密码并手动交付，或选择邮件邀请。已有账号保留原密码，由本人接受邀请加入当前经营方。"}
	if owner {
		op.Name, op.Label, op.Description = "invite_owner", "开通首位负责人", "为直属经营方开通首位负责人。可手动交付登录信息或发送邮件邀请；已有账号须本人接受邀请。重新邀请后，上一封未接受的邀请失效。"
	}
	mode := selectField("delivery_mode", "开通方式", "manual|手动开通并交付", "email|发送邮件邀请")
	mode.Default = "manual"
	password := optional("initial_password", "新账号初始密码", "password")
	password.VisibleWhen = &fieldVisibility{Field: "delivery_mode", Values: []string{"manual"}}
	role := selectField("role", "角色", "owner|负责人", "operations|运营", "finance|财务", "support|客服", "readonly|只读")
	if owner {
		role = defaultField("role", "角色", "hidden", "owner")
	}
	if a.Config.Casdoor.enabled() {
		op.Fields = []field{f("email", "登录邮箱", "email"), role}
		op.Description = "受邀人须通过邮件链接使用 Casdoor 接受邀请。"
	} else {
		op.Fields = []field{mode, f("email", "登录邮箱", "email"), optional("display_name", "人员姓名", "text"), password, role}
	}
	return op
}
