package portal

import (
	"database/sql"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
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
	return false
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
			rows, next, err := customerContextRows(tx.Where("operator_id=? AND customer_id=?", op.ID, customerID), "orders", filters, func(r atg.Order) (time.Time, string) { return r.CreatedAt, r.ID })
			if err != nil {
				return err
			}
			p := contextPage("购买与交付", rows, []gin.H{col("id", "订单", "text"), col("quantity", "购买 ATG", "atg"), col("amount", "金额", "decimal"), col("currency", "币种", "text"), col("created_at", "下单时间", "datetime")}, func(r atg.Order) gin.H { return entity(r.ID, r.Status, 1, r) })
			a.appendCustomerContextSection(c, &out, "orders", "购买与交付", p, next)
		}
		if a.contextSection(c, tx, actor, op.ID, "assets") {
			accounts := tx.Scopes(ledger.BusinessAccountScope).Where("operator_id=? AND owner_id=? AND unit='ATG'", op.ID, customerID)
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
			p := contextPage("客户资产", rows, []gin.H{col("purpose", "资产用途", "text"), col("unit", "单位", "text"), col("balance", "账面余额", "decimal"), col("held", "占用", "decimal"), col("available", "可用", "decimal"), col("created_at", "创建时间", "datetime")}, func(r ledger.Account) gin.H {
				v := values(r)
				v["available"], _ = accountAvailability(r, grants[r.ID], now)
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
			canCorrect := a.Organization.RequirePermission(ctx, tx, actor, op.ID, "payments.manage") == nil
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
			rows, err := contextRows[atg.Commission](tx.Where("operator_id=? AND customer_id=?", op.ID, customerID), "")
			if err != nil {
				return err
			}
			p := contextPage("推广收益", rows, []gin.H{col("order_id", "来源订单", "text"), col("hop", "邀请层级", "text"), col("basis", "有偿消费", "atg"), col("amount", "佣金", "atg"), col("created_at", "到账时间", "datetime")}, func(r atg.Commission) gin.H { return entity(r.ID, "completed", 1, r) })
			var qualification incentives.Qualification
			if err := tx.Table("incentives_qualification_accounts").Where("operator_id=? AND customer_id=?", op.ID, customerID).Find(&qualification).Error; err != nil {
				return err
			}
			state := "尚未取得"
			if qualification.AcquiredAt != nil {
				state = "已正式取得"
			}
			p["summary"] = []gin.H{{"label": "累计有偿消费", "value": qualification.PaidATG.String(), "unit": "ATG"}, {"label": "KOL 资格", "value": state}}
			promotion, err := a.Incentives.FunctionStateForOperator(ctx, tx, actor, op.ID, customerID)
			if err != nil {
				return err
			}
			base := "/api/v1/operators/" + op.ID + "/marketing"
			function := promotionFunctionOperation("/api/v1/operators/"+op.ID+"/atg/function", customerID)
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
		if a.contextSection(c, tx, actor, op.ID, "withdrawals") {
			rows, next, err := customerContextRows(tx.Where("operator_id=? AND customer_id=?", op.ID, customerID), "withdrawals", filters, func(r atg.Payout) (time.Time, string) { return r.CreatedAt, r.ID })
			if err != nil {
				return err
			}
			p := contextPage("佣金提取", rows, []gin.H{col("quantity", "佣金", "atg"), col("currency", "币种", "text"), col("amount", "实付金额", "decimal"), col("created_at", "申请时间", "datetime")}, func(r atg.Payout) gin.H { return entity(r.ID, r.Status, 1, r) })
			a.appendCustomerContextSection(c, &out, "withdrawals", "佣金提取", p, next)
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
