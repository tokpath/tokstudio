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
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/payments"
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
	if resource == "gifts" {
		a.issueManualGift(c, op, actor)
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
	if resource == "procurement-invoices" {
		a.procurementInvoicesCommand(c, op, actor)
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
	if resource == "subscription-pools" {
		a.subscriptionPoolsCommand(c, op)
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
	if resource == "disputes" {
		a.disputesCommand(c, op, actor)
		return
	}
	if resource == "procurement" {
		a.procurementCommand(c, op, actor)
		return
	}
	if resource == "takeovers" {
		a.takeoverCommand(c, op, actor)
		return
	}
	if resource == "refunds" {
		a.refundStaffCommand(c, op, actor)
		return
	}
	if resource == "payment-quotes" {
		a.paymentQuoteSettingsCommand(c, op, actor)
		return
	}
	if resource == "withdrawals" || resource == "balance-withdrawals" {
		a.withdrawalStaffCommand(c, op, actor)
		return
	}
	if a.operatorOperationsCommand(c, op, actor, resource) {
		return
	}
	if resource == "valuations" {
		fail(c, 404, "not_found", "汇率配置已移除，请核实真实收款及本次订单入账金额。", false)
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
	if resource == "coverage" {
		a.coverageCommand(c, op, actor)
		return
	}
	config, ok := decodeConfiguration(c)
	if !ok {
		return
	}
	raw, e := a.command(c, "operator:"+op.ID+":"+resource+":"+c.Query("target_operator_id"), config, func(tx *gorm.DB) (any, error) {
		switch resource {
		case "plans":
			var in commerce.PublishPackageInput
			if e := json.Unmarshal(config, &in); e != nil {
				return nil, commerce.ErrInvalidInput
			}
			in.ActorStaffID = actor
			in.OperatorID = op.ID

			out, e := a.Commerce.PublishPackage(ctx, tx, in)
			if e == nil && in.PackageID != "" && !out.ArbitraryAmount {
				e = a.enqueuePackageChange(ctx, tx, out, "")
			}
			return gin.H{"id": out.PackageID, "status": "published", "version": out.Version}, e
		case "payments":
			var in manualReceiptInput
			if e := json.Unmarshal(config, &in); e != nil {
				return nil, commerce.ErrInvalidInput
			}
			settings, e := ledger.GetMonetary(ctx, tx)
			if e != nil {
				return nil, e
			}
			fact, e := in.verified(op.ID, settings.Currency)
			if e != nil {
				return nil, e
			}
			if strings.TrimSpace(fact.ProviderReceiptID) == "" {
				businessKey, _ := key(c)
				fact.ProviderReceiptID = payments.ManualReference("receipt", op.ID, businessKey)
			}
			originalOrder, e := manualReceiptOrder(ctx, tx, op.ID, in.OrderID)
			if e != nil {
				return nil, e
			}
			if originalOrder.ID != "" {
				fact.VerifiedOrderID = &originalOrder.ID
				in.OrderID = originalOrder.ID
				if e = applyManualCollectionFee(ctx, tx, op.ID, in.OrderID, &fact); e != nil {
					return nil, e
				}
			}
			out, e := a.Commerce.RecordManualReceipt(ctx, tx, actor, fact)
			if e == nil && in.OrderID != "" {
				if fact.VerifiedOrderID == nil {
					return unmatchedManualReceipt(out.ID), nil
				}
				if originalOrder.ReservationClosed {
					if out.VerifiedOrderID == nil || *out.VerifiedOrderID != originalOrder.ID {
						return unmatchedManualReceipt(out.ID), nil
					}
					return gin.H{"id": out.ID, "status": "recorded", "message": "已登记本单真实收款，请在收款记录按异常办理。"}, nil
				}
				businessKey, _ := key(c)
				var allocation salesReceiptAllocation
				matching := tx.Transaction(func(match *gorm.DB) error {
					var err error
					allocation, err = a.allocateWholeSalesReceipt(ctx, match, actor, op.ID, out.ID, in.OrderID, "manual:"+businessKey)
					return err
				})
				if matching != nil {
					return unmatchedManualReceipt(out.ID), nil
				}
				if allocation.DeliveryPending {
					return gin.H{"id": out.ID, "status": "recorded", "message": "收款已关联，采购额度待交付；请在原订单重试交付。"}, nil
				}
			}
			return commandResult(out.ID, "recorded"), e
		case "payment-methods":
			var action struct {
				Action string `json:"action"`
			}
			_ = json.Unmarshal(config, &action)
			if action.Action == "open_method" {
				return a.openPaymentMethod(c, op, actor, "", config, tx)
			}

			var in payments.MerchantInput
			if e := json.Unmarshal(config, &in); e != nil {
				return nil, payments.ErrInvalid
			}
			m := in.Configuration()
			if m.Credentials == nil {
				m.Credentials = map[string]string{}
			}
			m.OperatorID = op.ID
			if m.ID == "" {
				m.ID = uuid.NewString()
			}
			svc := *a.Payments
			svc.DB = tx
			if m.Driver == "kvoucher" {
				if strings.TrimSpace(m.Credentials["webhook_secret"]) == "" {
					delete(m.Credentials, "webhook_secret")
				}
				if strings.TrimSpace(m.Credentials["webhook_id"]) == "" {
					delete(m.Credentials, "webhook_id")
				}
			}
			if in.ExpectedVersion > 0 {
				old, e := svc.Merchant(ctx, op.ID, m.ID)
				if e != nil {
					return nil, e
				}
				if m.APIBaseURL == "" {
					m.APIBaseURL = old.APIBaseURL
				}
				if old.Driver != m.Driver {
					return nil, payments.ErrForbidden
				}
				for name, value := range old.Credentials {
					if _, provided := m.Credentials[name]; !provided {
						m.Credentials[name] = value
					}
				}
			}
			out, e := svc.SaveMerchant(ctx, actor, m, in.ExpectedVersion)
			if e == nil && m.Driver == "kvoucher" && out.Merchant.Enabled && len(out.MissingFields) == 0 {
				beforeID, beforeSecret := out.Merchant.Credentials["webhook_id"], out.Merchant.Credentials["webhook_secret"]
				updated, hookErr := svc.EnsureKVoucherWebhook(ctx, out.Merchant, a.Config.PublicBaseURL)
				if hookErr != nil {
					return nil, hookErr
				}
				if updated.Credentials["webhook_id"] != beforeID || updated.Credentials["webhook_secret"] != beforeSecret {
					out, e = svc.SaveMerchant(ctx, actor, updated, out.Merchant.Version)
				}
			}
			status := "pending_configuration"
			if e == nil && len(out.MissingFields) == 0 && out.Merchant.Enabled {
				status = "ready"
			}
			return gin.H{"id": m.ID, "status": status, "version": out.Merchant.Version, "message": "配置已保存；真实商户收款效果须在材料齐全后验证"}, e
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
			return gin.H{"id": out.Operator.ID, "status": "configured", "message": "经营方已建立。供货关系已经生效，请继续邀请负责人，并配置价格、收款与开业检查"}, e
		case "marketing":
			var action struct {
				Action, CustomerID, Status, Evidence, MerchantCampaignID, KOLCampaignID string
				Blocked                                                                 bool `json:"release_blocked"`
				Enabled                                                                 bool `json:"enabled"`
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(config, &fields) != nil {
				return nil, incentives.ErrInvalidInput
			}
			_ = json.Unmarshal(config, &action)
			for k, v := range map[string]*string{"customer_id": &action.CustomerID, "merchant_campaign_id": &action.MerchantCampaignID, "kol_campaign_id": &action.KOLCampaignID} {
				_ = json.Unmarshal(fields[k], v)
			}
			if action.Action == "function" {
				out, e := a.Incentives.SetFunctionState(ctx, tx, actor, op.ID, action.CustomerID, action.Status, action.Evidence, action.Blocked)
				return commandResult(out.ID, out.Status), e
			}
			if action.Action == "combination" {
				e := a.Incentives.AllowCombination(ctx, tx, actor, op.ID, action.MerchantCampaignID, action.KOLCampaignID, action.Enabled)
				return commandResult(action.MerchantCampaignID, "combination_configured"), e
			}
			var in incentives.CampaignInput
			if json.Unmarshal(config, &in) != nil {
				return nil, incentives.ErrInvalidInput
			}
			in.ActorStaffID = actor
			in.OperatorID = op.ID
			in.Kind = "merchant"
			in.OwnerCustomerID = ""
			out, e := a.Incentives.PublishCampaign(ctx, tx, in)
			return gin.H{"id": out.CampaignID, "status": "published", "version": out.Version}, e
		case "commissions":
			var in struct {
				incentives.PolicyInput
				ConfirmationDays   *int64          `json:"confirmation_days"`
				RewardValidityDays *int64          `json:"reward_validity_days"`
				DirectPercent      *ledger.Decimal `json:"direct_percent"`
				IndirectPercent    *ledger.Decimal `json:"indirect_percent"`
				MinimumMoney       *ledger.Decimal `json:"minimum_money"`
			}
			if json.Unmarshal(config, &in) != nil || in.ConfirmationDays == nil || in.RewardValidityDays == nil || in.DirectPercent == nil || in.IndirectPercent == nil {
				return nil, incentives.ErrInvalidInput
			}
			confirmation, ok := policySecondsFromDays(*in.ConfirmationDays, 0, 365)
			reward, rewardOK := policySecondsFromDays(*in.RewardValidityDays, 1, 3650)
			if !ok || !rewardOK {
				return nil, incentives.ErrInvalidInput
			}
			direct, rateErr := percentageRate(*in.DirectPercent)
			indirect, indirectErr := percentageRate(*in.IndirectPercent)
			if rateErr != nil || indirectErr != nil {
				return nil, incentives.ErrInvalidInput
			}
			in.DirectRate, in.IndirectRate = direct, indirect
			in.ConfirmationSeconds = confirmation
			in.RewardValiditySeconds = reward
			out, e := a.Incentives.SetPolicy(ctx, tx, actor, op.ID, in.PolicyInput)
			if e != nil || in.MinimumMoney == nil {
				return gin.H{"id": out.ID, "status": "published", "version": out.Version}, e
			}
			if _, e = a.Incentives.SetCommissionWithdrawalMinimum(ctx, tx, actor, op.ID, *in.MinimumMoney); e != nil {
				return nil, e
			}
			return gin.H{"id": out.ID, "status": "published", "version": out.Version}, nil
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
			renewalWasOpen := false
			if in.Feature == organization.Renewal && !in.Enabled {
				before, err := a.Organization.GetBusinessStatus(ctx, tx, op.ID)
				if err != nil {
					return nil, err
				}
				renewalWasOpen = before.Renewal
			}
			out, e := a.Organization.SetBusinessStatus(ctx, tx, organization.SetBusinessStatusInput{ActorStaffID: actor, OperatorID: op.ID, Feature: in.Feature, Enabled: in.Enabled, ExpectedVersion: in.ExpectedVersion, EvidenceReference: in.Evidence}, a)
			if e == nil && renewalWasOpen {
				e = a.enqueueRenewalPause(ctx, tx, op.ID, out.Version, "")
			}
			return gin.H{"id": op.ID, "status": "updated", "version": out.Version}, e
		case "catalog", "providers", "routes", "pricing":
			return a.catalogCommand(ctx, tx, op, actor, resource, config)
		}
		return nil, commerce.ErrNotReady
	})
	jsonResponse(c, raw, e)
}
func (a *Application) operatorRowCommand(c *gin.Context) {
	resource := c.Param("resource")
	scopeResource := resource
	if resource == "orders" && c.Param("action") == "fulfill_supply" {
		scopeResource = "payments"
	}
	if resource == "requests" && c.Param("action") == "correct_charge" {
		scopeResource = "refunds"
	}
	op, actor, ok := a.staffScope(c, scopeResource)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	action := c.Param("action")
	if resource == "payment-methods" && action == "open_method" {
		var input json.RawMessage
		if !body(c, &input) {
			return
		}
		raw, err := a.command(c, "payment-method-rule:"+op.ID+":"+c.Param("id"), input, func(tx *gorm.DB) (any, error) {
			return a.openPaymentMethod(c, op, actor, c.Param("id"), input, tx)
		})
		jsonResponse(c, raw, err)
		return
	}
	if resource == "receipt-valuations" && action == "confirm" {
		a.confirmReceiptValuation(c, op, actor)
		return
	}
	if resource == "payments" && action == confirmReceiptFeeAction {
		a.confirmReceiptFee(c, op.ID, actor)
		return
	}
	if resource == "payments" && (action == "confirm_kvoucher_unpaid" || action == "confirm_kvoucher_refund") {
		a.kvoucherReviewAction(c, op.ID, actor, action)
		return
	}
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
	if resource == "exits" {
		fail(c, 404, "not_found", "操作不存在", false)
		return
	}
	if resource == "disputes" {
		a.disputesAction(c, op, actor, action)
		return
	}
	if resource == "procurement" {
		a.procurementAction(c, op, actor, action)
		return
	}
	if resource == "takeovers" {
		a.takeoverAction(c, op, actor, action)
		return
	}
	if resource == "refunds" {
		a.refundStaffAction(c, op, actor, action)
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
	if resource == "withdrawals" || resource == "balance-withdrawals" {
		a.withdrawalStaffAction(c, op, actor, action)
		return
	}
	if a.operatorOperationsRowCommand(c, op, actor, resource, action) {
		return
	}
	switch {
	case resource == "orders" && action == "fulfill_supply":
		var empty struct{}
		if !body(c, &empty) {
			return
		}
		raw, e := a.command(c, "supply-fulfill:"+op.ID+":"+c.Param("id"), empty, func(tx *gorm.DB) (any, error) {
			var supply cooperation.PurchaseOrder
			if err := tx.Where("id=? AND supplier_id=?", c.Param("id"), op.ID).Take(&supply).Error; err != nil {
				return nil, err
			}
			err := a.fulfillProcurementOrder(ctx, tx, supply, actor)
			return commandResult(supply.ID, "completed"), err
		})
		jsonResponse(c, raw, e)
	case resource == "orders" && action == "fulfill":
		var empty struct{}
		if !body(c, &empty) {
			return
		}
		raw, e := a.command(c, "fulfill:"+op.ID+":"+c.Param("id"), empty, func(tx *gorm.DB) (any, error) {
			orders, e := a.Commerce.ListOperatorOrders(ctx, tx, op.ID, "", c.Param("id"), 2)
			if e != nil {
				return nil, e
			}
			for _, o := range orders {
				if o.ID == c.Param("id") {
					return commandResult(o.ID, "delivered"), a.fulfillCustomerOrder(ctx, tx, o, actor)
				}
			}
			return nil, commerce.ErrNotFound
		})
		jsonResponse(c, raw, e)
	case resource == "payments" && action == "allocate":
		var in struct {
			OrderID string `json:"order_id"`
		}
		if !body(c, &in) {
			return
		}
		businessKey, _ := key(c)
		raw, e := a.command(c, "allocate:"+op.ID, in, func(tx *gorm.DB) (any, error) {
			out, e := a.allocateWholeSalesReceipt(ctx, tx, actor, op.ID, c.Param("id"), in.OrderID, businessKey)
			return out.result("allocated"), e
		})
		jsonResponse(c, raw, e)
	case resource == "payments" && action == "accounting":
		fail(c, 404, "not_found", "操作不存在", false)
	default:
		fail(c, 404, "not_found", "经营命令不存在", false)
	}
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
			if row.SubscriptionKind != "" {
				continue
			}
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
		p["description"] = "选择 API 密钥或订阅账号池连接供应商模型，随后在路由配置中绑定公开模型。"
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
		modelHelp := jsonField("supplier_model：凭据、协议、供应商模型名称、能力与参考成本模型、expected_version")
		p["operations"] = []operation{{Name: "credential", Label: "添加供应商密钥", Method: "POST", Path: base, Description: "填写名称和密钥。名称用来在列表里辨认这把密钥。", Fields: []field{name, createSecret, enabled, version}}, {Name: "model", Label: "添加供应商模型", Method: "POST", Path: base, Description: "选择供应商连接、模型和能力。按量连接可选 Bifrost 参考价目。", Fields: []field{modelHelp}}}
		p["row_operations"] = []operation{
			{Name: "credential", Label: "修改密钥", Method: "POST", Path: base, Description: "可以修改名称或启用状态。密钥留空表示不更换。", Fields: []field{name, editSecret, enabled, optional("id", "凭据", "hidden"), optional("provider_id", "供应商", "hidden"), version}},
			{Name: deleteSupplierCredentialAction, Label: "删除密钥", Method: "POST", Path: "/api/v1/operators/" + op.ID + "/supplier-connections/{id}/delete", Fields: []field{}, Permission: "catalog.manage"},
			{Name: "model", Label: "编辑供应商模型", Method: "POST", Path: base, Description: "修改这个供应商模型的协议、能力和参考成本模型。已经绑定的路由会跟着更新。", Fields: []field{modelHelp}},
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
		p["operations"] = []operation{{Name: "save", Label: "配置路由", Method: "POST", Path: base, Description: "选择公开模型和供应商模型，按列表顺序优先、最低延迟或预估最低成本选路。", Fields: []field{jsonField("route：public_model_id、strategy、bindings（供应商模型、启用，数组顺序即优先顺序）、expected_version")}}}
	case "pricing":
		canEditTemplates := a.canEditBillingTemplates(ctx, nil, actor, op.ID)
		var e error
		items, e = a.pricingPoolWorkspace(c, op, canEditTemplates, p)
		if e != nil {
			handleError(c, e)
			return true
		}
		p["description"] = "选择模型和定价对象。具备权限的平台人员可同时调整计费模板，所有变更一起生效。"
		p["search_supported"] = true
		p["columns"] = []gin.H{col("name", "模型", "text"), col("prices", "客户当前调用价", "text"), col("status", "状态", "status")}
		listingLabel := "授权与上架"
		if op.Kind == organization.Channel {
			listingLabel = "上架与下架"
		}
		pricingOperations := []operation{
			{Name: "model_pricing", Label: "编辑计费与价格", Method: "POST", Path: base, Permission: "sales.manage", Description: "可单独发布计费模板或多个价本，也可一起发布。", Fields: []field{jsonField("action:model_pricing、model_id、expected_version、operations?、billing?、price?、prices?、effective_at?")}},
			{Name: "pool_pricing", Label: "设置池倍率", Method: "POST", Path: base, Permission: "sales.manage", Fields: []field{jsonField("action:pool_pricing、pool_id、expected_version、targets、effective_at?")}},
			{Name: "inherit_pool_pricing", Label: "恢复池定价", Method: "POST", Path: base, Permission: "sales.manage", Fields: []field{jsonField("action:inherit_pool_pricing、model_id、expected_version、targets、effective_at?")}},
			{Name: "listing", Label: listingLabel, Method: "POST", Path: base, Description: "第一次上架或授权保存后立即生效。之后的变更请填写生效时间，提交后立即通知。", Fields: []field{jsonField("action:listing 或 authorization、model_id、buyer_id（授权时）、enabled、expected_version、effective_at")}},
		}
		if op.Kind == organization.Platform || op.Kind == organization.OEM {
			pricingOperations = append(pricingOperations, operation{Name: "pool_authorization_batch", Label: "整池授权 / 撤销", Method: "POST", Path: base,
				Permission: "sales.manage", Fields: []field{jsonField("action:pool_authorization_batch、enabled、targets、effective_at?、evidence?")}})
		}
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
			if supplier.Model.KeepBaseURL && model.BaseURL == "" && supplier.Expected > 0 {
				current, err := cat.SupplierModel(ctx, model.ID)
				if err != nil {
					return nil, err
				}
				if model.CredentialID == current.CredentialID && model.Provider == current.Provider {
					model.BaseURL = current.BaseURL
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
				// New availability may change the maximum fulfillment cost.
				// Recalculate risk in the same transaction as the first listing.
				e = a.pricePublished(ctx, tx, catalog.PriceVersion{ID: "listing:" + op.ID + ":" + in.ModelID + ":1", EffectiveAt: time.Now().UTC()})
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
		a.googleBrandCommand(c, op, actor, in.Action, in.TargetOperatorID, in.Hostname, in.ClientID, in.ClientSecret, in.Enabled, in.ExpectedVersion)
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
