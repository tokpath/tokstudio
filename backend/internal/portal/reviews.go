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
	return operation{Name: "correct_charge", Label: "冲正扣费", Method: "POST", Path: "/api/v1/operators/" + operator + "/requests/{id}/correct_charge", Permission: "payments.manage",
		Fields:       []field{f("amount_atg", "应冲正的计价额度（ATG）", "decimal"), f("evidence", "冲正原因及依据", "textarea")},
		Confirmation: "确认冲正本次调用的错误计价。按原扣费记录返还 ATG，购买时已确认的资格和佣金保持不变。"}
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
	result, e := a.Usage.CorrectCustomerCharge(c.Request.Context(), nil, usage.ChargeCorrectionInput{OperatorID: op.ID, RequestID: c.Param("id"), BusinessKey: k, ActorID: actor, Evidence: in.Evidence, AmountATG: in.Amount})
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
	for _, key := range []string{"from", "to", "q", "record", "status", "view", "supplier", "currency", "basis", "accepted_month", "model", "key", "pool", "key_id", "pool_id", "customer", "source"} {
		filters.Set(key, c.Query(key))
	}
	// The upper bound belongs to the same clock as the newly committed row.
	// Even sub-second application/database drift can hide a just-saved bill.
	var now time.Time
	if err := a.DB.WithContext(c.Request.Context()).Raw("SELECT clock_timestamp()").Row().Scan(&now); err != nil {
		return auditCursor{}, err
	}
	now = now.UTC()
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

func validCallStatus(status string) bool {
	switch status {
	case "metering_exception", "estimated_usage", "usage_unavailable", "partial_usage", "billed_failure", "", "accepted", "executing", "submitted", "awaiting_usage", "completed", "failed", "free", "cancelled":
		return true
	}
	return false
}

func (a *Application) platformRequestsResource(c *gin.Context, op organization.Operator, actor string, p gin.H) {
	view, status := c.Query("view"), c.Query("status")
	model := strings.TrimSpace(c.Query("model"))
	if len(model) > 255 || strings.ContainsRune(model, 0) || view != "" && view != "requests" {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	cursor, err := a.readAuditCursor(c, op.ID, actor, "requests")
	if err != nil {
		handleError(c, err)
		return
	}
	from, to, err := auditRange(c, cursor.AsOf, status == "awaiting_usage" || status == "metering_exception")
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
	p["search_supported"], p["status_supported"] = true, true
	if !validCallStatus(status) {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	var rows []usage.OperationalUsage
	if from.Before(to) {
		rows, err = a.Usage.OperationalRequestPage(c.Request.Context(), op.ID, from, to, auditPageSize+1, lookup, status, model, cursor.Before)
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
	canCorrect := a.Organization.RequirePermission(c.Request.Context(), nil, actor, op.ID, "payments.manage") == nil
	for _, r := range rows {
		row := entity(r.ID, r.Status, 0, r)
		if c.Query("record") == r.ID && op.ID == a.Installation.OperatorID && a.Organization.RequirePermission(c.Request.Context(), nil, actor, op.ID, "catalog.manage") == nil {
			attempts, err := a.Usage.TechnicalAttempts(c.Request.Context(), r.ID, r.AcceptedAt)
			if err != nil {
				handleError(c, err)
				return
			}
			row["values"].(gin.H)["attempts"] = attempts
		}
		row["allowed_actions"] = []string{}
		if canCorrect && r.OperatorID == op.ID && (r.Status == "completed" || r.Status == "failed") && r.ActualATG.Cmp(r.CorrectedATG) > 0 {
			row["allowed_actions"] = []string{"correct_charge"}
		}
		items = append(items, row)
	}
	if canCorrect {
		p["row_operations"] = []operation{chargeCorrectionOperation(op.ID)}
	}
	p["title"] = "调用记录"
	p["description"] = "按 UTC 筛选最近一个日历月的调用，最新在前。输入完整请求编号可查询历史调用。"
	p["items"] = items
	p["columns"] = []gin.H{
		col("id", "请求编号", "text"),
		col("operator_id", "经营方", "text"),
		col("customer_id", "客户", "text"),
		col("pool_name", "模型池", "text"),
		col("model_call_name", "模型调用名", "text"),
		col("model_id", "公开模型", "text"),
		col("metering", "计量说明", "status"),
		col("source", "来源", "text"),
		col("status", "请求状态", "status"),
		col("reason", "处理说明", "text"),
		{"key": "estimate_atg", "label": "预估占用", "kind": "atg", "help": "调用前锁定的应收上限。高于实际用量计价说明占用偏保守，低于实际用量计价说明预估没有盖住真实应收。"},
		{"key": "actual_atg", "label": "实际用量计价", "kind": "atg", "help": "按真实用量和受理时的销售价计算的应收。客户余额足够时与实扣相同。"},
		col("charged_atg", "实扣ATG", "atg"),
		col("net_charged_atg", "冲正后净扣费", "atg"),
		col("usage_deadline", "到期时间", "datetime"),
		col("accepted_at", "受理时间", "datetime"),
	}
	a.resourceResponse(c, p)
}
