package portal

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

const modelFlagPageSize = 50

type modelFlagKey struct {
	ModelID string `json:"model_id"`
	BuyerID string `json:"buyer_id,omitempty"`
}

type modelFlagState struct {
	Enabled bool
	Version uint64
	Plan    *modelFlagPlan
}

type modelFlagPlan struct {
	Enabled         bool
	ExpectedVersion uint64
	EffectiveAt     time.Time
}

type modelFlagScope struct {
	operator string
	buyers   []string
	pools    bool
}

func (s modelFlagScope) flags(db *gorm.DB) *gorm.DB {
	resource := "f.pool_id"
	projected := db
	if !s.pools {
		resource = "m.id"
		projected = projected.Joins("JOIN tokenhub_public_models m ON m.pool_id=f.pool_id AND m.archived_at IS NULL")
	}
	if len(s.buyers) == 0 {
		projected = projected.Table("tokenhub_model_pool_listings f").Select(resource+" AS public_model_id,f.enabled,f.version").
			Where("f.operator_id=?", s.operator)
	} else {
		projected = projected.Table("tokenhub_model_pool_authorizations f").Select(resource+" AS public_model_id,f.buyer_id,f.enabled,f.version").
			Where("f.seller_id=? AND f.buyer_id IN ?", s.operator, s.buyers)
	}
	return db.Table("(?) AS model_pool_flags", projected)
}

func (s modelFlagScope) plans(db *gorm.DB) *gorm.DB {
	resource := "c.resource_id"
	q := db.Table("tokenhub_catalog_changes c").Where("c.payload->>'pool_id'=c.resource_id").
		Where("c.operator_id=? AND c.state IN ('announcing','announced')", s.operator).
		Where("jsonb_typeof(c.payload->'enabled')='boolean'")
	if !s.pools {
		resource = "m.id"
		q = q.Joins("JOIN tokenhub_public_models m ON m.pool_id=c.resource_id AND m.archived_at IS NULL")
	}
	q = q.Select(resource + " AS resource_id,c.payload,c.expected_version,c.effective_at,c.created_at,c.id")
	if len(s.buyers) == 0 {
		q = q.Where("c.kind='listing'")
	} else {
		q = q.Where("c.kind='authorization' AND c.payload->>'buyer_id' IN ?", s.buyers)
	}
	return db.Table("(?) AS model_pool_plans", q)
}

func (s modelFlagScope) states(db *gorm.DB, modelIDs []string) (map[modelFlagKey]modelFlagState, error) {
	var flags []struct {
		ModelID, BuyerID string
		Enabled          bool
		Version          uint64
	}
	flagBuyer, planBuyer := "''", "''"
	if len(s.buyers) > 0 {
		flagBuyer, planBuyer = "buyer_id", "payload->>'buyer_id'"
	}
	if err := s.flags(db).Select("public_model_id AS model_id, "+flagBuyer+" AS buyer_id, enabled, version").
		Where("public_model_id IN ?", modelIDs).Scan(&flags).Error; err != nil {
		return nil, err
	}
	states := make(map[modelFlagKey]modelFlagState, len(flags))
	for _, row := range flags {
		states[modelFlagKey{row.ModelID, row.BuyerID}] = modelFlagState{Enabled: row.Enabled, Version: row.Version}
	}
	var plans []struct {
		ModelID, BuyerID string
		Enabled          bool
		ExpectedVersion  uint64
		EffectiveAt      time.Time
	}
	if err := s.plans(db).Select("DISTINCT ON (resource_id, buyer_id) resource_id AS model_id, "+planBuyer+
		" AS buyer_id, payload->'enabled'='true'::jsonb AS enabled, expected_version, effective_at").
		Where("resource_id IN ?", modelIDs).Order("resource_id,buyer_id,created_at DESC,id DESC").Scan(&plans).Error; err != nil {
		return nil, err
	}
	for _, row := range plans {
		key := modelFlagKey{row.ModelID, row.BuyerID}
		state := states[key]
		state.Plan = &modelFlagPlan{Enabled: row.Enabled, ExpectedVersion: row.ExpectedVersion, EffectiveAt: row.EffectiveAt}
		states[key] = state
	}
	return states, nil
}

