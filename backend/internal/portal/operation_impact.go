package portal

import (
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

// The catalog lock serializes the impact check with all other catalog edits.
// A grant can make a change visible even without a listing yet. Include
// announced future grants/listings and grants to an OEM's own channels too.
func (o *operationCall) checkImpact() (any, error) {
	if !o.spec.Shared {
		return nil, nil
	}
	if o.op.Kind != organization.Platform {
		return nil, organization.ErrForbidden
	}
	if _, e := o.catalog().LockRevisionForWrite(o.ctx); e != nil {
		return nil, e
	}
	tx, p := o.tx, o.p
	pools := []string{}
	switch o.spec.Method {
	case "supplier.update", "supplier.delete", "supplierModel.save":
		q := tx.Table("tokenhub_upstreams u").Joins("JOIN tokenhub_public_models m ON m.id=u.public_model_id").Where("COALESCE(u.definition->>'route_detached','false')='false'")
		if o.spec.Method == "supplierModel.save" {
			if !p.has("supplier_model_id") {
				break
			}
			q = q.Where("u.definition->>'supplier_model_id'=?", p.str("supplier_model_id"))
		} else {
			id := p.str("connection_id")
			q = q.Where("u.definition->>'credential_id'=? OR u.definition->>'supplier_model_id' IN (SELECT id FROM tokenhub_supplier_models WHERE definition->>'credential_id'=?)", id, id)
		}
		if e := q.Distinct("m.pool_id").Pluck("m.pool_id", &pools).Error; e != nil {
			return nil, e
		}
	default:
		switch {
		case strings.HasPrefix(o.spec.Method, "group."):
			groups := []string{p.str("group_id")}
			for _, v := range p.items("items") {
				groups = append(groups, v.str("group_id"))
			}
			if e := tx.Table("tokenhub_model_pools").Where("group_id IN ?", groups).Pluck("id", &pools).Error; e != nil {
				return nil, e
			}
		case p.has("model_id"):
			var r struct{ PoolID string }
			if e := tx.Table("tokenhub_public_models").Select("pool_id").Take(&r, "id=?", p.str("model_id")).Error; e != nil {
				return nil, e
			}
			pools = append(pools, r.PoolID)
		case p.has("pool_id"):
			pools = append(pools, p.str("pool_id"))
		case p.has("items"):
			for _, v := range p.items("items") {
				pools = append(pools, v.str("pool_id"))
			}
		default:
			return nil, unconfirmedImpact()
		}
	}
	if slices.Contains(pools, "") {
		return nil, unconfirmedImpact()
	}
	slices.Sort(pools)
	pools = slices.Compact(pools)
	affected := []string{}
	if len(pools) > 0 {
		e := tx.Raw(`SELECT DISTINCT target FROM (
   SELECT buyer_id AS target FROM tokenhub_model_pool_authorizations WHERE pool_id IN ? AND enabled
   UNION ALL SELECT operator_id FROM tokenhub_model_pool_listings WHERE pool_id IN ? AND enabled
   UNION ALL SELECT CASE WHEN kind='authorization' THEN payload->>'buyer_id' ELSE operator_id END
    FROM tokenhub_catalog_changes WHERE kind IN ('listing','authorization') AND resource_id IN ?
     AND state IN ('announcing','announced') AND payload->>'enabled'='true'
   ) participants WHERE target<>? ORDER BY target`, pools, pools, pools, o.op.ID).Scan(&affected).Error
		if e != nil {
			return nil, e
		}
	}
	h := gin.H{"pool_count": len(pools), "affected_operator_count": len(affected)}
	if o.may("operator.list") {
		// Organization read covers direct children only.
		visible := []string{}
		if len(affected) > 0 {
			if e := tx.Table("organization_operators").Where("parent_operator_id=? AND id::text IN ?", o.op.ID, affected).Order("id").Pluck("id", &visible).Error; e != nil {
				return nil, e
			}
		}
		h["affected_operator_ids"] = visible
	}
	if allowed := p.strings("allowed_affected_operator_ids"); len(allowed) > 0 {
		if p.has("effective_at") {
			if len(pools) != 1 {
				return nil, unconfirmedImpact()
			}
			o.ctx = catalog.WithOperationGuard(o.ctx, o.id, pools[0], allowed)
		}
		for _, id := range affected {
			if !slices.Contains(allowed, id) {
				return nil, &partnerError{Status: 409, Code: "impact_out_of_scope", Message: "变更会影响指定范围外的经营方。", Details: h}
			}
		}
	}
	return h, nil
}

func unconfirmedImpact() error {
	return &partnerError{Status: 409, Code: "impact_unconfirmed", Message: "请先核实变更的影响范围。"}
}
