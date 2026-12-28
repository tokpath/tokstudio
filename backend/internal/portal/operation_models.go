package portal

import (
	"bytes"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func (o *operationCall) handleModels() (gin.H, error) {
	ctx, actor, p, cat := o.ctx, o.op.ID, o.p, o.catalog()
	id, version := p.str("model_id"), uint64(p.num("expected_version"))
	switch o.spec.Method {
	case "model.list", "model.get", "model.check", "route.list", "route.get":
		return o.reviewList()
	case "model.batchCreate":
		rows, e := cat.CreatePublicModelDrafts(ctx, actor, p.str("pool_id"), p.strings("call_names"))
		if e != nil {
			return nil, e
		}
		out := []gin.H{}
		changed := false
		for i, v := range rows {
			if v.Status == "archived" {
				return nil, &partnerError{Status: 409, Code: "call_name_reserved", Message: "归档模型仍保留调用名，请先恢复模型。", Details: gin.H{"model_id": v.ID, "call_name": v.CallName}}
			}
			h := gin.H{"call_name": v.CallName, "index": i, "status": v.Status}
			if v.Status == "created" {
				changed = true
				if o.preview() {
					h["status"] = "preview"
				}
			}
			if !o.preview() || v.Status != "created" {
				h["model_id"] = v.ID
			}
			out = append(out, h)
		}
		result := gin.H{"items": out, "pool_id": p.str("pool_id")}
		if !changed {
			result["status"] = "unchanged"
		}
		return result, nil
	case "route.save":
		policy, e := cat.RoutingPolicy(ctx, id)
		if e != nil {
			return nil, e
		}
		if e = checkOpVersion(p, int64(policy.Version)); e != nil {
			return nil, e
		}
		route := catalog.RouteConfiguration{PublicModelID: id, Strategy: p.str("strategy")}
		for _, b := range p.items("bindings") {
			route.Bindings = append(route.Bindings, catalog.RouteBinding{SupplierModelID: b.str("supplier_model_id"), Enabled: b.flag("enabled")})
		}
		if p.has("keep_price_version") {
			// Route-only maintenance must not refresh the price book, change
			// the pricing template or silently add/drop a priced operation.
			if _, e = cat.LockRevisionForWrite(ctx); e != nil {
				return nil, e
			}
			before, err := o.priceRows()
			if err != nil {
				return nil, err
			}
			if len(before) != 1 || before[0]["price_version"] != uint64(p.num("keep_price_version")) {
				return nil, catalog.ErrCatalogVersion
			}
			if err = cat.SaveRouteConfiguration(ctx, actor, route, version); err != nil {
				return nil, err
			}
			after, err := o.priceRows()
			if err != nil {
				return nil, err
			}
			if !bytes.Equal(opJSON(before), opJSON(after)) {
				return nil, opInvalid("keep_price_version")
			}
		} else if _, e = o.a.catalogCommand(ctx, o.tx, o.op, o.actor, "routes", opJSON(gin.H{"route": route, "expected_version": version})); e != nil {
			return nil, e
		}
		return o.reviewList()
	}
	model, e := cat.PublicModel(ctx, id)
	if e != nil {
		return nil, e
	}
	have := model.Version
	if o.spec.Method == "model.archive" || o.spec.Method == "model.restore" {
		have = model.ArchiveVersion
	}
	if e = checkOpVersion(p, int64(have)); e != nil {
		return nil, e
	}
	switch o.spec.Method {
	case "model.update":
		if p.has("operations") != (p.str("capability_mode") == "manual") {
			return nil, opInvalid("operations")
		}
		if p.has("reference_provider") != p.has("reference_model") || p.has("reference_model") && (p.str("reference_provider") == "" || p.str("reference_model") == "") {
			return nil, opInvalid("reference_model")
		}
		if !p.has("reference_model") && !p.has("forwarding") && !p.has("capability_mode") {
			return nil, opInvalid("model_id")
		}
		if p.has("reference_model") {
			model.OfficialProvider, model.OfficialModel = p.str("reference_provider"), p.str("reference_model")
		}
		if !p.has("reference_model") && !p.has("capability_mode") {
			item, e := o.reviewList()
			if e == nil {
				item["status"] = "unchanged"
			}
			return item, e
		}
		if p.has("capability_mode") {
			model.CapabilityMode = p.str("capability_mode")
			model.Capabilities = nil
			for _, op := range p.strings("operations") {
				model.Capabilities = append(model.Capabilities, modelruntime.Capability{Operation: modelruntime.Operation(op)})
			}
		}
		// Preserve the stored template and any auto-pricing designation. This method
		// does not give its caller permission to submit a billing profile.
		model.Billing = nil
		in := gin.H{"model": model, "expected_version": version, "effective_at": p.when("effective_at"), "evidence": "operation:" + o.id}
		v, err := o.a.catalogCommand(ctx, o.tx, o.op, o.actor, "catalog", opJSON(in))
		if err != nil {
			return nil, err
		}
		if plan := v.(gin.H); plan["status"] != "saved" {
			return gin.H{"model_id": id, "status": "scheduled", "plan_id": plan["id"], "effective_at": p.when("effective_at")}, nil
		}
	case "model.setEnabled":
		if model.ArchivedAt == nil && model.Enabled == p.flag("enabled") {
			item, e := o.reviewList()
			if e == nil {
				item["status"] = "unchanged"
			}
			return item, e
		}
		e = cat.SetPublicModelEnabled(ctx, actor, id, p.flag("enabled"), version)
	case "model.archive":
		_, e = cat.ArchivePublicModel(ctx, actor, id, version)
	case "model.restore":
		if _, e = cat.RestorePublicModel(ctx, actor, id, version); e == nil {
			e = o.a.refreshOfficialPoolPrices(ctx, o.tx, true, []string{id})
		}
	default:
		return nil, organization.ErrForbidden
	}
	if e != nil {
		return nil, e
	}
	return o.reviewList()
}

type opReview struct {
	rows  []catalog.ModelReview
	pools map[string]catalog.ModelPoolSummary
	open  bool
}

func (o *operationCall) reviewed() (opReview, error) {
	p, cat := o.p, o.catalog()
	out := opReview{pools: map[string]catalog.ModelPoolSummary{}}
	var e error
	out.rows, e = cat.ReviewModels(o.ctx, o.op.ID, catalog.ReviewFilter{PoolID: p.str("pool_id"), ModelID: p.str("model_id"), GroupID: p.str("group_id"), Search: p.str("query"), Archive: true}, o.asOf)
	if e != nil {
		return out, e
	}
	if p.has("model_id") && len(out.rows) == 0 && !strings.HasSuffix(o.spec.Method, ".list") {
		return out, organization.ErrNotFound
	}
	pool := p.str("pool_id")
	if len(out.rows) == 1 {
		pool = out.rows[0].Model.PoolID
	}
	pools, e := cat.ModelPoolSummaries(o.ctx, o.op.ID, "", pool, "", "", 0)
	if e != nil {
		return out, e
	}
	for _, v := range pools {
		out.pools[v.ID] = v
	}
	if pool != "" && len(pools) == 0 {
		return out, organization.ErrNotFound
	}
	effective, e := o.a.Organization.EffectiveBusinessStatus(o.ctx, o.tx, o.op)
	out.open = effective.Enabled(organization.ModelUsage)
	return out, e
}

func modelOperations(caps []modelruntime.Capability) []string {
	out := make([]string, 0, len(caps))
	for _, c := range caps {
		out = append(out, string(c.Operation))
	}
	return out
}

func (o *operationCall) modelCard(v catalog.ModelReview, pool catalog.ModelPoolSummary, open bool) gin.H {
	m := v.Model
	issues := []string{}
	enabled := m.Enabled && m.ArchivedAt == nil
	if m.ArchivedAt != nil {
		issues = append(issues, "archived")
	} else if !m.Enabled {
		issues = append(issues, "disabled")
	}
	if len(m.Capabilities) == 0 {
		issues = append(issues, "capabilities_missing")
	}
	if len(v.Routed) == 0 {
		issues = append(issues, "route_unavailable")
	}
	if v.Price.Status == "missing" {
		issues = append(issues, "price_missing")
	}
	checks := []gin.H{}
	for _, cap := range m.Capabilities {
		issue := ""
		if !v.Routed[cap.Operation] {
			issue = "route_unavailable"
		} else if !v.Ready[cap.Operation] {
			issue = "price_missing"
		}
		checks = append(checks, gin.H{"operation": cap.Operation, "ready": v.Ready[cap.Operation], "issue": issue})
	}
	sale := enabled && pool.ListingEnabled && len(v.Ready) > 0
	if !pool.ListingEnabled && o.op.Kind != organization.Platform {
		issues = append(issues, "unlisted")
	}
	if !open {
		issues = append(issues, "business_closed")
	}
	if len(v.Ready) < len(m.Capabilities) {
		issues = append(issues, "capability_incomplete")
	}
	r := gin.H{"model_id": m.ID, "pool_id": m.PoolID, "group_id": groupKey(pool.GroupID), "call_name": m.CallName, "enabled": enabled, "archived": m.ArchivedAt != nil,
		"version": m.Version, "archive_version": m.ArchiveVersion, "operations": modelOperations(m.Capabilities), "capability_mode": m.CapabilityMode,
		"checks": checks, "issues": issues, "price_status": v.Price.Status, "configured": len(v.Ready) > 0, "business_open": open,
		"listing_enabled": pool.ListingEnabled, "sale": sale, "callable": sale && open, "verification": "not_probed"}
	if o.op.Kind == organization.Platform && o.has("catalog.manage") {
		r["forwarding"], r["effective_forwarding"], r["route_version"] = catalog.ForwardAuto, catalog.ForwardAuto, v.Policy.Version
		r["reference_model"], r["reference_provider"] = m.OfficialModel, m.OfficialProvider
		r["route_operations"] = modelOperations(m.RouteCapabilities)
		if strings.HasPrefix(o.spec.Method, "route.") {
			r["bindings"], r["strategy"], r["version"], r["model_version"] = v.Routes, v.Policy.Strategy, v.Policy.Version, m.Version
		}
	}
	return r
}

func (o *operationCall) reviewList() (gin.H, error) {
	if o.spec.writes() {
		o.asOf = time.Now().UTC()
	}
	snapshot, e := o.reviewed()
	if e != nil {
		return nil, e
	}
	rows := []gin.H{}
	view, state := o.p.str("view"), o.p.str("state")
	for _, v := range snapshot.rows {
		m := v.Model
		item := o.modelCard(v, snapshot.pools[m.PoolID], snapshot.open)
		if !strings.HasSuffix(o.spec.Method, ".list") {
			return item, nil
		}
		if (view == "sale" || view == "callable") && item[view] != true {
			continue
		}
		if state == "archived" && m.ArchivedAt == nil || state == "disabled" && (m.ArchivedAt != nil || m.Enabled) || state == "enabled" && item["enabled"] != true || state == "missing_price" && v.Price.Status != "missing" {
			continue
		}
		rows = append(rows, item)
	}
	return opSlice(o, rows, func(r gin.H) string { return r["model_id"].(string) })
}

func (o *operationCall) reviewPool() (gin.H, error) {
	pool, e := o.poolViews()
	if e != nil {
		return nil, e
	}
	snapshot, e := o.reviewed()
	if e != nil {
		return nil, e
	}
	counts := map[string]int{}
	ready, sale, callable := 0, 0, 0
	issues := []gin.H{}
	for _, v := range snapshot.rows {
		m := v.Model
		if m.ArchivedAt != nil {
			continue
		}
		card := o.modelCard(v, snapshot.pools[m.PoolID], snapshot.open)
		if card["sale"] == true {
			sale++
		}
		if card["callable"] == true {
			callable++
		}
		if m.Enabled && len(v.Ready) > 0 {
			ready++
			for k := range v.Ready {
				counts[string(k)]++
			}
		}
		why := card["issues"].([]string)
		if len(why) > 0 {
			issues = append(issues, gin.H{"model_id": m.ID, "call_name": m.CallName, "issues": why, "checks": card["checks"]})
		}
	}
	pool["capabilities"], pool["issues"], pool["ready_count"] = counts, issues, ready
	pool["sale_count"], pool["callable_count"], pool["business_open"] = sale, callable, snapshot.open
	pool["verification"] = "not_probed"
	pool["authorized"] = true // Visibility already required every link in this operator's supply chain.
	return pool, nil
}
