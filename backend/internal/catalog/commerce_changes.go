package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrChangeNotice = errors.New("catalog change requires an actual advance notification plan")

// ErrEffectiveTimeRequired means an existing service change has no operator-chosen time.
// A five-minute buffer is only a suggestion and is not validated here.
var ErrEffectiveTimeRequired = errors.New("catalog change requires an operator chosen effective time")

type CatalogChange struct {
	ID              string          `json:"id"`
	OperatorID      string          `json:"operator_id"`
	Kind            string          `json:"kind"`
	ResourceID      string          `json:"resource_id"`
	Payload         json.RawMessage `gorm:"type:jsonb" json:"payload"`
	Fingerprint     string          `json:"-"`
	EffectiveAt     time.Time       `json:"effective_at"`
	LeadSeconds     int64           `json:"lead_seconds"`
	ExpectedVersion uint64          `json:"expected_version"`
	State           string          `json:"state"`
	Evidence        string          `json:"evidence"`
	CreatedAt       time.Time       `json:"created_at"`
	AnnouncedAt     *time.Time      `json:"announced_at,omitempty"`
	AppliedAt       *time.Time      `json:"applied_at,omitempty"`
	ErrorCode       string          `json:"error_code,omitempty"`
}

func (CatalogChange) TableName() string { return "tokenhub_catalog_changes" }

type CatalogNoticeAudience interface {
	CatalogNotificationOperators(context.Context, *gorm.DB, string) ([]string, error)
	CatalogNotificationAudience(context.Context, *gorm.DB, string, string, int) ([]string, error)
	CatalogCustomerNotificationAudienceAt(context.Context, *gorm.DB, string, string, time.Time, int) ([]string, error)
	CatalogSupplyNotificationAudienceAt(context.Context, *gorm.DB, string, string, time.Time, int) ([]string, error)
}
type CatalogPriceNotice struct {
	Retail  bool
	Impacts []PriceImpact
}
type CatalogNoticeSink interface {
	RecordCatalogNotice(context.Context, *gorm.DB, CatalogChange, string, string, *CatalogPriceNotice) error
}
type ChangeController struct {
	Catalog          CommerceCatalog
	Audience         CatalogNoticeAudience
	Notices          CatalogNoticeSink
	ValidateCoverage func(context.Context, *gorm.DB, PriceVersion) error
	// ValidateChange evaluates actual outstanding obligations after a model,
	// listing or authorization change, in the same transaction as that change.
	ValidateChange func(context.Context, *gorm.DB, CatalogChange) error
	Now            func() time.Time
}
type catalogApplyKey struct{}

