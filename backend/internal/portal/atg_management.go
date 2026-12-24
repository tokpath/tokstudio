package portal

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

// Keep the actor and operator in the authenticated route. No operation can
// select the issuer, the funds account or a permission in its JSON body.
func (a *Application) operatorATGRoutes(r *gin.RouterGroup) {
	r.GET("/atg/:section", a.operatorATG)
	r.GET("/atg/supplies/:id/proof", a.supplyProof)
	r.GET("/atg/payouts/:id/destination", a.payoutDestination)
	r.POST("/atg/:section", a.atgMutation)
}

func atgPage[T any](c *gin.Context, q *gorm.DB, present func(T) gin.H) {
	const size = 30
	offset, err := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if err != nil || offset < 0 || offset > 1000000 {
		handleError(c, atg.ErrInvalid)
		return
	}
	rows := []T{}
	if err = q.Order("created_at DESC, id DESC").Offset(offset).Limit(size + 1).Find(&rows).Error; err != nil {
		handleError(c, err)
		return
	}
	more := len(rows) > size
	if more {
		rows = rows[:size]
	}
	items := make([]gin.H, 0, len(rows))
	for _, row := range rows {
		if present == nil {
			items = append(items, values(row))
		} else {
			items = append(items, present(row))
		}
	}
	// These are staff views. Resolve one page in a single query, never reveal
	// downstream customer identities or use the returned name as command input.
	if op := c.Param("operatorId"); op != "" && len(items) > 0 {
		section := c.Param("section")
		field := "customer_id"
		switch section {
		case "campaigns":
			field = "promoter_id"
		case "supplies":
			field = "buyer_id"
		case "incoming":
			field = "supplier_id"
		}
		ids := []string{}
		for _, v := range items {
			if id, ok := v[field].(string); ok && id != "" {
				ids = append(ids, id)
			}
		}
		if len(ids) > 0 {
			var names []humanLabelRow
			labels := map[string]string{}
			db := q.Session(&gorm.Session{NewDB: true})
			if field == "buyer_id" || field == "supplier_id" {
				db = db.Table("organization_operators").Select("id,name AS label").Where("id IN ?", ids)
			} else {
				db = db.Table("organization_customers c").Select("c.id,c.display_name AS label").Where("c.id IN ? AND EXISTS(SELECT 1 FROM organization_service_ownerships own WHERE own.customer_id=c.id AND own.operator_id=? AND own.ended_at IS NULL)", ids, op)
			}
			if err := db.Scan(&names).Error; err != nil {
				handleError(c, err)
				return
			}
			for _, v := range names {
				labels[v.ID] = v.Label
			}
			for _, v := range items {
				if id, ok := v[field].(string); ok && labels[id] != "" {
					v["party_name"] = labels[id]
				}
			}
		}
	}
	atgReply(c, gin.H{"items": items, "has_more": more}, nil)
}

type orderRow struct {
	atg.Order
	KVoucher *atg.KVSummary `gorm:"foreignKey:OrderID;references:ID"`
	Payments []atg.Payment  `gorm:"foreignKey:OrderID"`
}

func filteredOrders(q *gorm.DB, get func(string) string) (*gorm.DB, error) {
	if id := get("order_id"); id != "" {
		if _, err := uuid.Parse(id); err != nil {
			return nil, atg.ErrInvalid
		}
		q = q.Where("id=?", id)
	}
	switch status := get("status"); status {
	case "":
	case "expired":
		q = q.Where("(status='expired' OR (status='pending' AND expires_at<=now()))")
	case "pending":
		q = q.Where("status='pending' AND expires_at>now()")
	case "completed", "closed":
		q = q.Where("status=?", status)
	default:
		return nil, atg.ErrInvalid
	}
	const exception = "EXISTS (SELECT 1 FROM atg_receipts r WHERE r.order_id=atg_orders.id AND r.exception_code<>'' AND r.resolved_at IS NULL)"
	switch get("payment_status") {
	case "":
	case "offline_pending":
		q = q.Where(pendingOfflineSQL)
	case "paid":
		q = q.Where("receipt_id IS NOT NULL")
	case "confirming":
		q = q.Where("receipt_id IS NULL AND chain_seen_at IS NOT NULL AND NOT " + exception)
	case "unpaid":
		q = q.Where("receipt_id IS NULL AND chain_seen_at IS NULL AND NOT " + exception)
	case "exception":
		q = q.Where(exception)
	default:
		return nil, atg.ErrInvalid
	}
	switch get("delivery_status") {
	case "":
	case "waiting":
		q = q.Where("status='pending' AND expires_at>statement_timestamp() AND receipt_id IS NULL")
	case "processing":
		q = q.Where("status='pending' AND expires_at>statement_timestamp() AND receipt_id IS NOT NULL")
	case "delivered":
		q = q.Where("status='completed'")
	case "supplemented":
		q = q.Where("completed_at IS NOT NULL AND closed_at IS NOT NULL")
	case "closed":
		q = q.Where("completed_at IS NULL AND (closed_at IS NOT NULL OR expires_at<=statement_timestamp())")
	default:
		return nil, atg.ErrInvalid
	}
	return q.Preload("KVoucher").Preload("Payments", func(tx *gorm.DB) *gorm.DB { return tx.Order("created_at DESC,id DESC") }), nil
}

