package catalog

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
)

const DefaultModelPoolID = "00000000-0000-0000-0000-000000000001"

const (
	ForwardAuto     = "auto"
	ForwardStandard = "standard"
	ForwardDirect   = "direct"
	ForwardInherit  = "inherit"
)

type ModelPool struct {
	Names              map[string]string `gorm:"serializer:json;->" json:"names,omitempty"`
	ReviewPoolNames    []string          `gorm:"serializer:json;->" json:"review_pool_names,omitempty"`
	GroupID            string            `gorm:"->" json:"group_id"`
	Descriptions       map[string]string `gorm:"serializer:json;->" json:"descriptions,omitempty"`
	ReviewDescriptions []string          `gorm:"serializer:json;->" json:"review_descriptions,omitempty"`
	GroupName          string            `json:"group_name"`
	Forwarding         string            `json:"forwarding"`
	ID                 string            `json:"id"`
	Name               string            `json:"name"`
	Description        string            `json:"description"`
	Version            uint64            `json:"version"`
}

func (ModelPool) TableName() string { return "tokenhub_model_pools" }

type ModelPoolSummary struct {
	GroupText
	ModelPool
	ModelCount           int64  `json:"model_count"`
	ListingEnabled       bool   `json:"listing_enabled"`
	ListingVersion       uint64 `json:"listing_version"`
	AuthorizationEnabled bool   `json:"authorization_enabled"`
	AuthorizationVersion uint64 `json:"authorization_version"`
}

func ValidModelCallName(value string) bool {
	return value != "" && value != "*" && len(value) <= 255 && strings.IndexFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) < 0
}

func (s CommerceCatalog) ModelPool(ctx context.Context, id string) (ModelPool, error) {
	var pool ModelPool
	err := s.DB.WithContext(ctx).Take(&pool, "id=?", id).Error
	return pool, err
}

func (s CommerceCatalog) ModelPoolsByID(ctx context.Context, ids []string) ([]ModelPool, error) {
	pools := []ModelPool{}
	if len(ids) == 0 {
		return pools, nil
	}
	err := s.DB.WithContext(ctx).Where("id IN ?", ids).Order("id").Find(&pools).Error
	return pools, err
}

func (s CommerceCatalog) ResolvePoolModel(ctx context.Context, poolID, callName string) (PublicModel, error) {
	var row catalogJSONRow
	if err := s.publicModelRows(ctx).Where("m.pool_id=? AND m.call_name=?", poolID, callName).Take(&row).Error; err != nil {
		return PublicModel{}, err
	}
	return row.publicModel()
}

func (s CommerceCatalog) ResolvePoolModelIDs(ctx context.Context, poolID string, callNames []string) ([]string, error) {
	if callNames == nil {
		return nil, nil
	}
	ids := []string{}
	if len(callNames) == 0 {
		return ids, nil
	}
	err := s.DB.WithContext(ctx).Table("tokenhub_public_models").Where("pool_id=? AND call_name IN ?", poolID, callNames).Pluck("id", &ids).Error
	return ids, err
}

func (s CommerceCatalog) PoolIDForModel(ctx context.Context, modelID string) (string, error) {
	var row struct{ PoolID string }
	err := s.DB.WithContext(ctx).Table("tokenhub_public_models").Select("pool_id").Where("id=?", modelID).Take(&row).Error
	return row.PoolID, err
}

// Legacy model mutations may only change access when their scope is exactly
// one model. Pool-aware commands are explicit about affecting all members.
func (s CommerceCatalog) RequireSingleModelPool(ctx context.Context, modelID string) error {
	poolID, err := s.PoolIDForModel(ctx, modelID)
	if err != nil {
		return err
	}
	var count int64
	if err = s.DB.WithContext(ctx).Table("tokenhub_public_models").Where("pool_id=?", poolID).Count(&count).Error; err != nil {
		return err
	}
	if count != 1 {
		return ErrInvalidInput
	}
	return nil
}