func applying(ctx context.Context) bool { v, _ := ctx.Value(catalogApplyKey{}).(bool); return v }
func changeFingerprint(kind, resource string, payload json.RawMessage) string {
	var value any
	_ = json.Unmarshal(payload, &value)
	b, _ := json.Marshal([]any{kind, resource, value})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func (c ChangeController) schedule(ctx context.Context, actor, kind, resource, evidence string, payload any, expected uint64, effective time.Time, scope PriceScope) (CatalogChange, error) {
	out := CatalogChange{}
	if c.Audience == nil || kind != "price" && c.Notices == nil {
		return out, ErrChangeNotice
	}
	if effective.IsZero() {
		return out, ErrEffectiveTimeRequired
	}
	if evidence == "" {
		evidence = "system:catalog-publication"
	}
	raw, e := json.Marshal(payload)
	if e != nil {
		return out, e
	}
	e = c.Catalog.mutate(ctx, func(tx CommerceCatalog) error {
		now := c.now()
		if kind == "listing" || kind == "authorization" {
			flag, ok := payload.(catalogFlagChange)
			if !ok || flag.PoolID != resource {
				return ErrInvalidInput
			}
			if flag.LegacyModelID != "" {
				if err := tx.RequireSingleModelPool(ctx, flag.LegacyModelID); err != nil {
					return err
				}
			}
			if err := tx.validatePoolFlagTarget(ctx, actor, flag.BuyerID, flag.PoolID, flag.Enabled); err != nil {
				return err
			}
			current, err := tx.poolFlag(ctx, actor, flag.BuyerID, flag.PoolID)
			if err != nil {
				return err
			}
			if current.Version != expected {
				return ErrCatalogVersion
			}
		}
		if kind == "price" && resource != "*" {
			if _, err := tx.activePublicModel(ctx, resource); err != nil {
				return err
			}
		}
		if kind == "model" {
			current, err := tx.activePublicModel(ctx, resource)
			if err != nil {
				return err
			}
			if current.Version != expected {
				return ErrCatalogVersion
			}
			if err = tx.requireNoPendingModelPricing(ctx, current); err != nil {
				return err
			}
			candidate, ok := payload.(PublicModel)
			if !ok {
				return ErrInvalidInput
			}
			if err = preparePublicCapabilities(&candidate, &current); err != nil {
				return err
			}
			candidate.ArchiveVersion = current.ArchiveVersion
			candidate.RouteCapabilities = nil
			raw, err = json.Marshal(candidate)
			if err != nil {
				return err
			}
		}
		affected := []string{actor}
		if kind == "model" || kind == "authorization" || kind == "price" && scope.Kind == "supply" {
			start := actor
			if scope.Kind == "supply" || kind == "authorization" {
				start = scope.BuyerID
			}
			affected, e = c.Audience.CatalogNotificationOperators(ctx, tx.DB, start)
			if e != nil {
				return e
			}
		}
		out = CatalogChange{ID: uuid.NewString(), OperatorID: actor, Kind: kind, ResourceID: resource, Payload: raw, Fingerprint: changeFingerprint(kind, resource, raw), EffectiveAt: effective.UTC(), ExpectedVersion: expected, State: "announced", AnnouncedAt: &now, Evidence: evidence, CreatedAt: now}
		if kind != "price" {
			previous := tx.DB.WithContext(ctx).Model(&CatalogChange{}).Where("operator_id=? AND kind=? AND resource_id=? AND state IN ('announcing','announced')", actor, kind, resource)
			if kind == "authorization" {
				previous = previous.Where("payload->>'buyer_id'=?", scope.BuyerID)
			}
			if e := previous.Updates(map[string]any{"state": "superseded", "error_code": ""}).Error; e != nil {
				return e
			}
		}
		if e = tx.DB.WithContext(ctx).Create(&out).Error; e != nil {
			return e
		}
		for _, operator := range affected {
			audience := map[string]any{"change_id": out.ID, "operator_id": operator}
			if kind == "price" {
				retail, supply, err := tx.priceNoticeModels(ctx, operator, resource, scope.Kind == "supply")
				if err != nil {
					return err
				}
				if len(retail) == 0 && len(supply) == 0 {
					continue
				}
				retailJSON, _ := json.Marshal(retail)
				supplyJSON, _ := json.Marshal(supply)
				audience["retail_models"], audience["supply_models"] = string(retailJSON), string(supplyJSON)
			}
			if e = tx.DB.Table("tokenhub_catalog_change_audiences").Create(audience).Error; e != nil {
				return e
			}
		}
		if kind == "price" {
			var v PriceVersion
			if err := json.Unmarshal(out.Payload, &v); err != nil {
				return err
			}
			v.NoticeID = out.ID
			if err := tx.publishPrice(context.WithValue(ctx, catalogApplyKey{}, true), actor, v, c.ValidateCoverage); err != nil {
				return err
			}
			out.State = "applied"
			out.AppliedAt = &now
			if err := tx.DB.Model(&out).Updates(map[string]any{"state": out.State, "applied_at": now}).Error; err != nil {
				return err
			}
		}

		return nil
	})
	if e != nil {
		return out, e
	}
	return out, nil
}

// The committed change is a durable outbox entry. Run expands its audience in
// bounded transactions after the publication transaction has released its locks.
func (c ChangeController) SchedulePrice(ctx context.Context, actor string, v PriceVersion, evidence string) (CatalogChange, error) {
	if v.Scope.SellerID != actor {
		return CatalogChange{}, ErrCatalogForbidden
	}
	if v.Scope.Kind == "supply" {
		if c.Catalog.Operators == nil {
			return CatalogChange{}, ErrCatalogForbidden
		}
		buyer, e := c.Catalog.Operators.CatalogOperator(ctx, v.Scope.BuyerID)
		if e != nil || buyer.ParentID != actor {
			return CatalogChange{}, ErrCatalogForbidden
		}
	}
	if v.EffectiveAt.IsZero() {
		return CatalogChange{}, ErrEffectiveTimeRequired
	}
	if e := ValidatePriceVersion(v); e != nil {
		return CatalogChange{}, e
	}
	v.Published = true
	v.NoticeID = ""
	return c.schedule(ctx, actor, "price", v.ModelID, evidence, v, 0, v.EffectiveAt, v.Scope)
}

func (c ChangeController) SchedulePublicModel(ctx context.Context, actor string, m PublicModel, expected uint64, effective time.Time, evidence string) (CatalogChange, error) {
	if !c.Catalog.platform(actor) {
		return CatalogChange{}, ErrCatalogForbidden
	}
	return c.schedule(ctx, actor, "model", m.ID, evidence, m, expected, effective, PriceScope{})
}
func (s CommerceCatalog) CatalogChanges(ctx context.Context, operator string) ([]CatalogChange, error) {
	out := []CatalogChange{}
	e := s.DB.WithContext(ctx).Where("operator_id=?", operator).Order("created_at DESC,id").Limit(100).Find(&out).Error
	return out, e
}
func (s CommerceCatalog) requirePriceNotice(ctx context.Context, v PriceVersion) error {
	var change CatalogChange
	if e := s.DB.WithContext(ctx).First(&change, "id=? AND kind='price' AND state IN ('announced','applied')", v.NoticeID).Error; e != nil {
		return ErrChangeNotice
	}
	candidate := v
	candidate.NoticeID = ""
	raw, _ := json.Marshal(candidate)
	if change.Fingerprint != changeFingerprint("price", v.ModelID, raw) || change.AnnouncedAt == nil {
		return ErrChangeNotice
	}
	return nil
}

func (c ChangeController) dueChanges(ctx context.Context) *gorm.DB {
	return c.Catalog.DB.WithContext(ctx).Model(&CatalogChange{}).Where(`state='announcing'
 OR (state='announced' AND (kind='price' OR effective_at<=?))
 OR (state IN ('announced','applied') AND EXISTS(SELECT 1 FROM tokenhub_catalog_change_audiences a WHERE a.change_id=tokenhub_catalog_changes.id AND NOT a.done))`, c.now())
}

func (c ChangeController) HasDueChanges(ctx context.Context) (bool, error) {
	var due bool
	err := c.Catalog.DB.WithContext(ctx).Raw("SELECT EXISTS (?)", c.dueChanges(ctx).Select("1")).Scan(&due).Error
	return due, err
}

type catalogChangeAudience struct {
	OperatorID, Cursor           string
	RetailModels, SupplyModels   json.RawMessage
	RetailImpacts, SupplyImpacts json.RawMessage
}

type catalogNoticeRecipient struct {
	ID    string
	Price *CatalogPriceNotice
}

const catalogNoticeBatch = 200

func (c ChangeController) noticePage(ctx context.Context, tx *gorm.DB, change CatalogChange, audience catalogChangeAudience) ([]catalogNoticeRecipient, error) {
	var page []catalogNoticeRecipient
	if change.Kind == ModelPricingChangeKind {
		listed, _, err := c.Catalog.WithDB(tx).priceNoticeModels(ctx, audience.OperatorID, change.ResourceID, false)
		if err != nil || len(listed) == 0 {
			return nil, err
		}
	}
	if change.Kind != "price" {
		var ids []string
		var err error
		if timed, ok := c.Audience.(interface {
			CatalogNotificationAudienceAt(context.Context, *gorm.DB, string, string, time.Time, int) ([]string, error)
		}); ok {
			ids, err = timed.CatalogNotificationAudienceAt(ctx, tx, audience.OperatorID, audience.Cursor, change.CreatedAt, catalogNoticeBatch)
		} else {
			ids, err = c.Audience.CatalogNotificationAudience(ctx, tx, audience.OperatorID, audience.Cursor, catalogNoticeBatch)
		}
		for _, id := range ids {
			page = append(page, catalogNoticeRecipient{ID: id})
		}
		return page, err
	}

	retail, supply, err := c.noticeImpacts(ctx, tx, change, audience)
	if err != nil {
		return nil, err
	}
	if len(retail) > 0 {
		ids, err := c.Audience.CatalogCustomerNotificationAudienceAt(ctx, tx, audience.OperatorID, audience.Cursor, change.CreatedAt, catalogNoticeBatch)
		if err != nil {
			return nil, err
		}
		notice := &CatalogPriceNotice{Retail: true, Impacts: retail}
		for _, id := range ids {
			page = append(page, catalogNoticeRecipient{ID: id, Price: notice})
		}
	}
	if len(supply) > 0 {
		ids, err := c.Audience.CatalogSupplyNotificationAudienceAt(ctx, tx, audience.OperatorID, audience.Cursor, change.CreatedAt, catalogNoticeBatch)
		if err != nil {
			return nil, err
		}
		notice := &CatalogPriceNotice{Impacts: supply}
		for _, id := range ids {
			page = append(page, catalogNoticeRecipient{ID: id, Price: notice})
		}
	}
	slices.SortFunc(page, func(a, b catalogNoticeRecipient) int { return strings.Compare(a.ID, b.ID) })
	page = slices.CompactFunc(page, func(a, b catalogNoticeRecipient) bool { return a.ID == b.ID })
	return page[:min(len(page), catalogNoticeBatch)], nil
}

func (c ChangeController) noticeImpacts(ctx context.Context, tx *gorm.DB, change CatalogChange, audience catalogChangeAudience) (retail, supply []PriceImpact, err error) {
	// Older price plans did not capture listing evidence. Preserve their
	// history without sending any remaining general-audience notices.
	if len(audience.RetailModels) == 0 && len(audience.SupplyModels) == 0 {
		return nil, nil, nil
	}
	if len(audience.RetailImpacts) > 0 && len(audience.SupplyImpacts) > 0 {
		if json.Unmarshal(audience.RetailImpacts, &retail) != nil || json.Unmarshal(audience.SupplyImpacts, &supply) != nil {
			return nil, nil, ErrInvalidInput
		}
		return retail, supply, nil
	}
	var price PriceVersion
	var retailModels, supplyModels []string
	if json.Unmarshal(change.Payload, &price) != nil || json.Unmarshal(audience.RetailModels, &retailModels) != nil || json.Unmarshal(audience.SupplyModels, &supplyModels) != nil {
		return nil, nil, ErrInvalidInput
	}
	retail, supply, err = c.Catalog.WithDB(tx).priceNoticeImpacts(ctx, audience.OperatorID, price, retailModels, supplyModels)
	if err != nil {
		return nil, nil, err
	}
	retailJSON, _ := json.Marshal(retail)
	supplyJSON, _ := json.Marshal(supply)
	err = tx.Table("tokenhub_catalog_change_audiences").Where("change_id=? AND operator_id=?", change.ID, audience.OperatorID).
		Updates(map[string]any{"retail_impacts": string(retailJSON), "supply_impacts": string(supplyJSON)}).Error
	return retail, supply, err
}

// Run fans out notices independently of the operator's chosen activation time.
func (c ChangeController) Run(ctx context.Context, limit int) ([]CatalogChange, error) {
	if c.Audience == nil || c.Notices == nil {
		return nil, ErrChangeNotice
	}
	if limit < 1 || limit > 100 {
		limit = 20
	}
	rows := []CatalogChange{}
	if e := c.dueChanges(ctx).Order("last_checked_at,id").Limit(limit).Find(&rows).Error; e != nil {
		return nil, e
	}
	var noticeErr error
	for i := range rows {
		change := &rows[i]
		if e := c.Catalog.DB.WithContext(ctx).Model(&CatalogChange{}).Where("id=?", change.ID).Update("last_checked_at", time.Now().UTC()).Error; e != nil {
			return rows, e
		}
		if change.State == "announcing" || change.State == "announced" || change.State == "applied" {
			e := c.Catalog.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				var current CatalogChange
				if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, "id=?", change.ID).Error; e != nil {
					return e
				}
				if current.State != "announcing" && current.State != "announced" && current.State != "applied" {
					*change = current
					return nil
				}
				var audiences []catalogChangeAudience
				if e := tx.Table("tokenhub_catalog_change_audiences").Where("change_id=? AND NOT done", change.ID).Order("operator_id").Limit(1).Find(&audiences).Error; e != nil {
					return e
				}
				for _, audience := range audiences {
					page, e := c.noticePage(ctx, tx, current, audience)
					if e != nil {
						return e
					}
					for _, recipient := range page {
						if e = c.Notices.RecordCatalogNotice(ctx, tx, current, audience.OperatorID, recipient.ID, recipient.Price); e != nil {
							return e
						}
						if e = tx.Table("tokenhub_catalog_change_notices").Clauses(clause.OnConflict{DoNothing: true}).Create(map[string]any{"change_id": current.ID, "operator_id": audience.OperatorID, "recipient_id": recipient.ID}).Error; e != nil {
							return e
						}
					}
					cursor := audience.Cursor
					if len(page) > 0 {
						cursor = page[len(page)-1].ID
					}
					if e = tx.Table("tokenhub_catalog_change_audiences").Where("change_id=? AND operator_id=?", current.ID, audience.OperatorID).Updates(map[string]any{"cursor": cursor, "done": len(page) < catalogNoticeBatch}).Error; e != nil {
						return e
					}
				}
				var remaining int64
				if e := tx.Table("tokenhub_catalog_change_audiences").Where("change_id=? AND NOT done", current.ID).Count(&remaining).Error; e != nil {
					return e
				}
				if remaining == 0 {
					now := c.now().Truncate(time.Microsecond)
					announcedAt := current.AnnouncedAt
					if announcedAt == nil {
						announcedAt = &now
					}
					state := current.State
					if state == "announcing" {
						state = "announced"
					}
					code := ""
					if current.Kind == "emergency_model_disable" {
						state = "applied"
					}
					if e := tx.Model(&current).Updates(map[string]any{"state": state, "announced_at": announcedAt, "error_code": code}).Error; e != nil {
						return e
					}
					current.State = state
					current.AnnouncedAt = announcedAt
					current.ErrorCode = code
				}
				*change = current
				return nil
			})
			if e != nil {
				noticeErr = errors.Join(noticeErr, e)
			}
		}
		if change.State == "announced" {
			if change.Kind != "price" && c.now().Before(change.EffectiveAt) {
				continue
			}
			var applied CatalogChange
			e := c.Catalog.mutate(ctx, func(store CommerceCatalog) error {
				var current CatalogChange
				if e := store.DB.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, "id=?", change.ID).Error; e != nil {
					return e
				}
				if current.State != "announced" {
					applied = current
					return nil
				}
				if (current.Kind == ModelPricingChangeKind || current.Kind != "price" && current.Evidence == "system:catalog-publication") && current.EffectiveAt.Before(c.now()) {
					// Readiness may recover after the original activation time.
					// Check the prices actually in force now, not an obsolete date.
					current.EffectiveAt = c.now().Truncate(time.Microsecond)
				}
				applyCtx := context.WithValue(ctx, catalogApplyKey{}, true)
				switch current.Kind {
				case "price":
					var v PriceVersion
					if json.Unmarshal(current.Payload, &v) != nil {
						return ErrInvalidInput
					}
					v.NoticeID = current.ID
					if e := store.publishPrice(applyCtx, current.OperatorID, v, c.ValidateCoverage); e != nil {
						return e
					}
				case "model":
					var m PublicModel
					if json.Unmarshal(current.Payload, &m) != nil {
						return ErrInvalidInput
					}
					if e := store.savePublicModel(applyCtx, current.OperatorID, m, current.ExpectedVersion); e != nil {
						return e
					}
				case ModelPricingChangeKind:
					if e := c.applyModelPricing(applyCtx, store, current); e != nil {
						return e
					}
				case "listing", "authorization":
					var flag catalogFlagChange
					if json.Unmarshal(current.Payload, &flag) != nil || flag.PoolID == "" || flag.PoolID != current.ResourceID {
						return ErrInvalidInput
					}
					if flag.LegacyModelID != "" {
						if err := store.RequireSingleModelPool(ctx, flag.LegacyModelID); err != nil {
							return err
						}
					}
					if _, err := store.writeModelPoolFlag(applyCtx, current.OperatorID, flag.BuyerID, flag.PoolID, flag.Enabled, current.ExpectedVersion, false); err != nil {
						return err
					}
				default:
					return ErrInvalidInput
				}
				if current.Kind != "price" && current.Kind != ModelPricingChangeKind {
					if c.ValidateChange == nil {
						return ErrChangeNotice
					}
					if e := c.ValidateChange(applyCtx, store.DB, current); e != nil {
						return e
					}
				}
				now := c.now()
				current.State, current.AppliedAt, current.ErrorCode = "applied", &now, ""
				if e := store.DB.Model(&current).Updates(map[string]any{"state": current.State, "applied_at": now, "effective_at": current.EffectiveAt, "error_code": current.ErrorCode}).Error; e != nil {
					return e
				}
				applied = current
				return nil
			})
			if e != nil {
				_ = c.Catalog.DB.WithContext(ctx).Model(&CatalogChange{}).Where("id=? AND state='announced'", change.ID).Update("error_code", "application_requires_review").Error
				change.ErrorCode = "application_requires_review"
			} else {
				*change = applied
			}
		}
	}
	return rows, noticeErr
}

