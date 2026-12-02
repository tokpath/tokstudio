package portal

import (
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/pagecursor"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

func chargeCorrectionOperation(operator string) operation {
	return operation{Name: "correct_charge", Label: "冲正扣费", Method: "POST", Path: "/api/v1/operators/" + operator + "/requests/{id}/correct_charge", Permission: "refunds.manage",
		Fields:       []field{f("amount_atg", "应冲正的计价额度（ATG）", "decimal"), f("evidence", "冲正原因及依据", "textarea")},
		Confirmation: "确认冲正本次调用的错误计价。系统按原订单处理额度及对应的资格与佣金。"}
}

func (a *Application) correctCustomerCharge(c *gin.Context, op organization.Operator, actor string) {
	if !validContextID(c) {
		return
	}
	var in struct {
		Amount   ledger.Decimal `json:"amount_atg"`
		Evidence string         `json:"evidence"`
	}
	if !body(c, &in) {
		return
	}
	in.Evidence = strings.TrimSpace(in.Evidence)
	if in.Evidence == "" || in.Amount.Sign() <= 0 {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	k, _ := key(c)
	result, e := a.Usage.CorrectCustomerCharge(c.Request.Context(), nil, usage.ChargeCorrectionInput{OperatorID: op.ID, RequestID: c.Param("id"), BusinessKey: k, ActorID: actor, Evidence: in.Evidence, AmountATG: in.Amount}, a.Incentives)
	if e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, commandResult(result.ID, "recorded"))
}

func (a *Application) staffMembershipAction(c *gin.Context, op organization.Operator, actor string) {
	var in struct {
		Role   string `json:"role"`
		Status string `json:"status"`
		Grants string `json:"grants"`
	}
	if !body(c, &in) {
		return
	}
	raw, e := a.command(c, "staff-membership:"+op.ID+":"+c.Param("id"), in, func(tx *gorm.DB) (any, error) {
		members, e := a.Organization.ListMemberships(c.Request.Context(), tx, actor, op.ID)
		if e != nil {
			return nil, e
		}
		staff := ""
		for _, member := range members {
			if member.ID == c.Param("id") {
				staff = member.StaffID
			}
		}
		if staff == "" {
			return nil, organization.ErrNotFound
		}
		grants := []string{}
		for _, grant := range strings.Split(in.Grants, ",") {
			if grant = strings.TrimSpace(grant); grant != "" {
				grants = append(grants, grant)
			}
		}
		e = a.Organization.SetMembership(c.Request.Context(), tx, organization.SetMembershipInput{ActorStaffID: actor, OperatorID: op.ID, StaffID: staff, Role: in.Role, Status: in.Status, Grants: grants})
		return commandResult(c.Param("id"), "updated"), e
	})
	jsonResponse(c, raw, e)
}

const auditPageSize = 50

var auditCurrency = regexp.MustCompile(`^[A-Z]{2,12}$`)

type auditCursor struct {
	AsOf   time.Time
	Scope  string
	Before *pagecursor.Position
}

func (a *Application) readAuditCursor(c *gin.Context, operator, actor, resource string) (auditCursor, error) {
	filters := url.Values{"operator": {operator}, "actor": {actor}, "resource": {resource}}
	for _, key := range []string{"from", "to", "q", "record", "status", "view", "supplier", "currency", "basis", "accepted_month"} {
		filters.Set(key, c.Query(key))
	}
	now := time.Now().UTC()
	out := auditCursor{AsOf: now, Scope: filters.Encode()}
	raw := c.Query("cursor")
	if raw == "" {
		return out, nil
	}
	stamp, token, hasCursor := strings.Cut(raw, "~")
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if !hasCursor || err != nil || at.After(now) {
		return out, organization.ErrInvalidInput
	}
	position, err := pagecursor.Decode(token, out.Scope, string(a.Config.AppKey)+stamp)
	if err != nil || position == nil {
		return out, organization.ErrInvalidInput
	}
	if _, err = uuid.Parse(position.ID); err != nil {
		return out, organization.ErrInvalidInput
	}
	out.AsOf, out.Before = at, position
	return out, nil
}

func (a *Application) nextAuditCursor(cursor auditCursor, at time.Time, id string) string {
	stamp := cursor.AsOf.Format(time.RFC3339Nano)
	return stamp + "~" + pagecursor.Encode(at, id, cursor.Scope, string(a.Config.AppKey)+stamp)
}

func auditRange(c *gin.Context, asOf time.Time, historical bool) (time.Time, time.Time, error) {
	to := asOf
	if value := c.Query("to"); value != "" {
		at, err := time.Parse(time.RFC3339Nano, value)
		if err != nil {
			return time.Time{}, time.Time{}, organization.ErrInvalidInput
		}
		if at.Before(to) {
			to = at
		}
	}
	from := usage.ReviewWindowStart(asOf)
	if historical {
		from = usage.ReviewWindowStart(to)
	}
	if value := c.Query("from"); value != "" {
		at, err := time.Parse(time.RFC3339Nano, value)
		if err != nil || historical && at.Before(from) {
			return time.Time{}, time.Time{}, organization.ErrInvalidInput
		}
		if at.After(from) {
			from = at
		}
	}
	return from, to, nil
}

func (a *Application) platformRequestsResource(c *gin.Context, op organization.Operator, actor string, p gin.H) {
	view, status := c.Query("view"), c.Query("status")
	if view != "" && view != "requests" && view != "supplier-costs" {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	cursor, err := a.readAuditCursor(c, op.ID, actor, "requests")
	if err != nil {
		handleError(c, err)
		return
	}
	from, to, err := auditRange(c, cursor.AsOf, view == "supplier-costs" || status == "awaiting_usage")
	if err != nil {
		handleError(c, err)
		return
	}
	lookup := strings.TrimSpace(c.Query("record"))
	if lookup == "" {
		lookup = strings.TrimSpace(c.Query("q"))
	}
	if lookup != "" {
		from, to = usage.ReviewWindowStart(cursor.AsOf), cursor.AsOf
	}
	p["views"] = []gin.H{{"value": "requests", "label": "调用请求"}, {"value": "supplier-costs", "label": "供应商成本证据"}}
	p["search_supported"], p["status_supported"] = true, true
	if view == "supplier-costs" {
		a.supplierEvidenceResource(c, op, p, cursor, from, to, lookup)
		return
	}
	switch status {
	case "", "accepted", "executing", "submitted", "awaiting_usage", "completed", "failed", "free", "cancelled":
	default:
		handleError(c, organization.ErrInvalidInput)
		return
	}
	var rows []usage.OperationalUsage
	if from.Before(to) {
		rows, err = a.Usage.OperationalRequestPage(c.Request.Context(), op.ID, from, to, auditPageSize+1, lookup, status, cursor.Before)
		if err != nil {
			handleError(c, err)
			return
		}
	}
	if len(rows) > auditPageSize {
		rows = rows[:auditPageSize]
		last := rows[auditPageSize-1]
		p["next_cursor"] = a.nextAuditCursor(cursor, last.AcceptedAt, last.ID)
	}
	items := []any{}
	canCorrect := a.Organization.RequirePermission(c.Request.Context(), nil, actor, op.ID, "refunds.manage") == nil
	for _, r := range rows {
		row := entity(r.ID, r.Status, 0, r)
		row["allowed_actions"] = []string{}
		if canCorrect && r.Status == "completed" && r.ActualATG.Cmp(r.CorrectedATG) > 0 {
			row["allowed_actions"] = []string{"correct_charge"}
		}
		items = append(items, row)
	}
	if canCorrect {
		p["row_operations"] = []operation{chargeCorrectionOperation(op.ID)}
	}
	p["title"] = "请求与成本证据"
	p["description"] = "按 UTC 筛选最近一个日历月的调用，最新在前。输入完整请求编号可查询历史调用。"
	p["items"] = items
	p["columns"] = []gin.H{
		col("id", "请求编号", "text"),
		col("customer_id", "客户", "text"),
		col("model_id", "公开模型", "text"),
		col("source", "来源", "text"),
		col("status", "请求状态", "status"),
		col("reason", "失败原因", "text"),
		{"key": "estimate_atg", "label": "预估占用", "kind": "atg", "help": "调用前锁定的应收上限。高于实际用量计价说明占用偏保守，低于实际用量计价说明预估没有盖住真实应收。"},
		{"key": "actual_atg", "label": "实际用量计价", "kind": "atg", "help": "按真实用量和受理时的销售价计算的应收。客户余额足够时与实扣相同。"},
		col("charged_atg", "实扣ATG", "atg"),
		col("net_charged_atg", "冲正后净扣费", "atg"),
		col("supplier_reference_costs", "参考成本（原币）", "text"),
		col("supplier_reported_costs", "供应商报告成本（原币）", "text"),
		col("subscription_accounts", "订阅计费", "text"),
		col("unverified_attempts", "缺少金额证据的尝试", "text"),
		col("usage_deadline", "到期时间", "datetime"),
		col("accepted_at", "受理时间", "datetime"),
	}
	a.resourceResponse(c, p)
}

func (a *Application) supplierEvidenceResource(c *gin.Context, op organization.Operator, p gin.H, cursor auditCursor, from, to time.Time, lookup string) {
	filter := usage.SupplierEvidenceFilter{Lookup: lookup, Status: c.Query("status"), Supplier: c.Query("supplier"), Currency: c.Query("currency")}
	basis := c.Query("basis")
	filter.Recorded = basis == "recorded"
	if len(filter.Supplier) > 128 || filter.Currency != "" && !auditCurrency.MatchString(filter.Currency) ||
		basis != "" && !filter.Recorded || filter.Recorded && filter.Status != "has_reference" && filter.Status != "reported" {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	if filter.Recorded {
		month, err := time.Parse("2006-01", c.Query("accepted_month"))
		if err != nil || month.After(cursor.AsOf) {
			handleError(c, organization.ErrInvalidInput)
			return
		}
		filter.AcceptedMonth = month
	}
	items := []any{}
	if from.Before(to) {
		rows, err := a.Usage.SupplierEvidencePage(c.Request.Context(), op.ID, from, to, auditPageSize+1, filter, cursor.Before)
		if err != nil {
			handleError(c, err)
			return
		}
		if len(rows) > auditPageSize {
			rows = rows[:auditPageSize]
			last := rows[auditPageSize-1]
			p["next_cursor"] = a.nextAuditCursor(cursor, last.OrderAt, last.ID)
		}
		for _, row := range rows {
			item := entity(row.ID, row.Status, 0, row)
			item["presentation"] = gin.H{"title": row.ProviderName, "subtitle": row.SupplierModel}
			items = append(items, item)
		}
	}
	p["title"] = "请求与成本证据"
	p["description"] = "每行是一笔上游尝试。查询范围最多一个 UTC 日历月，可用完整请求或尝试编号查询历史记录。"
	p["items"] = items
	p["columns"] = []gin.H{
		col("id", "尝试编号", "text"), col("original_request_id", "原请求编号", "text"),
		col("request_status", "请求状态", "status"), col("reference_amount", "参考成本（原币）", "text"),
		col("reported_amount", "供应商报告成本（原币）", "text"), col("accepted_at", "受理时间", "datetime"),
		col("reference_recorded_at", "参考金额记录时间", "datetime"), col("reported_recorded_at", "报告金额记录时间", "datetime"),
	}
	a.resourceResponse(c, p)
}