func (s CommerceCatalog) SaveModelPool(ctx context.Context, actor string, pool ModelPool, expected uint64) (ModelPool, error) {
	return s.UpdatePool(ctx, actor, pool, expected, false)
}
func (s CommerceCatalog) UpdatePool(ctx context.Context, actor string, pool ModelPool, expected uint64, renameGroup bool) (ModelPool, error) {
	if renameGroup && pool.ID == "" {
		return ModelPool{}, ErrInvalidInput
	}
	if !s.platform(actor) {
		return ModelPool{}, ErrCatalogForbidden
	}
	if err := pool.normalize(); err != nil {
		return ModelPool{}, err
	}
	err := s.mutateIfChanged(ctx, func(cat CommerceCatalog) (bool, error) {
		if pool.ID == "" {
			if expected != 0 {
				return false, ErrCatalogVersion
			}
			pool.ID, pool.Version = uuid.NewString(), 1
			if err := cat.DB.WithContext(ctx).Create(&pool).Error; err != nil {
				return false, err
			}
			var e error
			pool, e = cat.ModelPool(ctx, pool.ID)
			return true, e
		}
		current, err := cat.ModelPool(ctx, pool.ID)
		if err != nil {
			return false, err
		}
		if current.Version != expected {
			return false, ErrCatalogVersion
		}
		if pool.Name == current.Name && pool.Description == current.Description && pool.GroupName == current.GroupName && pool.Forwarding == current.Forwarding {
			pool = current
			return false, nil
		}
		if renameGroup {
			if current.GroupName == "" || pool.GroupName == "" || pool.GroupName == current.GroupName {
				return false, ErrInvalidInput
			}
			if err = cat.renameGroup(ctx, current.GroupID, pool.GroupName, pool.ID); err != nil {
				return false, err
			}
		}
		pool.Version = expected + 1
		if e := cat.DB.WithContext(ctx).Model(&current).Updates(map[string]any{
			"name": pool.Name, "description": pool.Description, "group_name": pool.GroupName, "forwarding": pool.Forwarding, "version": pool.Version,
		}).Error; e != nil {
			return false, e
		}
		pool, err = cat.ModelPool(ctx, pool.ID)
		return true, err
	})
	return pool, err
}

func compatibleForwarding(value string) bool {
	switch value {
	case "", ForwardAuto, ForwardInherit, ForwardDirect, ForwardStandard:
		return true
	}
	return false
}
func (pool *ModelPool) normalize() error {
	pool.GroupName = strings.TrimSpace(pool.GroupName)
	if !compatibleForwarding(pool.Forwarding) {
		return ErrInvalidInput
	}
	pool.Forwarding = ForwardAuto
	if utf8.RuneCountInString(pool.GroupName) > 80 || strings.IndexFunc(pool.GroupName, unicode.IsControl) >= 0 {
		return ErrInvalidInput
	}
	pool.Name, pool.Description = strings.TrimSpace(pool.Name), strings.TrimSpace(pool.Description)
	if pool.Name == "" || utf8.RuneCountInString(pool.Name) > 200 || strings.IndexFunc(pool.Name, unicode.IsControl) >= 0 ||
		utf8.RuneCountInString(pool.Description) > 1000 || strings.IndexFunc(pool.Description, func(r rune) bool {
		return unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t'
	}) >= 0 {
		return ErrInvalidInput
	}
	return nil
}

func (s CommerceCatalog) DeleteModelPool(ctx context.Context, actor, id string, expected uint64) error {
	if !s.platform(actor) {
		return ErrCatalogForbidden
	}
	if id == DefaultModelPoolID || id == "" {
		return ErrInvalidInput
	}
	return s.mutate(ctx, func(cat CommerceCatalog) error {
		result := cat.DB.WithContext(ctx).Where("id=? AND version=?", id, expected).
			Where("NOT EXISTS (SELECT 1 FROM tokenhub_catalog_changes WHERE payload->>'pool_id'=?)", id).
			Delete(&ModelPool{})
		var pgErr *pgconn.PgError
		if errors.Is(result.Error, gorm.ErrForeignKeyViolated) || errors.As(result.Error, &pgErr) && pgErr.Code == "23503" {
			return ErrCatalogVersion
		}
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrCatalogVersion
		}
		return nil
	})
}