func modelFlagBuyers(db *gorm.DB, operator string, buyers []string) (map[string]bool, error) {
	var matching []string
	if err := db.Table("organization_operators").Where("parent_operator_id=? AND id IN ?", operator, buyers).
		Pluck("id", &matching).Error; err != nil {
		return nil, err
	}
	allowed := make(map[string]bool, len(matching))
	for _, id := range matching {
		allowed[id] = true
	}
	return allowed, nil
}

// modelFlagReferencePage reads one stable page across the selected buying
// relationships. Each model has its own version for every selected relationship.
func (a *Application) modelFlagReferencePage(ctx context.Context, operator string, rawBuyers, modelIDs []string, query, cursor string) ([]referenceChoice, string, error) {
	if len(rawBuyers) > modelFlagPageSize || len(modelIDs) > modelFlagPageSize {
		return nil, "", catalog.ErrInvalidInput
	}
	buyers := make([]string, 0, len(rawBuyers))
	seen := make(map[string]bool, len(rawBuyers))
	for _, raw := range rawBuyers {
		if raw == "" && len(rawBuyers) == 1 {
			continue
		}
		id, err := uuid.Parse(raw)
		if err != nil || seen[id.String()] {
			return nil, "", catalog.ErrInvalidInput
		}
		seen[id.String()] = true
		buyers = append(buyers, id.String())
	}
	items, next := []referenceChoice{}, ""
	err := a.DB.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		if _, err := a.Catalog.WithDB(db).LockRevision(ctx); err != nil {
			return err
		}
		if len(buyers) > 0 {
			allowed, err := modelFlagBuyers(db, operator, buyers)
			if err != nil {
				return err
			}
			if len(allowed) != len(buyers) {
				return catalog.ErrCatalogForbidden
			}
		}
		access, args, err := a.modelFlagAccess(ctx, db, operator)
		if err != nil {
			return err
		}
		scope := modelFlagScope{operator: operator, buyers: buyers}
		page := func(stmt *gorm.DB, field string) *gorm.DB {
			if cursor != "" {
				stmt = stmt.Where(field+">?", cursor)
			}
			if query != "" {
				stmt = stmt.Where("strpos(lower("+field+"),?)>0", query)
			}
			if len(modelIDs) > 0 {
				stmt = stmt.Where(field+" IN ?", modelIDs)
			}
			return stmt.Order(field).Limit(modelFlagPageSize + 1)
		}
		models := db.Table("tokenhub_public_models AS m").Select("m.id").
			Where("m.archived_at IS NULL AND (m.definition->>'enabled')::boolean").Where(access, args...)
		active := scope.flags(db).Select("DISTINCT public_model_id AS id").Where("enabled")
		planned := scope.plans(db).Select("DISTINCT resource_id AS id")
		var ids []string
		if err = db.Raw("SELECT id FROM ((?) UNION (?) UNION (?)) candidates ORDER BY id LIMIT ?",
			page(models, "m.id"), page(active, "public_model_id"), page(planned, "resource_id"), modelFlagPageSize+1).Scan(&ids).Error; err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		if len(ids) > modelFlagPageSize {
			ids = ids[:modelFlagPageSize]
			next = ids[len(ids)-1]
		}
		listings, err := (modelFlagScope{operator: operator}).states(db, ids)
		if err != nil {
			return err
		}
		chosen := listings
		if len(buyers) > 0 {
			chosen, err = scope.states(db, ids)
			if err != nil {
				return err
			}
		}
		type modelDetails struct {
			ID, Identity, PoolID, CallName string
			Version                        uint64
			Enabled                        bool
			HasAccess                      bool
		}
		var details []modelDetails
		if err = db.Table("tokenhub_public_models AS m").Select("m.id,m.pool_id,m.call_name,m.definition->>'identity' AS identity,m.version, "+
			"(m.definition->>'enabled')::boolean AS enabled, ("+access+") AS has_access", args...).Where("m.id IN ?", ids).Scan(&details).Error; err != nil {
			return err
		}
		byID := make(map[string]modelDetails, len(details))
		for _, model := range details {
			byID[model.ID] = model
		}
		for _, id := range ids {
			listing, model := listings[modelFlagKey{ModelID: id}], byID[id]
			withdrawable := len(buyers) == 0 && listing.Enabled
			defaults := gin.H{"public_model_id": id, "identity": "", "expected_version": 0,
				"listing_version": listing.Version, "listing_enabled": listing.Enabled, "can_enable": model.HasAccess && model.Enabled}
			if len(buyers) == 0 && listing.Plan != nil {
				defaults["pending_enabled"] = listing.Plan.Enabled
			}
			if len(buyers) > 0 {
				authorizations := make(map[string]gin.H, len(buyers))
				for _, buyer := range buyers {
					flag := chosen[modelFlagKey{id, buyer}]
					withdrawable = withdrawable || flag.Enabled
					entry := gin.H{"version": flag.Version, "enabled": flag.Enabled}
					if flag.Plan != nil {
						entry["pending_enabled"] = flag.Plan.Enabled
					}
					authorizations[buyer] = entry
					if len(buyers) == 1 {
						defaults["authorization_version"], defaults["authorization_enabled"] = flag.Version, flag.Enabled
						if flag.Plan != nil {
							defaults["pending_enabled"] = flag.Plan.Enabled
						}
					}
				}
				defaults["authorizations"] = authorizations
			}
			label := id
			if model.HasAccess || withdrawable {
				defaults["identity"], defaults["expected_version"], defaults["model_enabled"] = model.Identity, model.Version, model.Enabled
				defaults["pool_id"], defaults["call_name"] = model.PoolID, model.CallName
				label = model.CallName
			}
			items = append(items, referenceChoice{Value: id, Label: label, Defaults: defaults})
		}
		return nil
	})
	return items, next, err
}

