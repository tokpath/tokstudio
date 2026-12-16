package portal

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

// A price-only edit may leave the model revision unchanged. Bind the price
// editor to the model, pool, active book, reference and outstanding plans.
func modelPriceRevision(parts ...any) uint64 {
	sum := sha256.Sum256(opJSON(parts))
	return binary.BigEndian.Uint64(sum[:8]) >> 12
}

func (o *operationCall) priceRows() ([]gin.H, error) {
	ctx, cat := o.ctx, o.catalog()
	snap, e := o.reviewed()
	if e != nil {
		return nil, e
	}
	poolIDs, modelIDs := []string{}, []string{}
	for id := range snap.pools {
		poolIDs = append(poolIDs, id)
	}
	for _, r := range snap.rows {
		modelIDs = append(modelIDs, r.Model.ID)
	}
	out := []gin.H{}
	if len(modelIDs) == 0 {
		return out, nil
	}
	states, e := cat.PoolPriceStates(ctx, cat.PlatformOperatorID, poolIDs, o.asOf)
	if e != nil {
		return nil, e
	}
	scope := cat.ServiceScope()
	var plans []struct {
		ID, ModelID, Kind string
		EffectiveAt       time.Time
	}
	if e = o.tx.Raw(`SELECT id,public_model_id AS model_id,layer AS kind,effective_at FROM tokenhub_model_price_versions
  WHERE public_model_id IN ? AND scope_key=? AND effective_at>? AND definition->>'published'='true'
  UNION ALL SELECT id,resource_id,kind,effective_at FROM tokenhub_catalog_changes
  WHERE resource_id IN ? AND kind IN ('model','model_pricing') AND state IN ('announced','announcing')
  UNION ALL SELECT id,public_model_id,'reference',effective_at FROM tokenhub_official_model_prices
  WHERE public_model_id IN ? AND effective_at>? ORDER BY effective_at,id`, modelIDs, scope.Key(), o.asOf, modelIDs, modelIDs, o.asOf).Scan(&plans).Error; e != nil {
		return nil, e
	}
	pending := map[string][]gin.H{}
	for _, plan := range plans {
		pending[plan.ModelID] = append(pending[plan.ModelID], gin.H{"plan_id": plan.ID, "kind": plan.Kind, "effective_at": plan.EffectiveAt})
	}
	var facts []struct {
		PublicModelID string
		Definition    json.RawMessage
	}
	if e = o.tx.Raw(`SELECT DISTINCT ON (public_model_id) public_model_id,definition FROM tokenhub_official_model_prices
 WHERE public_model_id IN ? AND effective_at<=? ORDER BY public_model_id,effective_at DESC`, modelIDs, o.asOf).Scan(&facts).Error; e != nil {
		return nil, e
	}
	refs := map[string]catalog.OfficialModelPrice{}
	for _, r := range facts {
		var ref catalog.OfficialModelPrice
		if e = json.Unmarshal(r.Definition, &ref); e != nil {
			return nil, e
		}
		refs[r.PublicModelID] = ref
	}
	for _, r := range snap.rows {
		m := r.Model
		if o.p.has("price_status") && o.p.str("price_status") != r.Price.Status {
			continue
		}
		state := states[m.PoolID]
		multiplier := state.Multiplier(scope)
		if v := state.Current[scope.Key()].Rule.ModelMultipliers[m.ID]; v != "" {
			multiplier = v
		}
		pp := pending[m.ID]
		if pp == nil {
			pp = []gin.H{}
		}
		if plan := state.Next[scope.Key()]; plan.ID != "" {
			pp = append(pp, gin.H{"kind": "pool", "plan_id": plan.ID, "multiplier": plan.Rule.Multiplier, "effective_at": plan.EffectiveAt})
		}
		ref := refs[m.ID]
		rev := modelPriceRevision(m.ID, m.Version, m.ArchiveVersion, state.Version, ref.ID, r.Resolved.Lineage, pp)
		billing := map[modelruntime.Operation]modelruntime.BillingProfile{}
		meters := map[modelruntime.Operation][]modelruntime.BillingComponent{}
		for _, c := range m.Capabilities {
			v, ok := m.Billing[c.Operation]
			if !ok {
				v = modelruntime.DefaultBilling(c.Operation)
			}
			billing[c.Operation] = v
			meters[c.Operation] = v.Components(c.Operation)
		}
		item := gin.H{"model_id": m.ID, "pool_id": m.PoolID, "group_id": groupKey(snap.pools[m.PoolID].GroupID), "call_name": m.CallName, "model_version": m.Version,
			"price_version": rev, "pool_price_version": state.Version, "price_status": r.Price.Status, "components": r.Price.Components, "context_tiered": r.Price.ContextTiered,
			"billing": billing, "meters": meters, "asset": "ATG", "pool_multiplier": state.Multiplier(scope), "multiplier": multiplier, "pending": pp, "archived": m.ArchivedAt != nil}
		if len(r.Resolved.Lineage) > 0 {
			item["version_id"] = r.Resolved.Lineage[0].VersionID
		}
		if r.Price.PendingPoolPrice != nil {
			item["missing_reason"] = r.Price.PendingPoolPrice.Reason
		}
		if o.op.Kind == organization.Platform && ref.ID != "" {
			item["reference"] = gin.H{"version_id": ref.ID, "provider": ref.Provider, "model": ref.OfficialModel, "currency": ref.Currency, "source_version": ref.SourceVersion, "effective_at": ref.EffectiveAt, "components": ref.Rule.Components, "context_tiers": ref.Rule.ContextTiers, "factor_numerator": ref.FactorNumerator, "factor_denominator": ref.FactorDenominator}
		}
		out = append(out, item)
	}
	return out, nil
}

func (o *operationCall) planStatus(row operationActivity) ([]gin.H, error) {
	var summary struct {
		Plan  string   `json:"plan_id"`
		Plans []string `json:"plan_ids"`
	}
	if e := json.Unmarshal(row.Summary, &summary); e != nil {
		return nil, e
	}
	ids := summary.Plans
	if summary.Plan != "" {
		ids = append(ids, summary.Plan)
	}
	if len(ids) == 0 {
		return []gin.H{}, nil
	}
	var plans []struct {
		ID, State, Code string
		EffectiveAt     time.Time
	}
	if e := o.tx.Raw(`SELECT id,CASE WHEN state='applied' AND kind='price' AND effective_at>clock_timestamp() THEN 'scheduled' ELSE state END AS state,error_code AS code,effective_at FROM tokenhub_catalog_changes WHERE operator_id=? AND id IN ?
 UNION ALL SELECT id,CASE WHEN definition->>'published'='false' THEN 'superseded' WHEN effective_at>clock_timestamp() THEN 'scheduled' ELSE 'applied' END, COALESCE(operation_guard->>'error_code',''),effective_at FROM tokenhub_model_price_versions WHERE definition->'scope'->>'seller_id'=? AND id IN ?
 ORDER BY effective_at,id`, row.OperatorID, ids, row.OperatorID, ids).Scan(&plans).Error; e != nil {
		return nil, e
	}
	out := []gin.H{}
	for _, v := range plans {
		out = append(out, gin.H{"plan_id": v.ID, "state": v.State, "error_code": v.Code, "effective_at": v.EffectiveAt})
	}
	return out, nil
}