// EmergencyDisablePublicModel records the emergency before immediately
// disabling acceptance. Its notification fanout remains durable for retry.
func (c ChangeController) EmergencyDisablePublicModel(ctx context.Context, actor, id, evidence string, expected uint64) (CatalogChange, error) {
	out := CatalogChange{}
	if !c.Catalog.platform(actor) || evidence == "" || c.Audience == nil || c.Notices == nil {
		return out, ErrCatalogForbidden
	}
	e := c.Catalog.mutate(ctx, func(tx CommerceCatalog) error {
		m, e := tx.activePublicModel(ctx, id)
		if e != nil {
			return e
		}
		if m.Version != expected {
			return ErrCatalogVersion
		}
		m.Enabled = false
		applyCtx := context.WithValue(ctx, catalogApplyKey{}, true)
		if e = tx.savePublicModel(applyCtx, actor, m, expected); e != nil {
			return e
		}
		now := c.now()
		raw, _ := json.Marshal(m)
		out = CatalogChange{ID: uuid.NewString(), OperatorID: actor, Kind: "emergency_model_disable", ResourceID: id, Payload: raw, Fingerprint: changeFingerprint("emergency_model_disable", id, raw), EffectiveAt: now, ExpectedVersion: expected, State: "announcing", Evidence: evidence, CreatedAt: now, AppliedAt: &now}
		if e = tx.DB.Create(&out).Error; e != nil {
			return e
		}
		operators, e := c.Audience.CatalogNotificationOperators(ctx, tx.DB, actor)
		if e != nil {
			return e
		}
		for _, operator := range operators {
			if e = tx.DB.Table("tokenhub_catalog_change_audiences").Create(map[string]any{"change_id": out.ID, "operator_id": operator}).Error; e != nil {
				return e
			}
		}
		return nil
	})
	return out, e
}

