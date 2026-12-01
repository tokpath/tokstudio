package portal

import (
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

// UTC calendar subtraction clamps March 31 to the last day of February.
func auditMonthStart(end time.Time) time.Time {
	end = end.UTC()
	last := time.Date(end.Year(), end.Month(), 0, end.Hour(), end.Minute(), end.Second(), end.Nanosecond(), time.UTC)
	return time.Date(last.Year(), last.Month(), min(last.Day(), end.Day()), end.Hour(), end.Minute(), end.Second(), end.Nanosecond(), time.UTC)
}

func (a *Application) platformRequestsResource(c *gin.Context, op organization.Operator, actor string, p gin.H) {
	now := time.Now().UTC()
	asOf := now
	raw := c.Query("cursor")
	var position *pagecursor.Position
	stamp, token, hasCursor := strings.Cut(raw, "~")
	filter := op.ID + "|" + actor + "|" + c.Query("from") + "|" + c.Query("to") + "|" + c.Query("q") + "|" + c.Query("record")
	if raw != "" {
		var err error
		asOf, err = time.Parse(time.RFC3339Nano, stamp)
		if !hasCursor || err != nil || asOf.After(now) {
			handleError(c, organization.ErrInvalidInput)
			return
		}
		position, err = pagecursor.Decode(token, filter, string(a.Config.AppKey)+stamp)
		if err != nil || position == nil {
			handleError(c, organization.ErrInvalidInput)
			return
		}
		if _, err = uuid.Parse(position.ID); err != nil {
			handleError(c, organization.ErrInvalidInput)
			return
		}
	}
	// Anchor the upper bound for stable paging. An old bookmark cannot move the
	// current lower boundary backwards. Exact-ID lookup resolves its own month.
	from, to := auditMonthStart(now), asOf
	if value := c.Query("from"); value != "" {
		at, err := time.Parse(time.RFC3339, value)
		if err != nil {
			handleError(c, organization.ErrInvalidInput)
			return
		}
		if at.After(from) {
			from = at
		}
	}
	if value := c.Query("to"); value != "" {
		at, err := time.Parse(time.RFC3339, value)
		if err != nil {
			handleError(c, organization.ErrInvalidInput)
			return
		}
		if at.Before(to) {
			to = at
		}
	}
	lookup := strings.TrimSpace(c.Query("record"))
	if lookup == "" {
		lookup = strings.TrimSpace(c.Query("q"))
	}
	if lookup != "" {
		from, to = auditMonthStart(asOf), asOf
	}
	var rows []usage.OperationalUsage
	if from.Before(to) {
		var err error
		rows, err = a.Usage.OperationalRequestPage(c.Request.Context(), op.ID, from, to, 51, lookup, position)
		if err != nil {
			handleError(c, err)
			return
		}
	}
	if len(rows) > 50 {
		rows = rows[:50]
		last := rows[49]
		stamp = asOf.Format(time.RFC3339Nano)
		p["next_cursor"] = stamp + "~" + pagecursor.Encode(last.AcceptedAt, last.ID, filter, string(a.Config.AppKey)+stamp)
	}
	p["search_supported"] = true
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
		col("unverified_attempts", "成本证据状态", "status"),
		col("accepted_at", "受理时间", "datetime"),
	}
	a.resourceResponse(c, p)
}
