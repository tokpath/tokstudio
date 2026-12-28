package portal

import (
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func (o *operationCall) pricing() (gin.H, error) {
	p, cat := o.p, o.catalog()
	if o.spec.Method == "price.setPoolMultiplier" {
		return o.pricePool()
	}
	rows, e := o.priceRows()
	if e != nil {
		return nil, e
	}
	if o.spec.Method == "price.list" {
		return opSlice(o, rows, func(x gin.H) string { return x["model_id"].(string) })
	}
	if len(rows) != 1 {
		return nil, organization.ErrNotFound
	}
	before := rows[0]
	if o.spec.Method == "price.get" {
		return before, nil
	}
	if e := checkOpVersion(p, int64(before["price_version"].(uint64))); e != nil {
		return nil, e
	}
	ctx, at, id, rev := o.ctx, p.when("effective_at"), p.str("model_id"), before["model_version"].(uint64)
	if !at.IsZero() && !at.After(o.asOf) {
		return nil, opInvalid("effective_at")
	}
	controller := *o.a.CatalogChanges
	controller.Catalog = cat
	var result gin.H
	switch o.spec.Method {
	case "price.followPool":
		when := at
		if when.IsZero() {
			when = o.asOf
		}
		if _, e = cat.ResolveInheritedPoolPrice(ctx, cat.ServiceScope(), id, when); e != nil {
			return nil, e
		}
		plan, changed, e := controller.RestorePoolPricing(ctx, o.op.ID, id, rev, []string{""}, at)
		if e != nil {
			return nil, e
		}
		if !changed {
			before["status"] = "unchanged"
			return before, nil
		}
		result = commandResult(plan, "published")
	case "price.setModel":
		if !p.has("price") && !p.has("billing") || p.has("billing") != p.has("operations") {
			return nil, opInvalid("billing")
		}
		var input struct {
			Operations []modelruntime.Operation     `json:"operations"`
			Billing    *modelruntime.BillingProfile `json:"billing"`
			Price      *struct {
				Layer          string                     `json:"layer"`
				EndsAt         *time.Time                 `json:"ends_at"`
				Components     []catalog.ComponentRate    `json:"components"`
				ContextTiers   []catalog.ContextPriceTier `json:"context_tiers"`
				WorkdayWindows []catalog.WorkdayWindow    `json:"workday_windows"`
			} `json:"price"`
		}
		if json.Unmarshal(opJSON(p), &input) != nil {
			return nil, opInvalid("price")
		}
		canBill := o.has("catalog.manage") && o.may("model.update")
		if input.Billing != nil && !canBill {
			return nil, organization.ErrForbidden
		}
		if !canBill {
			ctx = catalog.WithoutResolutionChanges(ctx)
		}
		var book *catalog.PriceVersion
		if v := input.Price; v != nil {
			if v.Layer == "" {
				v.Layer = "regular"
			}
			book = &catalog.PriceVersion{Layer: v.Layer, Scope: cat.ServiceScope(), EndsAt: v.EndsAt, Rule: catalog.PriceRule{Mode: "manual", Components: v.Components, ContextTiers: v.ContextTiers, WorkdayWindows: v.WorkdayWindows}}
		}
		change := catalog.ModelPricingPublication{ModelID: id, ExpectedVersion: rev, Operations: input.Operations, EffectiveAt: at, Evidence: "operation:" + o.id}
		value, e := o.a.publishModelPricing(ctx, o.tx, o.op, o.actor, controller, change, input.Billing, book, nil)
		if e != nil {
			return nil, e
		}
		result = value.(gin.H)
	default:
		return nil, organization.ErrForbidden
	}
	o.asOf = time.Now().UTC()
	after, e := o.priceRows()
	if e != nil {
		return nil, e
	}
	if len(after) != 1 {
		return nil, organization.ErrNotFound
	}
	out := after[0]
	out["previous_price_version"] = before["price_version"]
	if o.preview() {
		out["previous_components"] = before["components"]
		out["previous_billing"] = before["billing"]
		if p.has("billing") {
			out["proposed_billing"] = p["billing"]
			out["proposed_operations"] = p["operations"]
		}
		if p.has("price") {
			out["proposed_price"] = p["price"]
		}
		// A scheduled manual change can remain in the notification queue
		// until its effective time. Keep current and proposed values separate.
		if !at.IsZero() && o.spec.Method == "price.followPool" {
			resolved, err := cat.ResolveInheritedPoolPrice(ctx, cat.ServiceScope(), id, at)
			if err != nil {
				return nil, err
			}
			proposal, err := resolved.DisplayRule()
			if err != nil {
				return nil, err
			}
			out["proposed_price"] = proposal
		}
	}
	if !at.IsZero() {
		out["status"], out["effective_at"] = "scheduled", at
		if !o.preview() {
			out["plan_id"] = result["id"]
		}
	}
	return out, nil
}

func (o *operationCall) pricePool() (gin.H, error) {
	p, ctx, cat := o.p, o.ctx, o.catalog()
	id, at := p.str("pool_id"), p.when("effective_at")
	if !at.IsZero() && !at.After(o.asOf) {
		return nil, opInvalid("effective_at")
	}
	version, e := cat.PoolPriceRevision(ctx, o.op.ID, id)
	if e != nil {
		return nil, e
	}
	if e = checkOpVersion(p, int64(version)); e != nil {
		return nil, e
	}
	previous := map[string]gin.H{}
	if o.preview() {
		initial, err := o.priceRows()
		if err != nil {
			return nil, err
		}
		for _, v := range initial {
			previous[v["model_id"].(string)] = v
		}
	}
	controller := *o.a.CatalogChanges
	controller.Catalog = cat
	raw, e := o.a.publishPoolPriceCommand(ctx, o.tx, o.op, controller, "pool_pricing", opJSON(gin.H{
		"pool_id": id, "expected_version": version, "effective_at": at, "targets": []catalog.PoolPriceTarget{{Multiplier: p.str("multiplier")}},
	}))
	if e != nil {
		return nil, e
	}
	receipt := raw.(gin.H)
	rev, e := cat.PoolPriceRevision(ctx, o.op.ID, id)
	if e != nil {
		return nil, e
	}
	o.asOf = at
	if at.IsZero() {
		o.asOf = time.Now().UTC()
	}
	rows, e := o.priceRows()
	if e != nil {
		return nil, e
	}
	items := []gin.H{}
	missing, exceptions, following := 0, 0, 0
	for _, v := range rows {
		if v["archived"] == true {
			continue
		}
		switch v["price_status"] {
		case "inherited":
			following++
		case "missing":
			missing++
		default:
			exceptions++
		}
		item := gin.H{"model_id": v["model_id"], "call_name": v["call_name"], "price_status": v["price_status"], "missing_reason": v["missing_reason"], "components": v["components"]}
		if old, ok := previous[v["model_id"].(string)]; ok {
			item["previous_components"] = old["components"]
			item["previous_price_status"] = old["price_status"]
		}
		items = append(items, item)
	}
	out := gin.H{"pool_id": id, "price_version": rev, "multiplier": p.str("multiplier"), "items": items, "following_count": following, "missing_count": missing, "preserved_count": exceptions}
	if receipt["status"] == "unchanged" {
		out["status"] = "unchanged"
	} else if !at.IsZero() {
		out["status"], out["effective_at"] = "scheduled", at
		if !o.preview() {
			out["plan_id"] = receipt["id"]
		}
	}
	return out, nil
}
