package portal

import (
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/pagecursor"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

func (o *operationCall) records() (gin.H, error) {
	switch o.spec.Method {
	case "request.get", "request.list":
		return o.requestPage(o.tx)
	case "request.correctCharge":
		return o.correct()
	case "job.get", "job.list", "job.redrive":
		return o.jobs()
	case "ledger.accounts":
		q := o.filter(o.tx.Where("operator_id=?", o.op.ID), "unit", "purpose", "owner_id")
		if v := o.p.str("account_id"); v != "" {
			q = q.Where("id=?", v)
		}
		if !o.p.flag("include_auxiliary") {
			q = q.Scopes(ledger.BusinessAccountScope)
		}
		return opRows(o, q, func(v ledger.Account) gin.H {
			r := opObject(v)
			r["available"] = v.Available()
			return r
		})
	case "ledger.journals":
		return o.journals()
	case "history.list":
		return o.history()
	}
	return nil, organization.ErrForbidden
}

func (o *operationCall) requestPage(db *gorm.DB) (gin.H, error) {
	p := o.p
	to := o.asOf
	if end := p.when("to"); !end.IsZero() && end.Before(to) {
		to = end
	}
	from := usage.ReviewWindowStart(o.asOf)
	if p.str("status") == "metering_exception" || p.str("status") == "awaiting_usage" {
		from = usage.ReviewWindowStart(to)
	}
	if p.has("from") {
		if p.when("from").Before(from) {
			return nil, opInvalid("from")
		}
		from = p.when("from")
	}
	if !to.After(from) {
		return nil, opInvalid("to")
	}
	var pos *pagecursor.Position
	if o.position.ID != "" {
		pos = &pagecursor.Position{At: o.position.At, ID: o.position.ID}
	}
	rows, e := o.a.Usage.ReviewCalls(o.ctx, db, o.op.ID, from, to, o.limit+1, usage.CallFilter{
		CustomerID: p.str("customer_id"), RequestID: p.str("request_id"), Status: p.str("status"), Model: p.str("model_id"),
		KeyID: p.str("key_id"), PoolID: p.str("pool_id"), Source: p.str("source"),
	}, pos)
	if e != nil {
		return nil, e
	}
	view := func(v usage.OperationalUsage) gin.H {
		if o.op.Kind != organization.Platform {
			v.EstimateATG = nil
		}
		r := opObject(v)
		// Keep the original write-off immutable. An earlier correction may have
		// reduced only that write-off, without returning any customer credit.
		r["original_shortfall"] = v.MerchantShortfall
		r["merchant_shortfall"] = v.NetActualATG.Sub(v.NetChargedATG)
		return r
	}
	if o.spec.Method == "request.get" {
		if len(rows) == 0 {
			return nil, organization.ErrNotFound
		}
		item := view(rows[0])
		if err := o.a.callCharges(o.ctx, db, rows[0], item); err != nil {
			return nil, err
		}
		return gin.H{"request": item}, nil
	}
	items := make([]gin.H, 0, len(rows))
	for _, r := range rows {
		items = append(items, view(r))
	}
	result := o.page(items, "", time.Time{})
	if len(rows) > o.limit {
		last := rows[o.limit-1]
		result = o.page(items[:o.limit], last.ID, last.AcceptedAt)
	}
	result["from"], result["to"] = from, to
	return result, nil
}

func (o *operationCall) correct() (gin.H, error) {
	var in usage.ChargeCorrectionInput
	if e := o.p.decode(&in); e != nil {
		return nil, e
	}
	in.ActorID, in.OperatorID, in.BusinessKey = o.actor, o.op.ID, o.businessID
	var own bool
	if e := o.tx.Raw("SELECT EXISTS(SELECT 1 FROM usage_requests r JOIN usage_request_identities i ON i.id=r.id AND i.accepted_at=r.accepted_at WHERE r.id=? AND r.operator_id=?)", in.RequestID, o.op.ID).Scan(&own).Error; e != nil {
		return nil, e
	}
	if !own {
		return nil, organization.ErrNotFound
	}
	row, e := o.a.Usage.CorrectCustomerCharge(o.ctx, o.tx, in)
	if e != nil {
		return nil, e
	}
	var after usage.Request
	if e = o.tx.Select("actual_atg,charged_atg,corrected_atg,corrected_charged_atg").Take(&after, "operator_id=? AND id=? AND accepted_at=(SELECT accepted_at FROM usage_request_identities WHERE id=?)", o.op.ID, in.RequestID, in.RequestID).Error; e != nil {
		return nil, e
	}
	due, charged := after.ActualATG.Sub(after.CorrectedATG), after.ChargedATG.Sub(after.CorrectedChargedATG)
	out := gin.H{"request_id": in.RequestID, "amount_atg": row.AmountATG, "returned_atg": row.ReturnedATG, "net_charged_atg": charged, "net_actual_atg": due, "merchant_shortfall": due.Sub(charged)}
	if !o.preview() {
		out["correction_id"] = row.ID
	}
	return out, nil
}

func (o *operationCall) jobs() (gin.H, error) {
	id := o.p.str("job_id")
	rows, err := taskExceptionRows(o.tx, taskCursor{o.position.At, o.position.ID}, o.asOf, id, o.limit+1)
	if err != nil {
		return nil, err
	}
	if id != "" && len(rows) == 0 {
		return nil, organization.ErrNotFound
	}
	items := []gin.H{}
	for i, v := range rows {
		if i == o.limit {
			last := rows[i-1]
			return o.page(items, last.ID, *last.ExhaustedAt), nil
		}
		reason := ""
		if v.CurrentStatus != "dead" || v.CurrentJobID != v.ID {
			reason = "automatic_retry"
		} else if v.MaxAttempts+3 > jobs.MaxAttempts {
			reason = "recovery_limit"
		}
		if o.spec.Method == "job.redrive" {
			if reason != "" {
				return nil, organization.ErrConflict
			}
			if e := o.a.redriveTask(o.tx, id); e != nil {
				return nil, e
			}
			return gin.H{"job_id": id, "status": "queued"}, nil
		}
		item := gin.H{"job_id": v.ID, "kind": v.Kind, "name": taskName(v.Kind), "attempts": v.Attempts, "max_attempts": v.MaxAttempts, "status": v.CurrentStatus, "failed_at": v.ExhaustedAt, "failure": taskFailureReason(v.LastError), "can_redrive": reason == "", "blocked_by": reason}
		if id != "" {
			impact, scope, e := o.a.taskImpact(o.ctx, v.Job)
			if e != nil {
				return nil, e
			}
			item["impact_name"], item["impact_scope"] = impact, scope
			return gin.H{"job": item}, nil
		}
		items = append(items, item)
	}
	return o.page(items, "", time.Time{}), nil
}

func (o *operationCall) journals() (gin.H, error) {
	p, op := o.p, o.op.ID
	q := o.filter(o.tx.Where("operator_id=?", op), "business_key", "kind")
	if id := p.str("source_id"); id != "" {
		// An external-wallet reversal points at the original wallet entry.
		// A charge correction records the journal IDs for *both* wallets.
		if _, err := uuid.Parse(id); err == nil {
			q = q.Where(`(source_id=? OR id IN (SELECT jsonb_array_elements_text(reversals)::uuid FROM usage_charge_corrections WHERE operator_id=? AND request_id=?))`, id, op, id)
		} else {
			q = q.Where("source_id=?", id)
		}
	}
	if p.has("from") {
		q = q.Where("created_at>=?", p.when("from"))
	}
	if p.has("to") {
		q = q.Where("created_at<?", p.when("to"))
	}
	if p.has("journal_id") {
		q = q.Where("id=? AND created_at=(SELECT created_at FROM ledger_journal_identities WHERE id=? AND operator_id=?)", p.str("journal_id"), p.str("journal_id"), op)
	}
	if p.has("owner_id") || p.has("account_id") {
		sub := o.tx.Table("ledger_entries e").Select("1").Joins("JOIN ledger_accounts a ON a.id=e.account_id").Where("e.journal_id=ledger_journals.id AND a.operator_id=?", op)
		if p.has("owner_id") {
			sub = sub.Where("a.owner_id=?", p.str("owner_id"))
		}
		if p.has("account_id") {
			sub = sub.Where("a.id=?", p.str("account_id"))
		}
		q = q.Where("EXISTS (?)", sub)
	}
	var rows []ledger.Journal
	if e := o.before(q, "created_at", "id").Find(&rows).Error; e != nil {
		return nil, e
	}
	entries := map[string][]gin.H{}
	if len(rows) > 0 {
		ids := make([]string, 0, len(rows))
		for _, v := range rows {
			ids = append(ids, v.ID)
		}
		var lines []ledger.Entry
		e := o.tx.Table("ledger_entry_identities x").Select("e.*").
			Joins("JOIN ledger_entries e ON e.id=x.id AND e.created_at=x.created_at").
			Joins("JOIN ledger_accounts a ON e.account_id=a.id").Where("a.operator_id=? AND x.journal_id IN ?", op, ids).
			Order("e.journal_id,e.id").Scan(&lines).Error
		if e != nil {
			return nil, e
		}
		for _, v := range lines {
			entries[v.JournalID] = append(entries[v.JournalID], gin.H{"id": v.ID, "account_id": v.AccountID, "unit": v.Unit, "amount": v.Amount, "balance_after": v.BalanceAfter})
		}
	}
	return pageViews(o, rows, func(row ledger.Journal) gin.H {
		result := opObject(row)
		result["entries"] = entries[row.ID]
		return result
	})
}

func (o *operationCall) history() (gin.H, error) {
	view, record, op := o.p.str("view"), o.p.str("record"), o.op.ID
	resource := map[string]string{"orders": "orders", "incoming": "procurement", "commissions": "commissions", "payouts": "withdrawals", "events": "ledger", "receipts": "payments"}[view]
	if !o.has(permissionFor(resource)) {
		return nil, organization.ErrForbidden
	}
	q := o.tx.Where("operator_id=?", op)
	switch view {
	case "orders", "incoming":
		if view == "incoming" {
			q = o.tx.Where("buyer_id=?", op)
		}
		q = q.Table("history_orders").Select(historicalOrdersSQL)
		if record != "" {
			q = q.Where("id=?", record)
		}
		out, e := opRows[historicalOrder](o, q, nil)
		if e != nil {
			return nil, e
		}
		if record != "" {
			var row historicalOrder
			if e = q.Take(&row).Error; e != nil {
				return nil, e
			}
			out["facts"], e = orderTimeline(o.tx, row, op, "", view == "orders" && o.has("payments.manage") && o.may("receipt.exceptions"))
		}
		return out, e
	case "commissions":
		q = q.Table("history_commissions").Select(historicalCommissionSQL)
		if record != "" {
			q = q.Where("order_id=? OR entry_id=? OR event_id=?", record, record, record)
		}
	case "events", "payouts":
		// The immutable historical key is (kind, source_key). Different event
		// kinds can have the same source key and timestamp.
		q = q.Table("history_events").Where("kind<>'notification_preference'").Select(strings.Replace(historicalEventSQL, "source_key AS id", "kind||'/'||source_key AS id", 1) + ",reference,evidence_ref")
		if view == "payouts" {
			q = q.Where("kind='withdrawal'")
		}
		if record != "" {
			q = q.Where("source_key=? OR order_id=? OR receipt_id=? OR parent_ref=?", record, record, record, record)
		}
	case "receipts":
		q = q.Table("history_receipts").Select(historicalReceiptSQL)
		if record != "" {
			q = q.Where("id=? OR verified_order_id=?", record, record)
		}
	default:
		return nil, opInvalid("view")
	}
	// Page on the public, stable key of the projection, not its source table.
	return opRows[historyFact](o, o.tx.Table("(?) AS facts", q), nil)
}
