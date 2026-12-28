package portal

import (
	"errors"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

const ungrouped = "ungrouped"

func groupKey(id string) string {
	if id == "" {
		return ungrouped
	}
	return id
}

func contentView(source string, values map[string]string, lang string) (string, []string) {
	missing := []string{}
	for _, l := range operationLocales {
		if values[l] == "" {
			missing = append(missing, l)
		}
	}
	if lang == "" {
		return source, missing
	}
	if values[lang] != "" {
		return values[lang], missing
	}
	if values["en"] != "" {
		return values["en"], missing
	}
	return source, missing
}

func (o *operationCall) groups() (gin.H, error) {
	p, cat := o.p, o.catalog()
	pools, e := cat.ModelPoolSummaries(o.ctx, o.op.ID, "", "", "", "", 0)
	if e != nil {
		return nil, e
	}
	members := map[string][]gin.H{}
	groups := map[string]catalog.ModelGroup{}
	for _, pool := range pools {
		id := groupKey(pool.GroupID)
		groups[id] = catalog.ModelGroup{ID: id, Name: pool.GroupName, Names: pool.GroupNames, ReviewNames: pool.ReviewNames, Version: pool.GroupVersion}
		members[id] = append(members[id], gin.H{"pool_id": pool.ID, "name": pool.Name, "version": pool.Version})
	}
	// Only the platform may enumerate groups without visible members.
	if o.op.Kind == organization.Platform {
		var all []catalog.ModelGroup
		if e := o.tx.Find(&all).Error; e != nil {
			return nil, e
		}
		for _, g := range all {
			groups[g.ID] = g
		}
	}
	out := []gin.H{}
	for id, g := range groups {
		if g.Names == nil {
			g.Names = map[string]string{}
		}
		display, missing := contentView(g.Name, g.Names, p.str("locale"))
		if id == ungrouped {
			missing = []string{}
		}
		card := gin.H{"group_id": id, "name": g.Name, "display_name": display, "names": g.Names, "missing_locales": missing, "review_locales": g.ReviewNames, "version": g.Version, "pool_count": len(members[id])}
		if o.spec.Method == "group.get" {
			if p.str("group_id") != id {
				continue
			}
			items, e := opSlice(o, members[id], func(x gin.H) string { return x["pool_id"].(string) })
			if e != nil {
				return nil, e
			}
			for k, v := range card {
				items[k] = v
			}
			return items, nil
		}
		terms := []string{id, g.Name, display}
		for _, s := range g.Names {
			terms = append(terms, s)
		}
		if matchesOpSearch(p.str("query"), terms...) {
			out = append(out, card)
		}
	}
	if o.spec.Method == "group.get" {
		return nil, organization.ErrNotFound
	}
	slices.SortFunc(out, func(a, b gin.H) int { return strings.Compare(a["group_id"].(string), b["group_id"].(string)) })
	return opSlice(o, out, func(x gin.H) string { return x["group_id"].(string) })
}

func (o *operationCall) translatePools() (gin.H, error) {
	group := strings.HasPrefix(o.spec.Method, "group.")
	key, field := "pool_id", "descriptions"
	if group {
		key, field = "group_id", "names"
	}
	items := o.p.items("items")
	if !o.p.has("items") {
		items = []opParams{o.p}
	}
	updates := make([]catalog.TranslationUpdate, len(items))
	seen := map[string]bool{}
	for j, p := range items {
		id := p.str(key)
		if seen[id] {
			return nil, opInvalid(key)
		}
		seen[id] = true
		patch := func(k string) map[string]string {
			m, _ := p[k].(map[string]any)
			out := make(map[string]string, len(m))
			for l, v := range m {
				out[l] = v.(string)
			}
			return out
		}
		v := catalog.TranslationUpdate{ID: id, Values: patch(field), ExpectedVersion: uint64(p.num("expected_version")), Replace: o.p.str("mode") == "replace"}
		if !group && strings.HasSuffix(o.spec.Method, "Content") {
			v.PoolNames = patch("names")
		}
		if len(v.Values)+len(v.PoolNames) == 0 {
			return nil, opInvalid(field)
		}
		updates[j] = v
	}
	out := []gin.H{}
	changed := false
	for j, v := range updates {
		r, e := o.catalog().UpdateContent(o.ctx, o.op.ID, group, v)
		if errors.Is(e, catalog.ErrCatalogVersion) {
			return nil, &partnerError{Status: 409, Code: "version_conflict", Message: "记录已变更，请刷新后核对。", Details: gin.H{"index": j, key: v.ID, "expected_version": v.ExpectedVersion, "current_version": r.Version, "items": opFailedItems(items, key, j, "version_conflict")}}
		}
		if e != nil {
			return nil, e
		}
		state := "unchanged"
		if len(r.Updated) > 0 || r.Names != nil && len(r.Names.Updated) > 0 {
			changed = true
			state = "applied"
			if o.preview() {
				state = "preview"
			}
		}
		row := gin.H{key: r.ID, "index": j, "status": state, "version": r.Version, "updated_locales": r.Updated, "skipped_locales": r.Skipped, "review_locales": r.Review}
		if r.Names != nil {
			row["name_changes"] = r.Names
		}
		out = append(out, row)
	}
	if o.p.has("items") {
		result := gin.H{"items": out}
		if !changed {
			result["status"] = "unchanged"
		}
		return result, nil
	}
	return out[0], nil
}

func (o *operationCall) pools() (gin.H, error) {
	p, ctx, cat := o.p, o.ctx, o.catalog()
	switch o.spec.Method {
	case "group.list", "group.get":
		return o.groups()
	case "group.updateNames", "group.batchUpdateNames", "pool.updateDescriptions", "pool.batchUpdateDescriptions", "pool.updateContent", "pool.batchUpdateContent":
		return o.translatePools()
	case "group.create", "group.rename":
		v, e := cat.SaveGroup(ctx, o.op.ID, p.str("group_id"), p.str("name"), uint64(p.num("expected_version")))
		if errors.Is(e, catalog.ErrCatalogVersion) {
			return nil, &partnerError{Status: 409, Code: "version_conflict", Message: "分组名称已存在或版本已变更。"}
		}
		result := gin.H{"group_id": v.ID, "name": v.Name, "version": v.Version}
		if v.Version == uint64(p.num("expected_version")) {
			result["status"] = "unchanged"
		}
		return result, e
	case "pool.check":
		return o.reviewPool()
	case "pool.list", "pool.get":
		return o.poolViews()
	case "pool.setAuthorization", "pool.batchSetAuthorization", "pool.setListing", "pool.batchSetListing":
		return o.publishPoolFlags()
	case "pool.create", "pool.delete", "pool.copy", "pool.update":
		return o.changePool()
	}
	return nil, organization.ErrForbidden
}

func (o *operationCall) changePool() (gin.H, error) {
	p, ctx, cat := o.p, o.ctx, o.catalog()
	var v catalog.ModelPool
	if _, e := cat.LockRevisionForWrite(ctx); e != nil {
		return nil, e
	}
	if p.has("pool_id") {
		var e error
		v, e = cat.ModelPool(ctx, p.str("pool_id"))
		if e != nil {
			return nil, e
		}
		if e = checkOpVersion(p, int64(v.Version)); e != nil {
			return nil, e
		}
	}
	if o.spec.Method == "pool.delete" {
		return gin.H{"pool_id": v.ID}, cat.DeleteModelPool(ctx, o.op.ID, v.ID, v.Version)
	}
	if p.has("description") {
		v.Description = p.str("description")
	}
	if p.has("name") {
		v.Name = p.str("name")
	}
	if o.spec.Method == "pool.copy" {
		row, e := cat.CopyModelPool(ctx, o.op.ID, v.ID, v.Name, v.Description)
		return gin.H{"pool_id": row.ID, "version": row.Version, "model_count": row.ModelCount}, e
	}
	if p.has("group_id") {
		v.GroupName = ""
		if id := p.str("group_id"); id != ungrouped && id != "" {
			group, e := cat.ModelGroup(ctx, id)
			if e != nil {
				return nil, e
			}
			v.GroupName = group.Name
		}
	}
	r, e := cat.SaveModelPool(ctx, o.op.ID, v, v.Version)
	result := gin.H{"pool_id": r.ID, "version": r.Version, "group_id": groupKey(r.GroupID), "forwarding": catalog.ForwardAuto}
	if v.ID != "" && r.Version == v.Version {
		result["status"] = "unchanged"
	}
	return result, e
}

func (o *operationCall) checkBuyer(id string) error {
	child, e := o.a.Organization.GetOperator(o.ctx, o.tx, id)
	if e != nil {
		return e
	}
	if child.ParentOperatorID == nil || *child.ParentOperatorID != o.op.ID {
		return organization.ErrForbidden
	}
	return nil
}

func (o *operationCall) poolViews() (gin.H, error) {
	p, ctx, cat := o.p, o.ctx, o.catalog()
	buyer, id := p.str("buyer_id"), p.str("pool_id")
	if buyer != "" {
		if !o.has("sales.manage") {
			return nil, organization.ErrForbidden
		}
		if e := o.checkBuyer(buyer); e != nil {
			return nil, e
		}
	}
	rows, e := cat.ModelPoolSummaries(ctx, o.op.ID, buyer, id, p.str("query"), "", 0)
	if e != nil {
		return nil, e
	}
	if id != "" && len(rows) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	if p.has("group_id") {
		rows = slices.DeleteFunc(rows, func(v catalog.ModelPoolSummary) bool { return groupKey(v.GroupID) != p.str("group_id") })
	}
	page, e := opSlice(o, rows, func(r catalog.ModelPoolSummary) string { return r.ID })
	if e != nil {
		return nil, e
	}
	rows = page["items"].([]catalog.ModelPoolSummary)
	ids := make([]string, 0, len(rows))
	for _, v := range rows {
		ids = append(ids, v.ID)
	}
	states, e := cat.PoolPriceStates(ctx, cat.PlatformOperatorID, ids, o.asOf)
	if e != nil {
		return nil, e
	}
	plans := func(b string) (map[string]catalog.ModelPoolFlagPlan, error) {
		m := map[string]catalog.ModelPoolFlagPlan{}
		pp, e := cat.ModelPoolFlagPlans(ctx, o.op.ID, b, ids)
		if e != nil {
			return nil, e
		}
		for _, v := range pp {
			m[v.PoolID] = v
		}
		return m, nil
	}
	listings, e := plans("")
	if e != nil {
		return nil, e
	}
	var auth map[string]catalog.ModelPoolFlagPlan
	if buyer != "" {
		auth, e = plans(buyer)
		if e != nil {
			return nil, e
		}
	}
	// One grouped lookup for the current page only. An impact preview never
	// returns identities, budgets, names or credential material.
	activeKeys := map[string]int64{}
	if o.op.Kind == organization.Platform && len(ids) > 0 {
		var counts []struct {
			PoolID string
			Total  int64
		}
		if err := o.tx.WithContext(ctx).Table("usage_keys").Select("pool_id, count(*) AS total").Where("pool_id IN ? AND status='active'", ids).Group("pool_id").Scan(&counts).Error; err != nil {
			return nil, err
		}
		for _, count := range counts {
			activeKeys[count.PoolID] = count.Total
		}
	}
	out := []gin.H{}
	for _, v := range rows {
		r := opObject(v)
		if o.op.Kind == organization.Platform {
			r["active_key_count"] = activeKeys[v.ID]
		}
		r["pool_id"] = v.ID
		r["group_id"] = groupKey(v.GroupID)
		r["display_name"], r["missing_name_locales"] = contentView(v.Name, v.Names, p.str("locale"))
		if v.Names == nil {
			r["names"] = gin.H{}
		}
		if v.ReviewPoolNames == nil {
			r["review_pool_names"] = []string{}
		}
		r["display_description"], r["missing_locales"] = contentView(v.Description, v.Descriptions, p.str("locale"))
		r["display_group_name"], _ = contentView(v.GroupName, v.GroupNames, p.str("locale"))
		r["review_locales"] = v.ReviewDescriptions
		if v.Descriptions == nil {
			r["descriptions"] = gin.H{}
		}
		if o.op.Kind != organization.Platform {
			delete(r, "forwarding")
		}
		delete(r, "authorization_enabled")
		delete(r, "authorization_version")
		s := states[v.ID]
		r["price_version"] = s.Version
		for k, val := range pricingPoolTarget(s, cat.ServiceScope(), "") {
			if k != "name" {
				r[k] = val
			}
		}
		flag := func(enabled bool, version uint64, pp map[string]catalog.ModelPoolFlagPlan) gin.H {
			h := gin.H{"enabled": enabled, "version": version, "pending": nil}
			if plan, ok := pp[v.ID]; ok {
				h["pending"] = plan
			}
			return h
		}
		r["listing"] = flag(v.ListingEnabled, v.ListingVersion, listings)
		if buyer != "" {
			r["authorization"] = flag(v.AuthorizationEnabled, v.AuthorizationVersion, auth)
			r["buyer_id"] = buyer
		}
		if id != "" {
			return r, nil
		}
		out = append(out, r)
	}
	page["items"] = out
	return page, nil
}