func ordersPage(c *gin.Context, q *gorm.DB, staff, finance bool) {
	var err error
	q, err = filteredOrders(q, c.Query)
	if err != nil {
		handleError(c, err)
		return
	}
	if staff && c.Query("payment_status") == "" && c.Query("status") == "" {
		q = q.Order("CASE WHEN status='pending' AND receipt_id IS NOT NULL THEN 0 WHEN status='pending' AND expires_at>statement_timestamp() AND snapshot->'quote'->>'provider'='offline' THEN 1 ELSE 2 END")
	}
	atgPage(c, q, func(row orderRow) gin.H { return orderView(row, staff, finance) })
}
func orderView(row orderRow, staff, finance bool) gin.H {
	o := row.Order
	view := purchaseView(o)
	if row.KVoucher != nil {
		view["kvoucher"] = row.KVoucher
		if row.KVoucher.Gross.Sign() > 0 {
			view["payer_fee"] = row.KVoucher.Gross.Sub(o.Amount)
		}
	}
	for _, p := range row.Payments {
		if o.ReceiptID != nil && p.ID == *o.ReceiptID {
			view["paid_at"] = p.PaidAt
			if o.Snapshot.Address != "" {
				if hash := atg.TransactionID(p.Reference); hash != "" {
					view["transaction_id"] = hash
				}
			}
		}
		if p.ExceptionCode != "" && p.ResolvedAt == nil {
			view["has_exception"] = true
			if o.ReceiptID == nil {
				view["payment_status"] = "exception"
				delete(view, "instructions")
				delete(view, "address")
			}
		}
	}
	if staff {
		if !finance {
			delete(view, "transaction_id")
		}
		view["commission_atg"] = o.CommissionATG
		if finance {
			view["receipts"] = row.Payments
		}
		view["delivery_error"] = o.DeliveryError
	}
	return view
}
func atgStaffResource(section string) string {
	switch section {
	case "inventory", "incoming":
		return "procurement"
	case "orders":
		return "orders"
	case "trial-price", "kvoucher", "settings", "receive", "supplies", "reverse", "exceptions", "resolve", "supplement":
		return "payments"
	case "policy", "campaigns", "commissions", "gifts", "function":
		return "marketing"
	case "payouts":
		return "withdrawals"
	}
	return ""
}
func (a *Application) operatorATG(c *gin.Context) {
	section := c.Param("section")
	if section == "history" {
		a.staffATGHistory(c)
		return
	}
	op, actor, ok := a.staffScope(c, atgStaffResource(section))
	if !ok {
		return
	}
	ctx := c.Request.Context()
	db := a.DB.WithContext(ctx)
	if (op.Kind == organization.Platform && section != "supplies") || (op.Kind == organization.Channel && section == "supplies") {
		handleError(c, organization.ErrForbidden)
		return
	}
	byOp := db.Where("operator_id=?", op.ID)
	if id := c.Query("id"); id != "" && (section == "exceptions" || section == "payouts") {
		if _, err := uuid.Parse(id); err != nil {
			handleError(c, atg.ErrInvalid)
			return
		}
		byOp = byOp.Where("id=?", id)
	}
	if selector := strings.TrimSpace(c.Query("customer")); selector != "" && (section == "orders" || section == "campaigns" || section == "commissions" || section == "gifts" || section == "payouts") {
		column := "customer_id"
		if section == "campaigns" {
			column = "promoter_id"
		}
		byOp = byOp.Where("("+column+"::text=? OR "+column+" IN (SELECT i.customer_id FROM organization_customer_identities i WHERE i.brand_id=? AND i.email_normalized=lower(?) AND i.is_current))", selector, op.BrandID, selector)
	}
	switch section {
	case "inventory":
		st, err := a.ATG.Stock(ctx, nil, op.ID)
		atgReply(c, st, err)
	case "settings":
		settings, err := a.ATG.Settings(ctx, nil, op.ID)
		atgReply(c, settings, err)
	case "policy":
		p, err := a.Incentives.CurrentPolicy(ctx, nil, op.ID)
		atgReply(c, p, err)
	case "supplies", "incoming":
		q := db.Where("supplier_id=?", op.ID)
		if section == "incoming" {
			q = db.Where("buyer_id=?", op.ID)
		}
		if supply := c.Query("supply_id"); supply != "" {
			if _, err := uuid.Parse(supply); err != nil {
				handleError(c, atg.ErrInvalid)
				return
			}
			q = q.Where("id=?", supply)
		}
		if buyer := c.Query("buyer_id"); buyer != "" {
			if _, err := uuid.Parse(buyer); err != nil {
				handleError(c, atg.ErrInvalid)
				return
			}
			q = q.Where("buyer_id=?", buyer)
		}
		q = q.Select(stockProjection(section == "supplies" && op.Kind == organization.OEM))
		atgPage(c, q, func(s stockReceipt) gin.H { return stockView(s, section == "incoming") })
	case "orders":
		ordersPage(c, byOp, true, a.Organization.RequirePermission(ctx, nil, actor, op.ID, "payments.manage") == nil)
	case "exceptions":
		if c.Query("status") == "pending" {
			byOp = byOp.Where("resolved_at IS NULL")
		}
		byOp = byOp.Where("exception_code<>''")
		if c.Query("id") == "" {
			atgPage[atg.Payment](c, byOp, nil)
			return
		}
		var row atg.Payment
		if err := byOp.Take(&row).Error; err != nil {
			handleError(c, err)
			return
		}
		impact, err := a.ATG.SupplementPreview(ctx, row)
		item := values(row)
		if impact != nil {
			item["impact"] = impact
		}
		atgReply(c, gin.H{"items": []gin.H{item}, "has_more": false}, err)
	case "gifts":
		atgPage[atg.Gift](c, byOp, nil)
	case "campaigns":
		atgPage[atg.Campaign](c, byOp, nil)
	case "payouts":
		if status := c.Query("status"); status != "" {
			byOp = byOp.Where("status=?", status)
		}
		atgPage[atg.Payout](c, byOp, nil)
	case "commissions":
		atgPage[atg.Commission](c, byOp, nil)
	default:
		fail(c, 404, "not_found", "记录不存在", false)
	}
}

