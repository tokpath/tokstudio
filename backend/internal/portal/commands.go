package portal

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/branding"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func decodeConfiguration(c *gin.Context) (json.RawMessage, bool) {
	var raw json.RawMessage
	if !body(c, &raw) {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		fail(c, 400, "invalid_configuration", "请输入业务字段", false)
		return nil, false
	}
	if value, ok := fields["configuration"]; ok {
		if len(fields) != 1 || !json.Valid(value) {
			fail(c, 400, "invalid_configuration", "配置内容格式错误", false)
			return nil, false
		}
		return value, true
	}
	return raw, true
}

func (a *Application) operatorCommand(c *gin.Context) {
	resource := c.Param("resource")
	op, actor, ok := a.staffScope(c, resource)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	if resource == "procurement-invoices" {
		a.procurementInvoicesCommand(c, op, actor)
		return
	}
	if resource == "contracts" {
		a.uploadContract(c, op, actor)
		return
	}
	if resource == "evidence" {
		a.uploadEvidence(c, op, actor)
		return
	}
	if resource == "restrictions" {
		a.restrictionsCommand(c, op, actor)
		return
	}
	if resource == "bifrost" {
		a.modelSettingsCommand(c, op, actor)
		return
	}
	if resource == "supplier-costs" {
		a.actualCostCommand(c, op, actor)
		return
	}
	if resource == "mail" {
		a.mailCommand(c, op)
		return
	}
	if resource == "exits" {
		a.exitsCommand(c, op, actor)
		return
	}
	if resource == "takeovers" {
		a.takeoverCommand(c, op, actor)
		return
	}
	if a.operatorOperationsCommand(c, op, actor, resource) {
		return
	}
	if resource == "staff" {
		a.inviteStaff(c, op, actor, false)
		return
	}
	if resource == "domains" {
		a.domainRequest(c, op, actor)
		return
	}
	config, ok := decodeConfiguration(c)
	if !ok {
		return
	}
	raw, e := a.command(c, "operator:"+op.ID+":"+resource+":"+c.Query("target_operator_id"), config, func(tx *gorm.DB) (any, error) {
		switch resource {
		case "operators":
			var in struct {
				Kind                              organization.OperatorKind `json:"kind"`
				Name, LegalName, BrandName        string
				SupplyTerms, ContractAttachmentID string
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(config, &fields) != nil {
				return nil, organization.ErrInvalidInput
			}
			_ = json.Unmarshal(fields["kind"], &in.Kind)
			_ = json.Unmarshal(fields["name"], &in.Name)
			_ = json.Unmarshal(fields["legal_name"], &in.LegalName)
			_ = json.Unmarshal(fields["brand_name"], &in.BrandName)
			_ = json.Unmarshal(fields["supply_terms"], &in.SupplyTerms)
			_ = json.Unmarshal(fields["contract_attachment_id"], &in.ContractAttachmentID)
			out, e := a.Organization.CreateOperator(ctx, tx, organization.CreateOperatorInput{ActorStaffID: actor, ParentOperatorID: op.ID, Kind: in.Kind, Name: in.Name, LegalName: in.LegalName, BrandName: in.BrandName, SupplyTerms: in.SupplyTerms, ContractAttachmentID: in.ContractAttachmentID})
			return gin.H{"id": out.Operator.ID, "status": "configured", "message": "经营方已建立。请邀请首位负责人，再办理供货和模型池授权。"}, e
		case "branding", "channel-themes":
			if (resource == "channel-themes") != (op.Kind == organization.Channel) {
				return nil, organization.ErrForbidden
			}
			target := op
			if targetErr := ownAppearanceTarget(c, op); targetErr != nil {
				return nil, targetErr
			}
			var in struct {
				ExpectedVersion int64                   `json:"expected_version"`
				Values          branding.ThemeOverrides `json:"values"`
			}
			if json.Unmarshal(config, &in) != nil {
				return nil, branding.ErrInvalidInput
			}
			input := branding.SetThemeInput{ActorStaffID: actor, TargetID: target.ID, ExpectedVersion: in.ExpectedVersion, Values: in.Values}
			var out branding.ThemeConfig
			var e error
			if target.Kind == organization.Channel {
				out, e = a.Branding.SetChannelTheme(ctx, tx, input)
			} else {
				input.TargetID = target.BrandID
				out, e = a.Branding.SetBrandTheme(ctx, tx, input)
			}
			return gin.H{"id": target.ID, "status": "updated", "version": out.Version}, e
		case "business-status":
			var in struct {
				Feature         organization.BusinessFeature `json:"feature"`
				Enabled         bool                         `json:"enabled"`
				ExpectedVersion int64                        `json:"expected_version"`
				Evidence        string                       `json:"evidence_reference"`
			}
			if json.Unmarshal(config, &in) != nil {
				return nil, organization.ErrInvalidInput
			}
			if strings.TrimSpace(in.Evidence) == "" {
				in.Evidence = "business settings: " + string(in.Feature)
			}
			if in.Feature == organization.Settlement || op.Kind == organization.Platform && in.Feature != organization.ModelUsage {
				return nil, organization.ErrInvalidInput
			}
			out, e := a.Organization.SetBusinessStatus(ctx, tx, organization.SetBusinessStatusInput{ActorStaffID: actor, OperatorID: op.ID, Feature: in.Feature, Enabled: in.Enabled, ExpectedVersion: in.ExpectedVersion, EvidenceReference: in.Evidence}, a)
			return gin.H{"id": op.ID, "status": "updated", "version": out.Version}, e
		case "catalog", "providers", "routes", "pricing":
			return a.catalogCommand(ctx, tx, op, actor, resource, config)
		}
		return nil, organization.ErrInvalidInput
	})
	jsonResponse(c, raw, e)
}
func (a *Application) operatorRowCommand(c *gin.Context) {
	resource := c.Param("resource")
	scopeResource := resource
	if resource == "requests" && c.Param("action") == "correct_charge" {
		scopeResource = "payments"
	}
	op, actor, ok := a.staffScope(c, scopeResource)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	action := c.Param("action")
	if resource == "catalog" && action == "availability" {
		a.publicModelAvailability(c, op)
		return
	}
	if resource == "catalog" && (action == "archive" || action == "restore") {
		a.publicModelArchive(c, op, action == "archive")
		return
	}
	if resource == "staff" && action == "membership" {
		a.staffMembershipAction(c, op, actor)
		return
	}
	if resource == "takeovers" {
		a.takeoverAction(c, op, actor, action)
		return
	}
	if resource == "requests" && action == "correct_charge" {
		a.correctCustomerCharge(c, op, actor)
		return
	}
	if resource == "jobs" && action == "redrive" {
		a.redrive(c, op)
		return
	}

	if resource == "domains" {
		a.domainAction(c, op, actor, action)
		return
	}
	if resource == "operators" && action == "invite_owner" {
		child, e := a.Organization.GetOperator(ctx, nil, c.Param("id"))
		if e != nil {
			handleError(c, e)
			return
		}
		if child.ParentOperatorID == nil || *child.ParentOperatorID != op.ID {
			handleError(c, organization.ErrForbidden)
			return
		}
		a.inviteStaff(c, child, actor, true)
		return
	}
	if a.operatorOperationsRowCommand(c, op, actor, resource, action) {
		return
	}
	fail(c, 404, "not_found", "经营命令不存在", false)
}
func (a *Application) publicModelAvailability(c *gin.Context, op organization.Operator) {
	var in struct {
		Enabled  bool   `json:"enabled"`
		Expected uint64 `json:"expected_version"`
	}
	if !body(c, &in) {
		return
	}
	ctx := c.Request.Context()
	raw, e := a.command(c, "catalog-availability:"+op.ID+":"+c.Param("id"), in, func(tx *gorm.DB) (any, error) {
		e := a.Catalog.WithDB(tx).SetPublicModelEnabled(ctx, op.ID, c.Param("id"), in.Enabled, in.Expected)
		return commandResult(c.Param("id"), "saved"), e
	})
	jsonResponse(c, raw, e)
}

func (a *Application) catalogResource(c *gin.Context, op organization.Operator, actor, resource string, p gin.H, base string) bool {
	ctx := c.Request.Context()
	items := []any{}
	if resource == "catalog" || resource == "providers" || resource == "routes" {
		p["status_supported"] = false
	}
	switch resource {
	case "catalog":
		rows, e := a.catalogResourceModels(c, p, op.ID)
		if e != nil {
			handleError(c, e)
			return true
		}
		noticeRequired, e := a.Catalog.ModelChangeNoticeRequirements(ctx, rows)
		if e != nil {
			handleError(c, e)
			return true
		}
		for _, row := range rows {
			status := "configured"
			if row.ArchivedAt != nil {
				status = "archived"
			}
			item := entity(row.ID, status, int64(row.Version), row)
			fields := item["values"].(gin.H)
			fields["name"], fields["route_configured"] = row.CallName, len(row.RouteCapabilities) != 0
			fields["route_capabilities"] = row.RouteCapabilities
			fields["capability_effective_at_required"] = noticeRequired[row.ID]
			items = append(items, item)
		}
		openColumn := col("enabled", "开放模型", "boolean")
		openColumn["help"] = "在列表里打开后，客户才能调用。没有配置路由时不能打开。"
		p["columns"] = []gin.H{col("call_name", "公开模型标识", "text"), col("capabilities", "能力", "text"), openColumn}
		p["operations"] = []operation{{Name: "save", Label: "添加公开模型", Method: "POST", Path: base, Description: "对客户开放的能力默认跟随启用的路由。需要时可手动选择能力，或切回跟随路由。计费模板和 ATG 价格在「模型与定价」设置。", Fields: []field{jsonField("model 包含 id、capability_mode 和手动选择的 capabilities；expected_version 在 model 外传入。")}}}
	case "providers":
		rows, models, e := a.Catalog.AdminSupplierListing(ctx, op.ID)
		if e != nil {
			handleError(c, e)
			return true
		}
		labels := make(map[string]string, len(rows))
		for _, row := range rows {
			labels[row.ID] = credentialChoiceLabel(row.Name, row.ProviderID, row.Fingerprint)
			item := entity(row.ID, "configured", int64(row.Version), row)
			values := item["values"].(gin.H)
			values["record_kind"] = "credential"
			item["allowed_actions"] = []string{"credential", deleteSupplierCredentialAction}
			items = append(items, item)
		}
		for _, row := range models {
			item := entity(row.ID, "configured", int64(row.Version), row)
			values := item["values"].(gin.H)
			values["record_kind"] = "supplier_model"
			values["name"] = row.Model
			if label := labels[row.CredentialID]; label != "" {
				values["supplier_name"] = label
			}
			item["allowed_actions"] = []string{"model"}
			items = append(items, item)
		}
		p["description"] = "选择 API 密钥连接供应商模型，随后在路由配置中绑定公开模型。"
		p["columns"] = []gin.H{col("record_kind", "类型", "text"), col("name", "名称", "text"), col("supplier_name", "供应商", "text"), col("provider", "协议", "text"), col("model", "供应商模型", "text"), col("effective_base_url", "API Base URL", "text"), col("key_preview", "密钥掩码", "text"), col("capabilities", "能力", "text"), col("enabled", "启用", "boolean")}
		name := f("name", "凭据名称", "text")
		name.Help = "例如「OpenAI 生产」。以后可以只改名称，不必重新填写密钥。"
		createSecret := f("secret", "供应商密钥", "password")
		createSecret.Help = "粘贴供应商提供的密钥。保存后页面不再显示原文。"
		editSecret := optional("secret", "新的供应商密钥", "password")
		editSecret.Help = "留空表示继续使用原来的密钥。只有要更换时才填写。"
		enabled := defaultField("enabled", "启用", "boolean", true)
		version := f("expected_version", "当前版本（首次0）", "integer")
		// The credential id and provider id stay on the saved record so routes keep
		// using the same key. People do not type them.
		modelHelp := jsonField("supplier_model：凭据、协议、供应商模型名称与能力、expected_version")
		p["operations"] = []operation{{Name: "credential", Label: "添加供应商密钥", Method: "POST", Path: base, Description: "填写名称和密钥。名称用来在列表里辨认这把密钥。", Fields: []field{name, createSecret, enabled, version}}, {Name: "model", Label: "添加供应商模型", Method: "POST", Path: base, Description: "选择供应商连接、模型和能力。按量连接可选 Bifrost 参考价目。", Fields: []field{modelHelp}}}
		p["row_operations"] = []operation{
			{Name: "credential", Label: "修改密钥", Method: "POST", Path: base, Description: "可以修改名称或启用状态。密钥留空表示不更换。", Fields: []field{name, editSecret, enabled, optional("id", "凭据", "hidden"), optional("provider_id", "供应商", "hidden"), version}},
			{Name: deleteSupplierCredentialAction, Label: "删除密钥", Method: "POST", Path: "/api/v1/operators/" + op.ID + "/supplier-connections/{id}/delete", Fields: []field{}, Permission: "catalog.manage"},
			{Name: "model", Label: "编辑供应商模型", Method: "POST", Path: base, Description: "修改这个供应商模型的协议与能力。已经绑定的路由会跟着更新。", Fields: []field{modelHelp}},
		}
	case "routes":
		models, e := a.catalogResourceModels(c, p, op.ID)
		if e != nil {
			handleError(c, e)
			return true
		}
		credentials, e := a.Catalog.AdminCredentials(ctx, a.Installation.OperatorID)
		if e != nil {
			handleError(c, e)
			return true
		}
		suppliers := supplierLabels(credentials)
		for _, m := range models {
			policy, e := a.Catalog.RoutingPolicy(ctx, m.ID)
			if e != nil {
				handleError(c, e)
				return true
			}
			upstreams, e := a.Catalog.AdminUpstreams(ctx, a.Installation.OperatorID, m.ID)
			if e != nil {
				handleError(c, e)
				return true
			}
			health, _, e := a.Catalog.RouteHealth(ctx, m.ID)
			if e != nil {
				handleError(c, e)
				return true
			}
			bindings := []gin.H{}
			names := []string{}
			active, ready := 0, 0
			for _, row := range upstreams {
				state := health[row.ID]
				if row.Enabled && row.Healthy {
					active++
					if state.OpenUntil == nil || !state.OpenUntil.After(time.Now()) {
						ready++
					}
				}
				if row.Model != "" {
					names = append(names, humanJoin(row.Model, suppliers[row.CredentialID]))
				}
				bindings = append(bindings, gin.H{"id": row.ID, "supplier_model_id": row.SupplierModelID, "model": row.Model, "credential_id": row.CredentialID, "enabled": row.Enabled, "circuit": state.Circuit})
			}
			summary := "未配置可用线路"
			if ready > 0 {
				summary = "可接单"
			} else if active > 0 {
				summary = "线路暂停，等待恢复"
			}
			items = append(items, entity(m.ID, "configured", int64(policy.Version), gin.H{"public_model_id": m.ID, "pool_id": m.PoolID,
				"call_name": m.CallName, "name": m.CallName, "strategy": policy.Strategy, "supplier_models": strings.Join(names, "、"), "health_summary": summary, "bindings": bindings}))
		}
		p["description"] = "为公开模型选择供应商模型和选路策略。系统自动暂停故障线路并探测恢复，其他正常线路继续服务。"
		p["columns"] = []gin.H{col("strategy", "选路策略", "text"), col("supplier_models", "供应商模型", "text"), col("health_summary", "线路状态", "text")}
		p["operations"] = []operation{{Name: "save", Label: "配置路由", Method: "POST", Path: base, Description: "选择公开模型和供应商模型，按列表顺序或最低延迟选路。", Fields: []field{jsonField("route：public_model_id、strategy、bindings（供应商模型、启用，数组顺序即优先顺序）、expected_version")}}}
	case "pricing":
		canEditTemplates := a.canEditBillingTemplates(ctx, nil, actor, op.ID)
		var e error
		items, e = a.pricingPoolWorkspace(c, op, canEditTemplates, p)
		if e != nil {
			handleError(c, e)
			return true
		}
		p["description"] = "平台统一设置调用价格，经营方管理模型池上架与授权。"
		p["search_supported"] = true
		p["columns"] = []gin.H{col("name", "模型", "text"), col("prices", "客户当前调用价", "text"), col("status", "状态", "status")}
		listingLabel := "授权与上架"
		if op.Kind == organization.Channel {
			listingLabel = "上架与下架"
		}
		pricingOperations := []operation{
			{Name: "model_pricing", Label: "编辑计费与价格", Method: "POST", Path: base, Permission: "sales.manage", Description: "可同时发布计费模板和调用价。", Fields: []field{jsonField("action:model_pricing、model_id、expected_version、operations?、billing?、price?、prices?、effective_at?")}},
			{Name: "pool_pricing", Label: "设置池倍率", Method: "POST", Path: base, Permission: "sales.manage", Fields: []field{jsonField("action:pool_pricing、pool_id、expected_version、targets、effective_at?")}},
			{Name: "inherit_pool_pricing", Label: "恢复池定价", Method: "POST", Path: base, Permission: "sales.manage", Fields: []field{jsonField("action:inherit_pool_pricing、model_id、expected_version、targets、effective_at?")}},
			{Name: "listing", Label: listingLabel, Method: "POST", Path: base, Description: "第一次上架或授权保存后立即生效。之后的变更请填写生效时间，提交后立即通知。", Fields: []field{jsonField("action:listing 或 authorization、model_id、buyer_id（授权时）、enabled、expected_version、effective_at")}},
		}
		if op.Kind == organization.Platform || op.Kind == organization.OEM {
			pricingOperations = append(pricingOperations, operation{Name: "pool_authorization_batch", Label: "整池授权 / 撤销", Method: "POST", Path: base,
				Permission: "sales.manage", Fields: []field{jsonField("action:pool_authorization_batch、enabled、targets、effective_at?、evidence?")}})
		}
		if op.Kind != organization.Platform {
			pricingOperations = pricingOperations[3:]
		}
		p["can_edit_pricing"] = op.Kind == organization.Platform
		p["operations"] = pricingOperations
	default:
		return false
	}
	p["items"] = items
	a.resourceResponse(c, p)
	return true
}
func (a *Application) catalogCommand(ctx context.Context, tx *gorm.DB, op organization.Operator, actor, resource string, raw json.RawMessage) (any, error) {
	cat := a.Catalog.WithDB(tx)
	cat.Operators = cooperation.CatalogDirectory{Organization: a.Organization, Tx: tx}
	controller := *a.CatalogChanges
	controller.Catalog = cat
	switch resource {
	case "catalog":
		var in struct {
			Model       catalog.PublicModel `json:"model"`
			Expected    uint64              `json:"expected_version"`
			EffectiveAt time.Time           `json:"effective_at"`
			Evidence    string              `json:"evidence"`
			Emergency   bool                `json:"emergency"`
		}
		if json.Unmarshal(raw, &in) != nil {
			return nil, catalog.ErrInvalidInput
		}
		if in.Emergency {
			out, e := controller.EmergencyDisablePublicModel(ctx, op.ID, in.Model.ID, in.Evidence, in.Expected)
			return commandResult(out.ID, out.State), e
		}
		if len(in.Model.Billing) > 0 {
			in.Model.BillingCustomized = true
		}
		// Opening and closing happen on the list switch. Saving the form keeps
		// the current availability, and a new model stays closed.
		if in.Expected == 0 {
			in.Model.Enabled = false
			if in.Model.PoolID != "" {
				if in.Model.CallName == "" {
					in.Model.CallName = in.Model.ID
				}
				in.Model.ID = uuid.NewString()
			}
		} else {
			old, e := cat.PublicModel(ctx, in.Model.ID)
			if e != nil {
				return nil, e
			}
			if old.Version != in.Expected {
				return nil, catalog.ErrCatalogVersion
			}
			if in.Model.Billing == nil {
				prepared, err := cat.PreparedBillingModel(ctx, old)
				if err != nil {
					return nil, err
				}
				if in.Model.CapabilityMode == "" || !reflect.DeepEqual(prepared.Billing, old.Billing) {
					in.Model.Billing = prepared.Billing
				}
			}
			in.Model.Enabled = old.Enabled
		}
		if in.Expected > 0 && in.EffectiveAt.IsZero() {
			e := cat.SavePublicModel(ctx, op.ID, in.Model, in.Expected)
			if e == nil {
				return commandResult(in.Model.ID, "saved"), a.refreshOfficialPoolPrices(ctx, tx, true, []string{in.Model.ID})
			}
			if errors.Is(e, catalog.ErrChangeNotice) {
				return nil, catalog.ErrEffectiveTimeRequired
			}
			return nil, e
		}
		if in.Expected == 0 {
			e := cat.SavePublicModel(ctx, op.ID, in.Model, in.Expected)
			if e == nil && in.Model.OfficialProvider != "" {
				e = a.refreshOfficialPoolPrices(ctx, tx, true, []string{in.Model.ID})
			}
			return commandResult(in.Model.ID, "saved"), e
		}
		out, e := controller.SchedulePublicModel(ctx, op.ID, in.Model, in.Expected, in.EffectiveAt, in.Evidence)
		return commandResult(out.ID, out.State), e
	case "providers":
		var supplier struct {
			Model struct {
				catalog.SupplierModel
				KeepBaseURL bool `json:"keep_base_url"`
			} `json:"supplier_model"`
			Expected uint64 `json:"expected_version"`
		}
		if json.Unmarshal(raw, &supplier) == nil && supplier.Model.CredentialID != "" {
			model := supplier.Model.SupplierModel
			if supplier.Expected > 0 && (supplier.Model.KeepBaseURL && model.BaseURL == "" || model.NativeProtocols == nil) {
				current, err := cat.SupplierModel(ctx, model.ID)
				if err != nil {
					return nil, err
				}
				if model.CredentialID == current.CredentialID && model.Provider == current.Provider {
					if supplier.Model.KeepBaseURL && model.BaseURL == "" {
						model.BaseURL = current.BaseURL
					}
					if model.NativeProtocols == nil && current.Model == model.Model && current.BaseURL == model.BaseURL {
						model.NativeProtocols = current.NativeProtocols
					}
				}
			}
			e := cat.SaveSupplierModel(ctx, op.ID, model, supplier.Expected)
			return commandResult(model.ID, "saved"), e
		}
		var in struct {
			ID         string `json:"id"`
			ProviderID string `json:"provider_id"`
			Name       string `json:"name"`
			Secret     string `json:"secret"`
			Enabled    bool   `json:"enabled"`
			Expected   uint64 `json:"expected_version"`
		}
		if json.Unmarshal(raw, &in) != nil {
			return nil, catalog.ErrInvalidInput
		}
		if in.ID == "" {
			in.ID = uuid.NewString()
		}
		if in.ProviderID == "" {
			in.ProviderID = uuid.NewString()
		}
		out, e := cat.SaveCredential(ctx, op.ID, in.ID, in.ProviderID, in.Name, in.Secret, in.Enabled, in.Expected)
		return gin.H{"id": out.ID, "status": "saved", "version": out.Version}, e
	case "routes":
		var in struct {
			Route    catalog.RouteConfiguration `json:"route"`
			Expected uint64                     `json:"expected_version"`
		}
		if json.Unmarshal(raw, &in) != nil || in.Route.PublicModelID == "" {
			return nil, catalog.ErrInvalidInput
		}
		e := cat.SaveRouteConfiguration(ctx, op.ID, in.Route, in.Expected)
		if e == nil {
			e = a.refreshOfficialPoolPrices(ctx, tx, true, []string{in.Route.PublicModelID})
		}
		return commandResult(in.Route.PublicModelID, "saved"), e
	case "pricing":
		var in struct {
			Action      string                       `json:"action"`
			Operation   modelruntime.Operation       `json:"operation"`
			Operations  []modelruntime.Operation     `json:"operations"`
			Billing     *modelruntime.BillingProfile `json:"billing"`
			Price       *catalog.PriceVersion        `json:"price"`
			Prices      []catalog.PriceVersion       `json:"prices"`
			ModelID     string                       `json:"model_id"`
			BuyerID     string                       `json:"buyer_id"`
			Enabled     bool                         `json:"enabled"`
			Expected    uint64                       `json:"expected_version"`
			EffectiveAt time.Time                    `json:"effective_at"`
			Evidence    string                       `json:"evidence"`
		}
		if json.Unmarshal(raw, &in) != nil {
			return nil, catalog.ErrInvalidInput
		}
		if op.Kind != organization.Platform {
			switch in.Action {
			case "listing", "authorization", "listing_batch", "authorization_batch", "pool_authorization_batch":
			default:
				return nil, catalog.ErrCatalogForbidden
			}
		}
		switch in.Action {
		case "pool_pricing", "inherit_pool_pricing":
			return a.publishPoolPriceCommand(ctx, tx, op, controller, in.Action, raw)
		case catalog.ModelPricingChangeKind:
			request := catalog.ModelPricingPublication{ModelID: in.ModelID, ExpectedVersion: in.Expected,
				Operations: in.Operations, EffectiveAt: in.EffectiveAt, Evidence: in.Evidence}
			return a.publishModelPricing(ctx, tx, op, actor, controller, request, in.Billing, in.Price, in.Prices)
		case "billing":
			if !a.canEditBillingTemplates(ctx, tx, actor, op.ID) {
				return nil, catalog.ErrCatalogForbidden
			}
			if in.Billing == nil {
				return nil, catalog.ErrInvalidInput
			}
			return a.publishBillingTemplates(ctx, op.ID, controller, catalog.ModelPricingPublication{
				ModelID: in.ModelID, ExpectedVersion: in.Expected, Operations: []modelruntime.Operation{in.Operation},
				Billing: *in.Billing, EffectiveAt: in.EffectiveAt, Evidence: in.Evidence,
			})
		case "listing_batch", "authorization_batch", "pool_authorization_batch":
			return a.publishModelFlagBatch(ctx, tx, op, controller, raw)
		case "listing":
			if _, err := cat.LockRevisionForWrite(ctx); err != nil {
				return nil, err
			}
			if err := cat.RequireSingleModelPool(ctx, in.ModelID); err != nil {
				return nil, err
			}
			if in.Expected == 0 && in.Enabled && in.EffectiveAt.IsZero() {
				if e := cat.RequireModelForActivation(ctx, op.ID, in.ModelID); e != nil {
					return nil, e
				}
				pool, e := cat.PoolIDForModel(ctx, in.ModelID)
				if e != nil {
					return nil, e
				}
				if e := cat.SetPoolListing(ctx, op.ID, pool, true, 0); e != nil {
					return nil, e
				}
				out := commandResult(in.ModelID, "configured")
				out["message"] = "本经营方已上架此模型。"
				return out, e
			}
			if in.EffectiveAt.IsZero() {
				return nil, catalog.ErrEffectiveTimeRequired
			}
			out, e := controller.ScheduleListing(ctx, op.ID, in.ModelID, in.Enabled, in.Expected, in.EffectiveAt, in.Evidence)
			result := commandResult(out.ID, out.State)
			result["message"] = "上架或下架变更已保存，请查看模型列表中的生效进度。"
			return result, e
		case "authorization":
			if _, err := cat.LockRevisionForWrite(ctx); err != nil {
				return nil, err
			}
			if err := cat.RequireSingleModelPool(ctx, in.ModelID); err != nil {
				return nil, err
			}
			if in.Expected == 0 && in.Enabled && in.EffectiveAt.IsZero() {
				if e := cat.RequireModelForActivation(ctx, op.ID, in.ModelID); e != nil {
					return nil, e
				}
				pool, e := cat.PoolIDForModel(ctx, in.ModelID)
				if e != nil {
					return nil, e
				}
				e = cat.SetPoolAuthorization(ctx, op.ID, in.BuyerID, pool, true, 0)
				return commandResult(in.ModelID, "configured"), e
			}
			if in.EffectiveAt.IsZero() {
				return nil, catalog.ErrEffectiveTimeRequired
			}
			out, e := controller.ScheduleAuthorization(ctx, op.ID, in.BuyerID, in.ModelID, in.Enabled, in.Expected, in.EffectiveAt, in.Evidence)
			return commandResult(out.ID, out.State), e
		case "price", "bootstrap_price":
			if in.Price == nil {
				return nil, catalog.ErrInvalidInput
			}
			price, err := operatorPrice(op, *in.Price)
			if err != nil {
				return nil, err
			}
			if !a.canEditBillingTemplates(ctx, tx, actor, op.ID) {
				ctx = catalog.WithoutResolutionChanges(ctx)
			}
			return a.publishModelPrice(ctx, op.ID, controller, price, in.Evidence)
		}
	}
	return nil, catalog.ErrInvalidInput
}
func (a *Application) domainRequest(c *gin.Context, op organization.Operator, actor string) {
	var in struct {
		Action           string `json:"action"`
		Hostname         string
		TargetOperatorID string `json:"target_operator_id"`
		ClientID         string `json:"client_id"`
		ClientSecret     string `json:"client_secret"`
		Enabled          bool   `json:"enabled"`
		ExpectedVersion  int64  `json:"config_version"`
	}
	if !body(c, &in) {
		return
	}
	if op.Kind == organization.Channel || in.TargetOperatorID != "" && in.TargetOperatorID != op.ID {
		handleError(c, organization.ErrForbidden)
		return
	}
	if in.Action == "google" || in.Action == "google_test" {
		if a.Config.Casdoor.enabled() {
			handleError(c, organization.ErrForbidden)
			return
		}
		a.googleBrandCommand(c, op, actor, in.Action, in.TargetOperatorID, in.Hostname, in.ClientID, in.ClientSecret, in.Enabled, in.ExpectedVersion)
		return
	}
	if a.internalHostname(bareHost(in.Hostname)) || a.officialHostname(bareHost(in.Hostname)) {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	target, e := a.brandingTarget(c, op, in.TargetOperatorID)
	if e != nil {
		handleError(c, e)
		return
	}
	if target.Kind == organization.Channel {
		handleError(c, organization.ErrForbidden)
		return
	}
	raw, e := a.command(c, "domain:"+target.BrandID, in, func(tx *gorm.DB) (any, error) {
		out, e := a.Branding.RequestDomain(c.Request.Context(), tx, actor, target.BrandID, in.Hostname)
		return gin.H{"id": out.Domain.ID, "status": out.Domain.Status, "message": "域名已登记。请按页面提示设置 DNS，验证通过后等待平台启用。"}, e
	})
	jsonResponse(c, raw, e)
}