type catalogFlagChange struct {
	PoolID        string `json:"pool_id"`
	LegacyModelID string `json:"legacy_model_id,omitempty"`
	BuyerID       string `json:"buyer_id,omitempty"`
	Enabled       bool   `json:"enabled"`
}

func (c ChangeController) ScheduleListing(ctx context.Context, actor, model string, enabled bool, expected uint64, effective time.Time, evidence string) (CatalogChange, error) {
	if enabled {
		if e := c.Catalog.RequireModelForActivation(ctx, actor, model); e != nil {
			return CatalogChange{}, e
		}
	}
	poolID, err := c.Catalog.PoolIDForModel(ctx, model)
	if err != nil {
		return CatalogChange{}, err
	}
	return c.schedule(ctx, actor, "listing", poolID, evidence, catalogFlagChange{PoolID: poolID, LegacyModelID: model, Enabled: enabled}, expected, effective, PriceScope{})
}
func (c ChangeController) ScheduleAuthorization(ctx context.Context, actor, buyer, model string, enabled bool, expected uint64, effective time.Time, evidence string) (CatalogChange, error) {
	if buyer == "" {
		return CatalogChange{}, ErrCatalogForbidden
	}
	poolID, err := c.Catalog.PoolIDForModel(ctx, model)
	if err != nil {
		return CatalogChange{}, err
	}
	return c.schedule(ctx, actor, "authorization", poolID, evidence, catalogFlagChange{PoolID: poolID, LegacyModelID: model, BuyerID: buyer, Enabled: enabled}, expected, effective, PriceScope{Kind: "supply", SellerID: actor, BuyerID: buyer})
}

func (c ChangeController) SchedulePoolListing(ctx context.Context, actor, poolID string, enabled bool, expected uint64, effective time.Time, evidence string) (CatalogChange, error) {
	return c.schedule(ctx, actor, "listing", poolID, evidence, catalogFlagChange{PoolID: poolID, Enabled: enabled}, expected, effective, PriceScope{})
}

func (c ChangeController) SchedulePoolAuthorization(ctx context.Context, actor, buyer, poolID string, enabled bool, expected uint64, effective time.Time, evidence string) (CatalogChange, error) {
	if buyer == "" {
		return CatalogChange{}, ErrCatalogForbidden
	}
	return c.schedule(ctx, actor, "authorization", poolID, evidence, catalogFlagChange{PoolID: poolID, BuyerID: buyer, Enabled: enabled}, expected, effective, PriceScope{Kind: "supply", SellerID: actor, BuyerID: buyer})
}

func (c ChangeController) now() time.Time {
	if c.Now != nil {
		return c.Now().UTC()
	}
	return time.Now().UTC()
}
