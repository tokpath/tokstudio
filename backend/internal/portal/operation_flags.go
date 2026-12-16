package portal

import (
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

// Validate each explicit pair against the same catalog revision. A failed
// transaction must not report an earlier row as successfully changed.
func (o *operationCall) publishPoolFlags() (gin.H, error) {
	p, cat, ctx := o.p, o.catalog(), o.ctx
	targets := p.items("targets")
	if !p.has("targets") {
		targets = []opParams{p}
	}
	auth := strings.HasSuffix(o.spec.Method, "Authorization")
	name := "listing"
	if auth {
		name = "authorization"
	}
	enabled, at := p.flag("enabled"), p.when("effective_at").UTC().Truncate(time.Microsecond)
	seen := map[modelFlagKey]bool{}
	buyers, ids := []string{}, []string{}
	keys := []modelFlagKey{}
	for _, item := range targets {
		k := modelFlagKey{item.str("pool_id"), item.str("buyer_id")}
		if seen[k] {
			return nil, opInvalid("targets")
		}
		seen[k] = true
		keys = append(keys, k)
		ids = append(ids, k.ModelID)
		if auth {
			buyers = append(buyers, k.BuyerID)
		}
	}
	if _, e := cat.LockRevisionForWrite(ctx); e != nil {
		return nil, e
	}
	if auth {
		allowed, e := modelFlagBuyers(o.tx, o.op.ID, buyers)
		if e != nil {
			return nil, e
		}
		for _, id := range buyers {
			if !allowed[id] {
				return nil, organization.ErrForbidden
			}
		}
	}
	states, e := (modelFlagScope{operator: o.op.ID, buyers: buyers, pools: true}).states(o.tx, ids)
	if e != nil {
		return nil, e
	}
	rows := make([]gin.H, len(keys))
	change := []int{}
	var failure error
	for i, k := range keys {
		s := states[k]
		r := gin.H{"index": i, "expected_version": targets[i].num("expected_version"), "pool_id": k.ModelID, "target_enabled": enabled, "status": "not_applied"}
		if auth {
			r["buyer_id"] = k.BuyerID
		}
		rows[i] = r
		if e := requireFlagBatchResource(ctx, cat, o.op.ID, k.ModelID, true, enabled); e != nil {
			r["status"] = "authorization_required"
			if failure == nil {
				failure = e
			}
			continue
		}
		r[name+"_enabled"], r[name+"_version"] = s.Enabled, s.Version
		if s.Plan != nil {
			r["pending"] = gin.H{"enabled": s.Plan.Enabled, "effective_at": s.Plan.EffectiveAt, "expected_version": s.Plan.ExpectedVersion}
		}
		switch {
		case uint64(targets[i].num("expected_version")) != s.Version:
			r["status"] = "version_conflict"
			if failure == nil {
				failure = catalog.ErrCatalogVersion
			}
		case modelFlagAlreadySet(s, enabled, at):
			r["status"] = "unchanged"
		case at.IsZero() && (s.Version != 0 || s.Plan != nil || !enabled):
			r["status"] = "effective_time_required"
			if failure == nil {
				failure = catalog.ErrEffectiveTimeRequired
			}
		default:
			change = append(change, i)
		}
	}
	if failure != nil {
		o.details = gin.H{"items": rows}
		return nil, failure
	}
	controller := *o.a.CatalogChanges
	controller.Catalog = cat
	for _, i := range change {
		k := keys[i]
		v := states[k].Version
		var plan catalog.CatalogChange
		if at.IsZero() {
			if auth {
				e = cat.SetPoolAuthorization(ctx, o.op.ID, k.BuyerID, k.ModelID, enabled, v)
			} else {
				e = cat.SetPoolListing(ctx, o.op.ID, k.ModelID, enabled, v)
			}
		} else if auth {
			plan, e = controller.SchedulePoolAuthorization(ctx, o.op.ID, k.BuyerID, k.ModelID, enabled, v, at, "operation:"+o.id)
		} else {
			plan, e = controller.SchedulePoolListing(ctx, o.op.ID, k.ModelID, enabled, v, at, "operation:"+o.id)
		}
		if e != nil {
			for _, v := range rows {
				delete(v, "plan_id")
			}
			rows[i]["status"] = "rejected"
			o.details = gin.H{"items": rows}
			return nil, e
		}
		if plan.ID != "" && !o.preview() {
			rows[i]["plan_id"] = plan.ID
		}
	}
	status := "unchanged"
	if len(change) > 0 {
		status = "applied"
		if !at.IsZero() {
			status = "scheduled"
		}
		for _, i := range change {
			r := rows[i]
			if at.IsZero() {
				r[name+"_enabled"], r[name+"_version"] = enabled, states[keys[i]].Version+1
			} else {
				r["effective_at"] = at
			}
			r["status"] = status
			if o.preview() {
				r["status"] = "preview"
			}
		}
	}
	if p.has("targets") {
		return gin.H{"status": status, "items": rows}, nil
	}
	return rows[0], nil
}
