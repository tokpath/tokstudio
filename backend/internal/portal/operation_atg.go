package portal

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (o *operationCall) atgBusiness() (gin.H, error) {
	p, ctx, op, actor, tx, s := o.p, o.ctx, o.op.ID, o.actor, o.tx, o.a.ATG
	byOp := func() *gorm.DB { return tx.Where("operator_id=?", op) }
	byCustomer := func() *gorm.DB { return o.filter(byOp(), "customer_id") }
	switch o.spec.Method {
	case "gift.list":
		out, e := opRows[atg.Gift](o, o.filter(byCustomer(), "kind"), nil)
		if e != nil {
			return nil, e
		}
		if p.has("customer_id") && o.may("customer.get") {
			var found bool
			if e = tx.Raw("SELECT EXISTS(SELECT FROM organization_service_ownerships WHERE operator_id=? AND customer_id=? AND ended_at IS NULL)", op, p.str("customer_id")).Scan(&found).Error; e != nil {
				return nil, e
			}
			out["customer_found"] = found
		}
		return out, nil
	case "gift.issue":
		var in giftInput
		if e := p.decode(&in); e != nil {
			return nil, e
		}
		g, e := s.Gift(ctx, tx, op, actor, o.businessID, in.CustomerID, in.Kind, in.Reason, in.Quantity)
		r := gin.H{"customer_id": g.CustomerID, "kind": g.Kind, "quantity": g.Quantity}
		if !o.preview() {
			r["gift_id"] = g.ID
		}
		return r, e
	case "inventory.get":
		st, e := s.Stock(ctx, tx, op)
		if e != nil {
			return nil, e
		}
		return opObject(st), nil
	case "supply.incoming", "supply.list":
		incoming := o.spec.Method == "supply.incoming"
		q := tx.Where("supplier_id=?", op)
		if incoming {
			q = tx.Where("buyer_id=?", op)
		} else {
			q = o.filter(q, "buyer_id")
		}
		if id := p.str("supply_id"); id != "" {
			q = q.Where("id=?", id)
		}
		return opRows(o, q.Select(stockProjection(!incoming && o.op.Kind == organization.OEM)), func(v stockReceipt) gin.H { return stockView(v, incoming) })
	case "supply.register":
		var in atg.SupplyInput
		if e := p.decode(&in); e != nil {
			return nil, e
		}
		if in.ReceivedAt.IsZero() {
			return nil, opInvalid("received_at")
		}
		if o.input != nil {
			if _, e := validateSupplyFile(&in, o.input, o.filename, o.media); e != nil {
				return nil, e
			}
		}
		row, e := s.Supply(ctx, tx, op, actor, in)
		if e != nil {
			return nil, e
		}
		r := gin.H{"buyer_id": row.BuyerID, "quantity": row.Quantity, "amount": row.Amount, "currency": row.Currency, "has_proof": row.ProofDigest != ""}
		if !o.preview() {
			r["supply_id"] = row.ID
			if o.input != nil {
				call, cancel := context.WithTimeout(ctx, 6*time.Second)
				defer cancel()
				o.cleanup = func() { o.a.cleanupSupply(ctx, row) }
				if e = o.a.Operations.StoreDocument(call, proofKey(row), o.input); e != nil {
					return nil, e
				}
			}
		}
		return r, nil
	case "supply.proof":
		var row atg.Supply
		if e := tx.Take(&row, "supplier_id=? AND id=? AND proof_digest<>''", op, p.str("supply_id")).Error; e != nil {
			return nil, e
		}
		data, e := o.a.Operations.ReadDocument(ctx, proofKey(row), row.ProofName, row.ProofType, row.ProofDigest)
		if e != nil {
			return nil, e
		}
		return o.file(row.ProofName, row.ProofType, data)
	case "supply.reverse":
		row, e := s.ReverseSupply(ctx, tx, op, actor, p.str("supply_id"), p.str("reason"))
		return gin.H{"supply_id": row.ID, "reversed_at": row.ReversedAt, "quantity": row.Quantity, "buyer_id": row.BuyerID}, e
	case "order.list", "order.get":
		q, e := filteredOrders(byCustomer(), p.str)
		if e != nil {
			return nil, e
		}
		view := func(v orderRow) gin.H {
			r := orderView(v, true, o.spec.Method == "order.get" && o.may("receipt.exceptions"))
			delete(r, "instructions")
			delete(r, "address")
			return r
		}
		if o.spec.Method == "order.list" {
			return opRows(o, q, view)
		}
		var row orderRow
		if e = q.Take(&row).Error; e != nil {
			return nil, e
		}
		return gin.H{"order": view(row)}, nil
	case "receipt.register", "receipt.supplement":
		var row atg.Received
		var e error
		if o.spec.Method == "receipt.register" {
			var in atg.Receipt
			if e = p.decode(&in); e != nil {
				return nil, e
			}
			row, e = s.Receive(ctx, tx, op, actor, in)
		} else {
			row, e = s.Supplement(ctx, tx, op, actor, p.str("receipt_id"), p.str("reason"))
		}
		if e != nil {
			return nil, e
		}
		v := orderView(orderRow{Order: row.Order, Payments: []atg.Payment{row.Payment}}, true, false)
		out := gin.H{"order_id": row.Order.ID, "delivery_status": v["delivery_status"], "payment_status": v["payment_status"], "quantity": row.Order.Quantity}
		if row.Exception != nil {
			out["exception_code"] = row.Exception.ExceptionCode
		}
		if !o.preview() {
			out["receipt_id"] = row.Payment.ID
		}
		return out, nil
	case "receipt.exceptions":
		q := o.filter(byOp(), "order_id").Where("exception_code<>''")
		if id := p.str("receipt_id"); id != "" {
			q = q.Where("id=?", id)
		}
		if p.has("status") {
			q = q.Where("(resolved_at IS NULL)=?", p.str("status") == "pending")
		}
		return o.exceptions(q)
	case "receipt.resolve":
		id := p.str("receipt_id")
		return gin.H{"receipt_id": id, "resolved": true}, s.Resolve(ctx, tx, op, actor, id, p.str("reason"))
	case "sales.get", "sales.quote", "sales.save":
		return o.saleSettings()
	case "payout.list":
		q := o.filter(byCustomer(), "status")
		if id := p.str("payout_id"); id != "" {
			q = q.Where("id=?", id)
		}
		return opRows[atg.Payout](o, q, nil)
	case "payout.destination":
		dest, e := s.Destination(ctx, op, actor, p.str("payout_id"))
		return gin.H{"destination": dest}, e
	case "payout.decide":
		v, e := s.ResolvePayout(ctx, tx, op, actor, p.str("payout_id"), p.str("status"), p.str("note"))
		return gin.H{"payout_id": v.ID, "payout_status": v.Status, "quantity": v.Quantity, "amount": v.Amount, "currency": v.Currency}, e
	case "commission.list":
		return opRows[atg.Commission](o, o.filter(byCustomer(), "order_id"), nil)
	case "campaign.list":
		return opRows[atg.Campaign](o, o.filter(byOp(), "promoter_id", "enabled"), nil)
	case "promotion.getPolicy", "promotion.setPolicy":
		before, e := o.a.Incentives.CurrentPolicy(ctx, tx, op)
		if e != nil {
			return nil, e
		}
		if o.spec.Method == "promotion.getPolicy" {
			return opObject(before), nil
		}
		var in incentives.PolicyInput
		if e = p.decode(&in); e != nil {
			return nil, e
		}
		if e = checkOpVersion(p, before.Version); e != nil {
			return nil, e
		}
		after, e := o.a.Incentives.SetPolicy(ctx, tx, actor, op, in)
		if e != nil {
			return nil, e
		}
		out := opObject(after)
		if o.preview() {
			delete(out, "id")
		}
		return gin.H{"version": after.Version, "before": before, "after": out, "effective_at": after.EffectiveAt}, nil
	case "promotion.grantKOL", "promotion.setStatus":
		customer := p.str("customer_id")
		if e := o.customerOwned(customer); e != nil {
			return nil, e
		}
		if o.spec.Method == "promotion.grantKOL" {
			v, e := o.a.Incentives.GrantQualification(ctx, tx, actor, op, customer, p.str("reason"))
			return gin.H{"qualification": v}, e
		}
		v, e := o.a.Incentives.SetFunctionState(ctx, tx, actor, op, customer, p.str("status"), p.str("evidence"), p.flag("release_blocked"))
		return gin.H{"function": v}, e
	}
	return nil, organization.ErrForbidden
}