func (a *Application) payoutDestination(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "withdrawals")
	if !ok {
		return
	}
	v, err := a.ATG.Destination(c.Request.Context(), op.ID, actor, c.Param("id"))
	atgReply(c, gin.H{"destination": v}, err)
}

type atgReason struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}
type giftInput struct {
	CustomerID string         `json:"customer_id"`
	Quantity   ledger.Decimal `json:"quantity"`
	Kind       string         `json:"kind"`
	Reason     string         `json:"reason"`
}
type payoutDecision struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	Note   string `json:"note"`
}
type promotionDecision struct {
	CustomerID     string `json:"customer_id"`
	Status         string `json:"status"`
	Evidence       string `json:"evidence"`
	ReleaseBlocked bool   `json:"release_blocked"`
}

func atgCommand[T any](a *Application, c *gin.Context, scope string, fn func(*gorm.DB, T) (any, error)) {
	var in T
	if !body(c, &in) {
		return
	}
	raw, err := a.command(c, scope, in, func(tx *gorm.DB) (any, error) { return fn(tx, in) })
	jsonResponse(c, raw, err)
}

func (a *Application) atgMutation(c *gin.Context) {
	section := c.Param("section")
	op, actor, ok := a.staffScope(c, atgStaffResource(section))
	if !ok {
		return
	}
	if (op.Kind == organization.Platform && section != "supplies" && section != "reverse") || (op.Kind == organization.Channel && (section == "supplies" || section == "reverse")) {
		handleError(c, organization.ErrForbidden)
		return
	}
	ctx := c.Request.Context()
	scope := "manage-atg:" + op.ID + ":" + actor + ":" + section
	switch section {
	case "kvoucher":
		var in atg.KVSetup
		if !body(c, &in) {
			return
		}
		if _, ok := key(c); !ok {
			return
		}
		base := strings.TrimSuffix(a.brandAPIEndpoint(ctx, op.BrandID), "/v1")
		result, err := a.ATG.ConnectKVoucher(ctx, op.ID, actor, base, in)
		atgReply(c, result, err)
	case "trial-price":
		var in struct {
			Quantity ledger.Decimal `json:"quantity"`
			Currency string         `json:"currency"`
			Tiers    []atg.Tier     `json:"tiers"`
		}
		if !body(c, &in) {
			return
		}
		price, err := a.ATG.TrialPrice(ctx, in.Tiers, in.Currency, in.Quantity)
		atgReply(c, price, err)
	case "settings":
		atgCommand(a, c, scope, func(tx *gorm.DB, in atg.Settings) (any, error) { return a.ATG.SaveSettings(ctx, tx, op.ID, actor, in) })
	case "policy":
		atgCommand(a, c, scope, func(tx *gorm.DB, in incentives.PolicyInput) (any, error) {
			return a.Incentives.SetPolicy(ctx, tx, actor, op.ID, in)
		})
	case "function":
		atgCommand(a, c, scope, func(tx *gorm.DB, in promotionDecision) (any, error) {
			return a.Incentives.SetFunctionState(ctx, tx, actor, op.ID, in.CustomerID, in.Status, in.Evidence, in.ReleaseBlocked)
		})
	case "supplies":
		a.supplyCommand(c, scope, op.ID, actor)
	case "reverse":
		atgCommand(a, c, scope, func(tx *gorm.DB, in atgReason) (any, error) {
			return a.ATG.ReverseSupply(ctx, tx, op.ID, actor, in.ID, in.Reason)
		})
	case "gifts":
		atgCommand(a, c, scope, func(tx *gorm.DB, in giftInput) (any, error) {
			return a.ATG.Gift(ctx, tx, op.ID, actor, uuid.NewString(), in.CustomerID, in.Kind, in.Reason, in.Quantity)
		})
	case "receive":
		atgCommand(a, c, scope, func(tx *gorm.DB, in atg.Receipt) (any, error) { return a.ATG.Receive(ctx, tx, op.ID, actor, in) })
	case "supplement":
		atgCommand(a, c, scope, func(tx *gorm.DB, in atgReason) (any, error) {
			return a.ATG.Supplement(ctx, tx, op.ID, actor, in.ID, in.Reason)
		})
	case "resolve":
		atgCommand(a, c, scope, func(tx *gorm.DB, in atgReason) (any, error) {
			return gin.H{"id": in.ID, "status": "resolved"}, a.ATG.Resolve(ctx, tx, op.ID, actor, in.ID, in.Reason)
		})
	case "payouts":
		atgCommand(a, c, scope, func(tx *gorm.DB, in payoutDecision) (any, error) {
			return a.ATG.ResolvePayout(ctx, tx, op.ID, actor, in.ID, in.Status, in.Note)
		})
	default:
		fail(c, http.StatusNotFound, "not_found", "操作不存在", false)
	}
}