func (s CommerceCatalog) ModelPoolSummaries(ctx context.Context, operator, buyer, poolID, search, after string, limit int) ([]ModelPoolSummary, error) {
	query, err := s.visiblePools(ctx, operator)
	if err != nil {
		return nil, err
	}
	query = query.Joins("LEFT JOIN tokenhub_model_groups mg ON mg.id=p.group_id").Select(`p.*, mg.names AS group_names,mg.version AS group_version,mg.review_names AS review_names,mg.aliases AS group_aliases, (SELECT count(*) FROM tokenhub_public_models m WHERE m.pool_id=p.id AND m.archived_at IS NULL) AS model_count,
		COALESCE(l.enabled,false) AS listing_enabled,COALESCE(l.version,0) AS listing_version,
		COALESCE(g.enabled,false) AS authorization_enabled,COALESCE(g.version,0) AS authorization_version`).
		Joins("LEFT JOIN tokenhub_model_pool_listings l ON l.pool_id=p.id AND l.operator_id=?", operator).
		Joins("LEFT JOIN tokenhub_model_pool_authorizations g ON g.pool_id=p.id AND g.seller_id=? AND g.buyer_id=?", operator, buyer)
	if poolID != "" {
		query = query.Where("p.id=?", poolID)
	}
	if search = strings.ToLower(strings.TrimSpace(search)); search != "" {
		query = query.Where(`(strpos(lower(p.name),?)>0 OR strpos(lower(p.group_name),?)>0 OR p.id=? OR EXISTS(SELECT 1 FROM jsonb_each_text(p.names) tr WHERE strpos(lower(tr.value),?)>0) OR EXISTS(SELECT 1 FROM jsonb_each_text(mg.names) tr WHERE strpos(lower(tr.value),?)>0) OR EXISTS(SELECT 1 FROM jsonb_each_text(p.descriptions) tr WHERE strpos(lower(tr.value),?)>0) OR EXISTS
			(SELECT 1 FROM tokenhub_public_models m WHERE m.pool_id=p.id AND m.archived_at IS NULL AND strpos(lower(m.call_name),?)>0))`, search, search, search, search, search, search, search)
	}
	if after != "" {
		query = query.Where("(lower(p.group_name),lower(p.name),p.id)>(SELECT lower(group_name),lower(name),id FROM tokenhub_model_pools WHERE id=?)", after)
	}
	if limit > 0 {
		query = query.Limit(limit)
	}
	items := []ModelPoolSummary{}
	err = query.Order("lower(p.group_name),lower(p.name),p.id").Scan(&items).Error
	return items, err
}

// PublicPool contains lightweight discovery data only. It never exposes
// supplier credentials, route identifiers or internal model IDs.
type PublicPool struct {
	GroupID      string                 `json:"group_id"`
	Names        map[string]string      `gorm:"serializer:json" json:"names,omitempty"`
	GroupNames   map[string]string      `gorm:"serializer:json" json:"group_names,omitempty"`
	GroupAliases []string               `gorm:"serializer:json" json:"group_aliases,omitempty"`
	Descriptions map[string]string      `gorm:"serializer:json" json:"descriptions,omitempty"`
	Multiplier   string                 `gorm:"-" json:"multiplier"`
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	GroupName    string                 `json:"group_name"`
	Description  string                 `json:"description"`
	Models       []string               `gorm:"-" json:"models"`
	Capabilities map[string][]string    `gorm:"-" json:"capabilities"`
	Example      string                 `gorm:"-" json:"example,omitempty"`
	Rates        []PublicPriceComponent `gorm:"-" json:"rates,omitempty"`
}

type PoolCoverage struct {
	Open, Missing, Overrides, Following int
}

// Pool IDs come from the caller's authorized page, never a client-supplied list.
// One model query and one price query regardless of the number of pools.
func (s CommerceCatalog) poolDirectory(ctx context.Context, ids []string, at time.Time, openOnly bool) ([]PublicModel, map[string]PoolModelPriceSummary, error) {
	if len(ids) == 0 {
		return nil, nil, nil
	}
	q := s.publicModelRows(ctx).Where("m.pool_id IN ? AND m.archived_at IS NULL", ids)
	if openOnly {
		q = q.Where("m.definition->>'enabled'='true'")
	}
	var rows []catalogJSONRow
	if err := q.Order("m.pool_id,lower(m.call_name),m.call_name").Scan(&rows).Error; err != nil {
		return nil, nil, err
	}
	models := make([]PublicModel, 0, len(rows))
	for _, row := range rows {
		model, err := row.publicModel()
		if err != nil {
			return nil, nil, err
		}
		models = append(models, model)
	}
	prices, err := s.poolModelPriceSummaries(ctx, s.ServiceScope(), "", models, at, openOnly, nil)
	return models, prices, err
}