func (a *Application) modelFlagAccess(ctx context.Context, db *gorm.DB, operator string) (string, []any, error) {
	directory := cooperation.CatalogDirectory{Organization: a.Organization, Tx: db}
	condition, args := "TRUE", []any{}
	for operator != a.Installation.OperatorID {
		if operator == "" || len(args) >= 6 {
			return "", nil, catalog.ErrCatalogForbidden
		}
		op, err := directory.CatalogOperator(ctx, operator)
		if err != nil {
			return "", nil, err
		}
		condition += " AND EXISTS (SELECT 1 FROM tokenhub_model_pool_authorizations grants WHERE grants.seller_id=? AND grants.buyer_id=? AND grants.pool_id=m.pool_id AND grants.enabled)"
		args = append(args, op.ParentID, operator)
		operator = op.ParentID
	}
	return condition, args, nil
}

func (a *Application) buyerReferencePage(ctx context.Context, operator, query, cursor string, forSupply bool) ([]referenceChoice, string, error) {
	stmt := a.DB.WithContext(ctx).Table("organization_operators AS buyer").Where("buyer.parent_operator_id=?", operator)
	if forSupply {
		stmt = stmt.Where("buyer.lifecycle='active'")
	}
	if cursor != "" {
		stmt = stmt.Where("((buyer.created_at,buyer.id) > (SELECT created_at,id FROM organization_operators WHERE parent_operator_id=? AND id::text=?)) IS DISTINCT FROM FALSE", operator, cursor)
	}
	if query != "" {
		stmt = stmt.Where("strpos(lower(buyer.name || ' · ' || buyer.legal_name || buyer.id::text),?)>0", query)
	}
	var rows []organization.Operator
	if err := stmt.Select("buyer.id,buyer.name,buyer.legal_name").Order("buyer.created_at,buyer.id").Limit(modelFlagPageSize + 1).Scan(&rows).Error; err != nil {
		return nil, "", err
	}
	next := ""
	if len(rows) > modelFlagPageSize {
		rows = rows[:modelFlagPageSize]
		next = rows[len(rows)-1].ID
	}
	items := make([]referenceChoice, 0, len(rows))
	for _, row := range rows {
		items = append(items, referenceChoice{Value: row.ID, Label: row.Name + " · " + row.LegalName})
	}
	return items, next, nil
}
