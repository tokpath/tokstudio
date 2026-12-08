package portal

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

const maxModelFlagBatchTargets = 200

type modelFlagBatchTarget struct {
	modelFlagKey
	PoolID          string  `json:"pool_id"`
	ExpectedVersion *uint64 `json:"expected_version"`
}

type modelFlagBatchError struct {
	target modelFlagKey
	poolID string
	cause  error
}

func (e *modelFlagBatchError) Error() string { return e.cause.Error() }
func (e *modelFlagBatchError) Unwrap() error { return e.cause }

func (t modelFlagBatchTarget) key() modelFlagKey {
	if t.PoolID != "" {
		return modelFlagKey{ModelID: t.PoolID, BuyerID: t.BuyerID}
	}
	return t.modelFlagKey
}

func (t modelFlagBatchTarget) failure(err error) error {
	return &modelFlagBatchError{target: t.modelFlagKey, poolID: t.PoolID, cause: err}
}

func (a *Application) publishModelFlagBatch(ctx context.Context, tx *gorm.DB, op organization.Operator, controller catalog.ChangeController, raw json.RawMessage) (any, error) {
	var in struct {
		Action      string                 `json:"action"`
		Enabled     *bool                  `json:"enabled"`
		EffectiveAt time.Time              `json:"effective_at"`
		Evidence    string                 `json:"evidence"`
		Targets     []modelFlagBatchTarget `json:"targets"`
	}
	if json.Unmarshal(raw, &in) != nil || in.Enabled == nil || len(in.Targets) == 0 || len(in.Targets) > maxModelFlagBatchTargets {
		return nil, catalog.ErrInvalidInput
	}
	in.EffectiveAt = in.EffectiveAt.UTC().Truncate(time.Microsecond)
	listing := in.Action == "listing_batch"
	pools := in.Action == "pool_authorization_batch"
	if !listing && op.Kind != organization.Platform && op.Kind != organization.OEM {
		return nil, catalog.ErrCatalogForbidden
	}
	models, buyers := []string{}, []string{}
	seenModels, seenBuyers := map[string]bool{}, map[string]bool{}
	seenTargets := make(map[modelFlagKey]bool, len(in.Targets))
	for i := range in.Targets {
		target := &in.Targets[i]
		if pools {
			pool, err := uuid.Parse(target.PoolID)
			if err != nil || target.ModelID != "" {
				return nil, target.failure(catalog.ErrInvalidInput)
			}
			target.PoolID = pool.String()
		} else if target.PoolID != "" {
			return nil, target.failure(catalog.ErrInvalidInput)
		}
		if !listing {
			buyer, err := uuid.Parse(target.BuyerID)
			if err != nil {
				return nil, target.failure(catalog.ErrInvalidInput)
			}
			target.BuyerID = buyer.String()
			if !seenBuyers[target.BuyerID] {
				buyers = append(buyers, target.BuyerID)
				seenBuyers[target.BuyerID] = true
			}
		}
		key := target.key()
		if key.ModelID == "" || target.ExpectedVersion == nil || listing && target.BuyerID != "" || seenTargets[key] {
			return nil, target.failure(catalog.ErrInvalidInput)
		}
		seenTargets[key] = true
		if !seenModels[key.ModelID] {
			models = append(models, key.ModelID)
			seenModels[key.ModelID] = true
		}
	}
	if !pools && len(buyers) > modelFlagPageSize {
		return nil, catalog.ErrInvalidInput
	}

	// The outer command transaction keeps this lock through the writes, the
	// coverage check and the idempotency receipt.
	cat := controller.Catalog
	if _, err := cat.LockRevisionForWrite(ctx); err != nil {
		return nil, err
	}
	db := tx.WithContext(ctx)
	if !listing {
		allowed, err := modelFlagBuyers(db, op.ID, buyers)
		if err != nil {
			return nil, err
		}
		for _, target := range in.Targets {
			if !allowed[target.BuyerID] {
				return nil, target.failure(catalog.ErrCatalogForbidden)
			}
		}
	}
	states, err := (modelFlagScope{operator: op.ID, buyers: buyers, pools: pools}).states(db, models)
	if err != nil {
		return nil, err
	}
	enabled, immediate := *in.Enabled, in.EffectiveAt.IsZero()
	changes := make([]modelFlagBatchTarget, 0, len(in.Targets))
	checked := make(map[string]bool, len(models))
	for _, target := range in.Targets {
		key := target.key()
		if !pools || !checked[key.ModelID] {
			if err := requireFlagBatchResource(ctx, cat, op.ID, key.ModelID, pools, enabled); err != nil {
				return nil, target.failure(err)
			}
			if pools {
				checked[key.ModelID] = true
			}
		}
		state := states[key]
		if state.Version != *target.ExpectedVersion {
			return nil, target.failure(catalog.ErrCatalogVersion)
		}
		if modelFlagAlreadySet(state, enabled, in.EffectiveAt) {
			continue
		}
		if immediate && (state.Version > 0 || state.Plan != nil || !enabled) {
			return nil, target.failure(catalog.ErrEffectiveTimeRequired)
		}
		if !pools && enabled && !checked[key.ModelID] {
			if err := cat.RequireModelForActivation(ctx, op.ID, target.ModelID); err != nil {
				return nil, target.failure(err)
			}
			checked[key.ModelID] = true
		}
		changes = append(changes, target)
	}
	if len(changes) == 0 {
		out := commandResult(in.Targets[0].key().ModelID, "unchanged")
		out["message"] = "所选项目已是目标状态，或已有对应的生效计划。"
		return out, nil
	}

	id := changes[0].key().ModelID
	for i, target := range changes {
		var change catalog.CatalogChange
		if immediate {
			if listing {
				err = cat.SetListing(ctx, op.ID, target.ModelID, enabled, *target.ExpectedVersion)
			} else if pools {
				err = cat.SetPoolAuthorization(ctx, op.ID, target.BuyerID, target.PoolID, enabled, *target.ExpectedVersion)
			} else {
				err = cat.SetAuthorization(ctx, op.ID, target.BuyerID, target.ModelID, enabled, *target.ExpectedVersion)
			}
		} else if listing {
			change, err = controller.ScheduleListing(ctx, op.ID, target.ModelID, enabled, *target.ExpectedVersion, in.EffectiveAt, in.Evidence)
		} else if pools {
			change, err = controller.SchedulePoolAuthorization(ctx, op.ID, target.BuyerID, target.PoolID, enabled, *target.ExpectedVersion, in.EffectiveAt, in.Evidence)
		} else {
			change, err = controller.ScheduleAuthorization(ctx, op.ID, target.BuyerID, target.ModelID, enabled, *target.ExpectedVersion, in.EffectiveAt, in.Evidence)
		}
		if err != nil {
			return nil, target.failure(err)
		}
		if i == 0 && change.ID != "" {
			id = change.ID
		}
	}
	if immediate {
		if listing {
			if err := a.pricePublished(ctx, tx, catalog.PriceVersion{ID: "listing_batch:" + op.ID + ":" + uuid.NewString(), EffectiveAt: time.Now().UTC()}); err != nil {
				return nil, err
			}
		}
		out := commandResult(id, "configured")
		if !pools {
			out["message"] = "所选模型的变更已生效。"
		}
		return out, nil
	}
	out := commandResult(id, "announced")
	if !pools {
		out["message"] = "已预约所选模型的变更。"
	}
	return out, nil
}

func requireFlagBatchResource(ctx context.Context, cat catalog.CommerceCatalog, actor, resource string, pool, enabled bool) error {
	if !pool {
		return cat.RequireSingleModelPool(ctx, resource)
	}
	if !enabled {
		_, err := cat.ModelPool(ctx, resource)
		return err
	}
	err := cat.RequirePoolAuthorization(ctx, actor, resource)
	if errors.Is(err, catalog.ErrModelNotVisible) {
		return catalog.ErrModelAuthorizationRequired
	}
	return err
}

func modelFlagAlreadySet(state modelFlagState, enabled bool, effective time.Time) bool {
	if state.Plan == nil {
		return state.Enabled == enabled
	}
	if state.Plan.Enabled != enabled || state.Plan.ExpectedVersion != state.Version {
		return false
	}
	return state.Enabled == enabled || effective.IsZero() || effective.Equal(state.Plan.EffectiveAt)
}