func (s CommerceCatalog) PoolCoverage(ctx context.Context, ids []string, at time.Time) (map[string]PoolCoverage, error) {
	models, prices, err := s.poolDirectory(ctx, ids, at, false)
	if err != nil {
		return nil, err
	}
	result := make(map[string]PoolCoverage, len(ids))
	for _, m := range models {
		counters := result[m.PoolID]
		switch prices[m.ID].Status {
		case "missing":
			counters.Missing++
		case "inherited":
			counters.Following++
		default:
			counters.Overrides++
		}
		if m.Enabled && prices[m.ID].Status != "missing" && len(m.Capabilities) > 0 && len(m.RouteCapabilities) > 0 {
			counters.Open++
		}
		result[m.PoolID] = counters
	}
	return result, nil
}

func (s CommerceCatalog) PublishedPools(ctx context.Context, operator string) ([]PublicPool, error) {
	query, err := s.visiblePools(ctx, operator)
	if err != nil {
		return nil, err
	}
	pools := []PublicPool{}
	err = query.Select("p.id,p.name,p.names,p.group_id,p.group_name,p.description,p.descriptions,g.names AS group_names,g.aliases AS group_aliases").Joins("LEFT JOIN tokenhub_model_groups g ON g.id=p.group_id").Joins("JOIN tokenhub_model_pool_listings l ON l.pool_id=p.id AND l.operator_id=? AND l.enabled", operator).
		Order("lower(p.group_name),lower(p.name),p.id").Scan(&pools).Error
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(pools))
	index := make(map[string]*PublicPool, len(pools))
	for i := range pools {
		p := &pools[i]
		ids[i] = p.ID
		index[p.ID] = p
		p.Models = []string{}
		p.Capabilities = map[string][]string{}
	}
	at := time.Now().UTC()
	states, err := s.PoolPriceStates(ctx, s.PlatformOperatorID, ids, at)
	if err != nil {
		return nil, err
	}
	for i := range pools {
		p := &pools[i]
		p.Multiplier = states[p.ID].Multiplier(s.ServiceScope())
	}
	models, prices, err := s.poolDirectory(ctx, ids, at, true)
	if err != nil {
		return nil, err
	}
	for _, m := range models {
		p := index[m.PoolID]
		p.Models = append(p.Models, m.CallName)
		for _, cap := range m.Capabilities {
			if publicOperation(cap.Operation) && !slices.Contains(p.Capabilities[m.CallName], string(cap.Operation)) {
				p.Capabilities[m.CallName] = append(p.Capabilities[m.CallName], string(cap.Operation))
			}
		}
		if p.Example == "" && len(prices[m.ID].Components) > 0 && len(m.RouteCapabilities) > 0 {
			p.Example = m.CallName
			p.Rates = primaryPoolPriceComponents(prices[m.ID].Components)
		}
	}
	return pools, nil
}

func (s CommerceCatalog) AdminModelsInPoolPage(ctx context.Context, actor, poolID, search, after string, limit int, archived bool) ([]PublicModel, error) {
	if !s.platform(actor) {
		return nil, ErrCatalogForbidden
	}
	if _, err := s.ModelPool(ctx, poolID); err != nil {
		return nil, err
	}
	query := s.publicModelRows(ctx).Where("m.pool_id=?", poolID)
	if archived {
		query = query.Where("m.archived_at IS NOT NULL")
	} else {
		query = query.Where("m.archived_at IS NULL")
	}
	if search = strings.ToLower(strings.TrimSpace(search)); search != "" {
		query = query.Where("strpos(lower(m.call_name),?)>0 OR m.id=?", search, search)
	}
	if after != "" {
		query = query.Where("m.call_name>?", after)
	}
	if limit > 0 {
		query = query.Limit(limit)
	}
	var rows []catalogJSONRow
	if err := query.Order("m.call_name").Find(&rows).Error; err != nil {
		return nil, err
	}
	models := make([]PublicModel, 0, len(rows))
	for _, row := range rows {
		model, err := row.publicModel()
		if err != nil {
			return nil, err
		}
		models = append(models, model)
	}
	return models, nil
}
