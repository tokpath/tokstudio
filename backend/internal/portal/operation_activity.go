package portal

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm/clause"
)

type operationActivity struct {
	ID          string          `json:"id"`
	OperatorID  string          `json:"operator_id"`
	StaffID     string          `json:"staff_id"`
	KeyID       *string         `json:"tool_id,omitempty"`
	Source      string          `json:"source"`
	Method      string          `json:"method"`
	RequestID   string          `json:"request_id"`
	TaskRef     string          `json:"task_ref,omitempty"`
	Target      string          `json:"target,omitempty"`
	Result      string          `json:"result"`
	Summary     json.RawMessage `json:"summary"`
	CommandID   *string         `json:"command_id,omitempty"`
	Fingerprint string          `json:"-"`
	Receipt     json.RawMessage `json:"-"`
	CreatedAt   time.Time       `json:"created_at"`
}

func (operationActivity) TableName() string { return "portal_operator_activity" }
func newActivity(c *gin.Context, operator, actor, source, method, target string) operationActivity {
	return operationActivity{ID: uuid.NewString(), OperatorID: operator, StaffID: actor, Source: source, Method: method, Target: target, Result: "applied", RequestID: c.GetString("request_id"), CreatedAt: time.Now().UTC(), Summary: json.RawMessage("{}")}
}

func (o *operationCall) activity(status string) operationActivity {
	target := o.target
	if target == "" {
		for _, k := range []string{"model_id", "group_id", "connection_id", "pool_id", "customer_id", "invoice_id", "order_id", "request_id", "supply_id", "staff_id", "buyer_id", "subject_id", "id", "file_id", "export_id", "payout_id", "domain_id"} {
			if o.p.str(k) != "" {
				target = o.p.str(k)
				break
			}
		}
	}
	row := newActivity(o.c, o.op.ID, o.actor, "tool", o.spec.Method, target)
	row.ID = o.id
	row.TaskRef = o.p.str("task_ref")
	row.KeyID = &o.key.ID
	row.Result = status
	return row
}

func opSummary(result gin.H, p opParams) json.RawMessage {
	summary := gin.H{}
	if _, ok := result["export_id"]; ok {
		summary["locale"] = result["locale"]
		if scope, ok := result["request_scope"]; ok {
			summary["request_scope"] = scope
			if filter, ok := p["filter"].(map[string]any); ok && filter["subject_id"] != nil {
				summary["subject_id"] = filter["subject_id"]
			}
		}
	}
	if proof, ok := result["verification"].(catalog.SupplierConnectionVerification); ok {
		summary["operation"] = proof.Operation
		summary["checked_at"] = proof.CheckedAt
	}
	for _, k := range []string{"id", "version", "previous_price_version", "price_version", "status", "effective_at", "plan_id", "order_id", "job_id", "export_id", "invoice_id", "supply_id", "model_id", "connection_id", "pool_id", "group_id", "updated_locales", "skipped_locales", "listing_version", "authorization_version", "count", "impact", "error_code", "http_status", "candidate_id", "discovery_status", "handover_expires_at", "delivery_mode", "member_status", "role", "feature"} {
		if v, ok := result[k]; ok {
			summary[k] = v
		}
	}
	if items, ok := result["items"].([]gin.H); ok {
		ids := []string{}
		for _, it := range items {
			if id, ok := it["plan_id"].(string); ok {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			summary["plan_ids"] = ids
		}
		summary["count"] = len(items)
	}
	summary["changes"] = p.selectFields("expected_version", "quantity", "currency", "amount", "enabled", "multiplier", "pool_id", "buyer_id", "effective_at", "mode", "customer_id")
	return opJSON(summary)
}

// Only take typed, non-secret facts from the business command. Do not capture
// raw HTTP requests, mail, responses, uploads or credentials in the audit log.
func setActivityReceipt(c *gin.Context, input, output []byte) {
	var command struct {
		Expected  *int64     `json:"expected_version"`
		Enabled   *bool      `json:"enabled"`
		Hours     *int       `json:"interval_hours"`
		Effective *time.Time `json:"effective_at"`
	}
	var receipt struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Version *int64 `json:"version"`
	}
	if json.Unmarshal(output, &receipt) != nil {
		return
	}
	summary := gin.H{}
	if receipt.Version != nil {
		summary["version"] = *receipt.Version
	}
	if json.Unmarshal(input, &command) == nil {
		if command.Expected != nil {
			summary["expected_version"] = *command.Expected
		}
		if command.Enabled != nil {
			summary["enabled"] = *command.Enabled
		}
		if command.Hours != nil {
			summary["interval_hours"] = *command.Hours
		}
		if command.Effective != nil {
			summary["effective_at"] = *command.Effective
		}
	}
	if receipt.ID != "" {
		summary["id"] = receipt.ID
	}
	if receipt.Status != "" {
		summary["status"] = receipt.Status
	}
	c.Set("staff-activity-receipt", summary)
}