type stockReceipt struct {
	atg.Supply
	StockAfter            *ledger.Decimal `json:"stock_after,omitempty"`
	ReversalAfter         *ledger.Decimal `json:"reversal_after,omitempty" gorm:"column:stock_reversal_after"`
	SupplierAfter         *ledger.Decimal `json:"supplier_after,omitempty"`
	SupplierReversalAfter *ledger.Decimal `json:"supplier_reversal_after,omitempty"`
}

func stockProjection(sellerOEM bool) string {
	// Read exact before/after balances from the existing immutable journal.
	// Only expose the buyer's balances to the buyer and its direct supplier.
	balances := func(owner, prefix string) string {
		// Lookup through the posting identity to avoid touching older journal partitions.
		const head = `(SELECT e.balance_after FROM ledger_journal_identities j
            JOIN ledger_entry_identities x ON x.journal_id=j.id
            JOIN ledger_entries e ON e.id=x.id AND e.created_at=x.created_at
            JOIN ledger_accounts a ON a.id=e.account_id AND a.purpose='procurement:atg'
            WHERE j.operator_id=atg_supplies.`
		lookup := head + owner + "_id AND j.business_key="
		return "," + lookup + "'stock:'||atg_supplies.id::text) AS " + prefix + "_after, CASE WHEN reversed_at IS NOT NULL THEN " + lookup + "'stock:reverse:'||atg_supplies.id::text) END AS " + prefix + "_reversal_after"
	}
	projection := "atg_supplies.*" + balances("buyer", "stock")
	if sellerOEM {
		projection += balances("supplier", "supplier")
	}
	return projection
}
func stockView(s stockReceipt, incoming bool) gin.H {
	item := values(s)
	if s.StockAfter != nil {
		item["stock_before"] = s.StockAfter.Sub(s.Quantity)
	}
	if s.ReversalAfter != nil {
		item["reversal_before"] = s.ReversalAfter.Add(s.Quantity)
	}
	if s.SupplierAfter != nil {
		item["supplier_before"] = s.SupplierAfter.Add(s.Quantity)
	}
	if s.SupplierReversalAfter != nil {
		item["supplier_reversal_before"] = s.SupplierReversalAfter.Sub(s.Quantity)
	}
	if incoming {
		delete(item, "proof_name")
		delete(item, "note")
		delete(item, "staff_id")
		delete(item, "reversed_by")
	}
	return item
}