func (o *operationCall) saleSettings() (gin.H, error) {
	p, ctx, op, tx, s := o.p, o.ctx, o.op.ID, o.tx, o.a.ATG
	current, e := s.Settings(ctx, tx, op)
	if e != nil {
		return nil, e
	}
	switch o.spec.Method {
	case "sales.get":
		return opObject(current), nil
	case "sales.quote":
		var in struct {
			Quantity atg.Amount `json:"quantity"`
			Currency string     `json:"currency"`
			Tiers    []atg.Tier `json:"tiers"`
		}
		if e = p.decode(&in); e != nil {
			return nil, e
		}
		if !p.has("tiers") {
			in.Tiers = current.Tiers
		}
		price, e := s.TrialPrice(ctx, in.Tiers, in.Currency, in.Quantity)
		if e != nil {
			return nil, e
		}
		return opObject(price), nil
	}
	var in atg.Settings
	if e = p.decode(&in); e != nil {
		return nil, e
	}
	if e = checkOpVersion(p, current.Version); e != nil {
		return nil, e
	}
	in.Version = current.Version
	saved, e := s.SaveSettings(ctx, tx, op, o.actor, in)
	// No payment instructions in durable operation receipts.
	return gin.H{"version": saved.Version, "currencies": saved.Currencies, "tiers": saved.Tiers, "withdrawal_minimum": saved.WithdrawalMinimum, "method_count": len(saved.Methods)}, e
}

func (o *operationCall) exceptions(q *gorm.DB) (gin.H, error) {
	var rows []atg.Payment
	if e := o.before(q, "created_at", "id").Find(&rows).Error; e != nil {
		return nil, e
	}
	ids := []string{}
	for _, v := range rows {
		if v.ResolvedAt == nil && (v.ExceptionCode == "closed" || v.ExceptionCode == "delivery_timeout") {
			ids = append(ids, v.OrderID)
		}
	}
	var stock atg.Stock
	orders := map[string]atg.Order{}
	if len(ids) > 0 {
		var e error
		stock, e = o.a.ATG.Stock(o.ctx, o.tx, o.op.ID)
		if e != nil {
			return nil, e
		}
		var source []atg.Order
		if e = o.tx.Where("operator_id=? AND id IN ?", o.op.ID, ids).Find(&source).Error; e != nil {
			return nil, e
		}
		for _, v := range source {
			orders[v.ID] = v
		}
	}
	return pageViews(o, rows, func(row atg.Payment) gin.H {
		out := opObject(row)
		impact := row.PreviewFor(orders[row.OrderID], stock)
		out["can_supplement"] = impact != nil && impact.After.Sign() >= 0
		if impact != nil {
			out["impact"] = impact
		}
		return out
	})
}