// Only successful staff mutations on operator resources are traced.
func (a *Application) recordStaffActivity(c *gin.Context) {
	c.Next()
	if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead || c.Writer.Status() >= 300 || c.IsAborted() {
		return
	}
	path := operatorActionPath(c.FullPath())
	parts := strings.Split(path, "/")
	if path == "" || slices.Contains(parts, "preview") || slices.Contains(parts, "quote") {
		return
	}
	// Keep the route template rather than a URL provided by the staff
	// client. Only resource IDs can serve as a subject, never file names.
	target := ""
	for _, param := range c.Params {
		if param.Key != "operatorId" && strings.HasSuffix(strings.ToLower(param.Key), "id") {
			target = param.Value
		}
	}
	record := newActivity(c, c.Param("operatorId"), subject(c).Staff.ID, "staff", path, target)
	if value, exists := c.Get("staff-activity-receipt"); exists {
		summary := value.(gin.H)
		if record.Target == "" {
			record.Target, _ = summary["id"].(string)
		}
		record.Summary = opJSON(summary)
	}
	if id, e := uuid.Parse(c.GetHeader("Idempotency-Key")); e == nil {
		raw := id.String()
		record.CommandID = &raw
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(c.Request.Context()), 2*time.Second)
	defer cancel()
	if e := a.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&record).Error; e != nil {
		_ = c.Error(e)
	}
}

func (a *Application) operatorActivity(c *gin.Context) {
	i, ok := a.operationOwner(c)
	if !ok {
		return
	}
	p := opParams{}
	for k, vs := range c.Request.URL.Query() {
		if len(vs) != 1 {
			handleError(c, organization.ErrInvalidInput)
			return
		}
		switch k {
		case "from", "to", "staff_id", "method", "request_id", "result", "task_ref", "target", "tool_id", "cursor":
			p[k] = vs[0]
		case "source":
			if !slices.Contains([]string{"tool", "staff", "credential"}, vs[0]) {
				handleError(c, organization.ErrInvalidInput)
				return
			}
			p[k] = vs[0]
		default:
			handleError(c, organization.ErrInvalidInput)
			return
		}
	}
	for _, k := range []string{"staff_id", "tool_id"} {
		if p.has(k) {
			if _, e := uuid.Parse(p.str(k)); e != nil {
				handleError(c, organization.ErrInvalidInput)
				return
			}
		}
	}
	o := operationCall{a: a, c: c, ctx: c.Request.Context(), tx: a.DB.WithContext(c.Request.Context()), operationIdentity: i, actor: i.member.StaffID, p: p, spec: operationIndex["audit.list"], asOf: time.Now().UTC()}
	if e := o.initPage(); e != nil {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	out, e := o.auditList(true)
	if e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, out)
}

func (o *operationCall) auditList(human bool) (gin.H, error) {
	q := o.tx.Omit("receipt", "fingerprint").Where("operator_id=? AND created_at<=?", o.op.ID, o.asOf)
	if !human {
		q = q.Where("source<>'credential'")
	}
	p := o.p
	for _, k := range []string{"staff_id", "source", "target", "request_id", "result", "task_ref", "method"} {
		if p.has(k) {
			q = q.Where(k+"=?", p.str(k))
		}
	}
	if p.has("tool_id") {
		q = q.Where("key_id=?", p.str("tool_id"))
	}
	if p.has("from") {
		q = q.Where("created_at>=?", p.when("from"))
	}
	if p.has("to") {
		q = q.Where("created_at<?", p.when("to"))
	}
	if o.position.ID != "" {
		q = q.Where("(created_at,id)<(?,?)", o.position.At, o.position.ID)
	}
	rows := []operationActivity{}
	if err := q.Order("created_at DESC,id DESC").Limit(o.limit + 1).Find(&rows).Error; err != nil {
		return nil, err
	}
	if !human {
		for j := range rows {
			o.filterActivity(&rows[j])
		}
	}
	return opChronological(o, rows, func(v operationActivity) (string, time.Time) { return v.ID, v.CreatedAt }), nil
}

// An old audit event must not restore the business data access of its author.
// An auditor without permission to perform an action can still identify its
// source, version, time and outcome. Credentials and receipts are never read.
func (o *operationCall) filterActivity(row *operationActivity) {
	if row.Source != "tool" {
		return
	}
	summary := opObject(row.Summary)
	if !o.may(row.Method) || row.Method == "export.create" && summary["request_scope"] != nil && summary["request_scope"] != "self" && !o.may("request.list") {
		summary = gin.H(opParams(summary).selectFields("version", "plan_id", "plan_ids", "status", "error_code", "http_status", "count", "effective_at"))
	} else {
		o.filterImpact(summary)
	}
	row.Summary = opJSON(summary)
}

func (o *operationCall) filterImpact(result gin.H) {
	if impact, ok := result["impact"].(map[string]any); ok && !o.may("operator.list") {
		delete(impact, "affected_operator_ids")
	}
}

func opChronological[T any](o *operationCall, rows []T, key func(T) (string, time.Time)) gin.H {
	var next string
	var at time.Time
	if len(rows) > o.limit {
		rows = rows[:o.limit]
		next, at = key(rows[len(rows)-1])
	}
	if rows == nil {
		rows = []T{}
	}
	return o.page(rows, next, at)
}

func opObject(v any) gin.H {
	var out gin.H
	d := json.NewDecoder(strings.NewReader(string(opJSON(v))))
	d.UseNumber()
	if e := d.Decode(&out); e != nil {
		panic(e)
	}
	return out
}
