package catalog

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"
)

const (
	poolListingTable       = "tokenhub_model_pool_listings"
	poolAuthorizationTable = "tokenhub_model_pool_authorizations"
)

type ModelPoolFlag struct {
	Enabled bool   `json:"enabled"`
	Version uint64 `json:"version"`
}

type ModelPoolFlagPlan struct {
	PoolID      string    `json:"pool_id"`
	Enabled     bool      `json:"enabled"`
	EffectiveAt time.Time `json:"effective_at"`
}

func (s CommerceCatalog) PoolListing(ctx context.Context, operator, poolID string) (ModelPoolFlag, error) {
	return s.poolFlag(ctx, operator, "", poolID)
}

func (s CommerceCatalog) PoolAuthorization(ctx context.Context, seller, buyer, poolID string) (ModelPoolFlag, error) {
	if buyer == "" {
		return ModelPoolFlag{}, ErrInvalidInput
	}
	return s.poolFlag(ctx, seller, buyer, poolID)
}

func (s CommerceCatalog) poolFlag(ctx context.Context, operator, buyer, poolID string) (ModelPoolFlag, error) {
	table, keys := modelPoolFlagTarget(operator, buyer, poolID)
	var flag ModelPoolFlag
	err := s.DB.WithContext(ctx).Table(table).Where(keys).Take(&flag).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = nil
	}
	return flag, err
}

func (s CommerceCatalog) ModelPoolFlagPlans(ctx context.Context, operator, buyer string, poolIDs []string) ([]ModelPoolFlagPlan, error) {
	plans := []ModelPoolFlagPlan{}
	if len(poolIDs) == 0 {
		return plans, nil
	}
	kind := "listing"
	if buyer != "" {
		kind = "authorization"
	}
	err := s.DB.WithContext(ctx).Table("tokenhub_catalog_changes").
		Select("DISTINCT ON (resource_id) resource_id AS pool_id, (payload->>'enabled')::boolean AS enabled, effective_at").
		Where("operator_id=? AND kind=? AND resource_id IN ? AND payload->>'pool_id'=resource_id", operator, kind, poolIDs).
		Where("COALESCE(payload->>'buyer_id','')=? AND state IN ('announcing','announced')", buyer).
		Order("resource_id,created_at DESC,id DESC").Scan(&plans).Error
	return plans, err
}

func modelPoolFlagTarget(operator, buyer, poolID string) (string, map[string]any) {
	if buyer == "" {
		return poolListingTable, map[string]any{"operator_id": operator, "pool_id": poolID}
	}
	return poolAuthorizationTable, map[string]any{"seller_id": operator, "buyer_id": buyer, "pool_id": poolID}
}

func (s CommerceCatalog) visiblePools(ctx context.Context, operator string) (*gorm.DB, error) {
	db := s.DB.WithContext(ctx).Table("tokenhub_model_pools p")
	return s.withPoolAuthorization(ctx, db, operator, "p.id")
}

// The column is supplied only by catalog queries. Each upstream grant must be
// valid before any membership or listing can be exposed to this operator.
func (s CommerceCatalog) withPoolAuthorization(ctx context.Context, query *gorm.DB, operator, poolColumn string) (*gorm.DB, error) {
	seen := map[string]bool{}
	for !s.platform(operator) {
		if operator == "" || seen[operator] || len(seen) >= 3 || s.Operators == nil {
			return nil, ErrCatalogForbidden
		}
		seen[operator] = true
		current, err := s.Operators.CatalogOperator(ctx, operator)
		if err != nil {
			return nil, err
		}
		query = query.Where(`EXISTS (SELECT 1 FROM tokenhub_model_pool_authorizations grant_row
			WHERE grant_row.pool_id=`+poolColumn+` AND grant_row.seller_id=? AND grant_row.buyer_id=? AND grant_row.enabled)`, current.ParentID, operator)
		operator = current.ParentID
	}
	return query, nil
}

func (s CommerceCatalog) RequirePoolAuthorization(ctx context.Context, operator, poolID string) error {
	query, err := s.visiblePools(ctx, operator)
	if err != nil {
		return err
	}
	var count int64
	if err = query.Where("p.id=?", poolID).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return ErrModelNotVisible
	}
	return nil
}

func (s CommerceCatalog) SetPoolListing(ctx context.Context, actor, poolID string, enabled bool, expected uint64) error {
	return s.setModelPoolFlag(ctx, actor, "", poolID, enabled, expected, false)
}

func (s CommerceCatalog) SetPoolAuthorization(ctx context.Context, actor, buyer, poolID string, enabled bool, expected uint64) error {
	if buyer == "" {
		return ErrCatalogForbidden
	}
	return s.setModelPoolFlag(ctx, actor, buyer, poolID, enabled, expected, false)
}

func (s CommerceCatalog) setModelPoolFlag(ctx context.Context, actor, buyer, poolID string, enabled bool, expected uint64, legacy bool) error {
	return s.mutateIfChanged(ctx, func(cat CommerceCatalog) (bool, error) {
		return cat.writeModelPoolFlag(ctx, actor, buyer, poolID, enabled, expected, legacy)
	})
}

func (s CommerceCatalog) writeModelPoolFlag(ctx context.Context, actor, buyer, poolID string, enabled bool, expected uint64, legacy bool) (bool, error) {
	if err := s.validatePoolFlagTarget(ctx, actor, buyer, poolID, enabled); err != nil {
		return false, err
	}
	current, err := s.poolFlag(ctx, actor, buyer, poolID)
	if err != nil {
		return false, err
	}
	if legacy && expected == 0 && current.Version > 0 && current.Enabled == enabled {
		return false, nil
	}
	if current.Version != expected {
		return false, ErrCatalogVersion
	}
	if current.Version > 0 && current.Enabled == enabled {
		return false, nil
	}
	if expected > 0 && !applying(ctx) {
		return false, ErrChangeNotice
	}
	table, keys := modelPoolFlagTarget(actor, buyer, poolID)
	return true, s.setFlag(ctx, table, keys, enabled, expected)
}

func (s CommerceCatalog) validatePoolFlagTarget(ctx context.Context, actor, buyer, poolID string, enabled bool) error {
	if actor == "" || s.Operators == nil {
		return ErrCatalogForbidden
	}
	if _, err := s.ModelPool(ctx, poolID); err != nil {
		return err
	}
	parent, err := s.Operators.CatalogOperator(ctx, actor)
	if err != nil {
		return err
	}
	if buyer != "" {
		child, err := s.Operators.CatalogOperator(ctx, buyer)
		if err != nil {
			return err
		}
		if child.ParentID != actor || (parent.Kind != "platform" && parent.Kind != "oem") ||
			(parent.Kind == "oem" && (child.Kind != "channel" || child.BrandID != parent.BrandID)) ||
			(parent.Kind == "platform" && !s.platform(actor)) {
			return ErrCatalogForbidden
		}
	}
	if enabled {
		if err := s.RequirePoolAuthorization(ctx, actor, poolID); errors.Is(err, ErrModelNotVisible) {
			return ErrModelAuthorizationRequired
		} else if err != nil {
			return err
		}
	}
	return nil
}
