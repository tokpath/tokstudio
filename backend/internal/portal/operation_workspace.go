package portal

import (
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func (o *operationCall) workspace() (gin.H, error) {
	switch o.spec.Method {
	case "system.info":
		return gin.H{"environment": o.a.operationEnvironment(), "key_name": o.key.Name, "locales": operationLocales, "operator": gin.H{"id": o.op.ID, "kind": o.op.Kind, "name": o.op.Name}}, nil
	case "system.methods":
		items := []gin.H{}
		for _, m := range operationMethods {
			if o.allows(m) && strings.HasPrefix(m.Method, o.p.str("prefix")) {
				items = append(items, m.card())
			}
		}
		return opSlice(o, items, func(item gin.H) string { return item["method"].(string) })
	case "system.describe":
		method := operationIndex[o.p.str("method")]
		if !o.allows(method) {
			return nil, organization.ErrForbidden
		}
		return method.description(), nil
	case "audit.list":
		return o.auditList(false)
	case "audit.get":
		var row operationActivity
		if e := o.tx.Omit("receipt", "fingerprint").Take(&row, "id=? AND operator_id=? AND source<>'credential'", o.p.str("operation_id"), o.op.ID).Error; e != nil {
			return nil, e
		}
		o.filterActivity(&row)
		out := opObject(row)
		if row.Result == "scheduled" {
			plans, e := o.planStatus(row)
			if e != nil {
				return nil, e
			}
			out["plans"] = plans
		}
		return out, nil
	case "overview.get":
		metrics, items, e := o.a.overview(o.c, o.tx, o.op, o.actor, o.asOf, !o.may("report.financial"))
		if e != nil {
			return nil, e
		}
		// A tool has only the chosen methods, even when its issuer is an owner.
		for field, required := range map[string]string{
			"active_partner_keys": "partnerKey.list", "task_exceptions": "job.list",
			"open_routes": "route.list", "public_models": "model.list",
			"pending_order_work": "order.list", "delivering_orders": "order.list",
			"pending_receipt_exceptions": "receipt.exceptions", "pending_commission_withdrawal_work": "payout.list",
		} {
			if !o.may(required) {
				delete(metrics, field)
			}
		}
		if !o.may("route.list") {
			items = slices.DeleteFunc(items, func(row any) bool { v, _ := row.(gin.H); return v["status"] == "open_route" })
		}
		return gin.H{"summary": metrics, "items": items, "as_of": o.asOf}, nil
	case "reference.list":
		return o.references()
	}
	return nil, organization.ErrForbidden
}

func (o *operationCall) references() (gin.H, error) {
	var query string
	args := []any{o.op.ID}
	// A reference lookup cannot enumerate data sources that were never
	// granted to this tool. In particular, customer choices include email.
	method := map[string]string{"buyer": "operator.list", "customer": "customer.list", "recipient": "notice.announce", "supplier": "supplier.list", "model": "model.list", "invoice": "purchaseInvoice.list"}[o.p.str("purpose")]
	if err := o.require(method); err != nil {
		return nil, err
	}
	switch o.p.str("purpose") {
	case "buyer":
		query = "SELECT id::text,name FROM organization_operators WHERE parent_operator_id=?"
	case "customer":
		query = `SELECT c.id::text,concat_ws(' · ',c.display_name,e.email_normalized) AS name FROM organization_service_ownerships own JOIN organization_customers c ON c.id=own.customer_id LEFT JOIN organization_customer_identities e ON e.customer_id=c.id AND e.is_current WHERE own.operator_id=? AND own.ended_at IS NULL`
	case "recipient":
		query = `SELECT c.id::text,c.display_name AS name FROM organization_service_ownerships own JOIN organization_customers c ON c.id=own.customer_id WHERE own.operator_id=? AND own.ended_at IS NULL
   UNION ALL SELECT s.id::text,s.display_name FROM organization_staff_memberships m JOIN portal_staff s ON s.id=m.staff_id WHERE m.operator_id=? AND m.status='active' AND s.status='active'`
		args = append(args, o.op.ID)
	case "supplier":
		if !o.has("catalog.manage") || o.op.Kind != organization.Platform {
			return nil, organization.ErrForbidden
		}
		rows, e := o.a.Catalog.AdminCredentials(o.ctx, o.op.ID)
		if e != nil {
			return nil, e
		}
		items := []gin.H{}
		for _, v := range rows {
			if strings.Contains(strings.ToLower(v.Name+" "+v.ID), strings.ToLower(o.p.str("query"))) {
				items = append(items, gin.H{"id": v.ID, "name": v.Name})
			}
		}
		return opSlice(o, items, func(item gin.H) string { return item["id"].(string) })
	case "model":
		if !o.has("catalog.manage") || o.op.Kind != organization.Platform {
			return nil, organization.ErrForbidden
		}
		query = `SELECT m.id::text,p.name||' · '||m.call_name AS name FROM tokenhub_public_models m JOIN tokenhub_model_pools p ON p.id=m.pool_id WHERE m.archived_at IS NULL`
		args = nil
	case "invoice":
		query = `SELECT o.id::text,trim_scale(o.quantity)::text||' ATG · '||o.currency||' '||trim_scale(o.amount)::text AS name FROM atg_supplies o WHERE o.buyer_id=? AND o.reversed_at IS NULL AND NOT EXISTS(SELECT 1 FROM operations_invoice_orders l JOIN operations_invoices i ON i.id=l.invoice_id WHERE l.order_id=o.id AND i.party_kind='procurement' AND i.state NOT IN ('rejected','voided'))`
	default:
		return nil, opInvalid("purpose")
	}
	type choice struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	items := []choice{}
	args = append(args, o.position.ID, o.p.str("query"), o.limit+1)
	if e := o.tx.Raw("SELECT id,name FROM ("+query+") choices WHERE id>? AND strpos(lower(name||' '||id),lower(?))>0 ORDER BY id LIMIT ?", args...).Scan(&items).Error; e != nil {
		return nil, e
	}
	next := ""
	if len(items) > o.limit {
		items = items[:o.limit]
		next = items[len(items)-1].ID
	}
	return o.page(items, next, time.Time{}), nil
}
