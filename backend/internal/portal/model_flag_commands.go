package portal

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

const maxModelFlagBatchTargets = 200

type modelFlagBatchTarget struct {
	modelFlagKey
	ExpectedVersion *uint64 `json:"expected_version"`
}

type modelFlagBatchError struct {
	target modelFlagKey
	cause  error
}

func (e *modelFlagBatchError) Error() string { return e.cause.Error() }
func (e *modelFlagBatchError) Unwrap() error { return e.cause }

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
	if !listing && op.Kind != organization.Platform && op.Kind != organization.OEM {
		return nil, catalog.ErrCatalogForbidden
	}
	models, buyers := []string{}, []string{}
	seenModels, seenBuyers := map[string]bool{}, map[string]bool{}
	seenTargets := make(map[modelFlagKey]bool, len(in.Targets))
	for i := range in.Targets {
		target := &in.Targets[i]
		if !listing {
			buyer, err := uuid.Parse(target.BuyerID)
			if err != nil {
				return nil, &modelFlagBatchError{target.modelFlagKey, catalog.ErrInvalidInput}
			}
			target.BuyerID = buyer.String()
			if !seenBuyers[target.BuyerID] {
				buyers = append(buyers, target.BuyerID)
				seenBuyers[target.BuyerID] = true
			}
		}
		if target.ModelID == "" || target.ExpectedVersion == nil || listing && target.BuyerID != "" || seenTargets[target.modelFlagKey] {
			return nil, &modelFlagBatchError{target.modelFlagKey, catalog.ErrInvalidInput}
		}
		seenTargets[target.modelFlagKey] = true
		if !seenModels[target.ModelID] {
			models = append(models, target.ModelID)
			seenModels[target.ModelID] = true
		}
	}
	if len(buyers) > modelFlagPageSize {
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
				return nil, &modelFlagBatchError{target.modelFlagKey, catalog.ErrCatalogForbidden}
			}
		}
	}
	states, err := (modelFlagScope{operator: op.ID, buyers: buyers}).states(db, models)
	if err != nil {
		return nil, err
	}
	enabled, immediate := *in.Enabled, in.EffectiveAt.IsZero()
	changes := make([]modelFlagBatchTarget, 0, len(in.Targets))
	checked := make(map[string]bool, len(models))
	for _, target := range in.Targets {
		if err := cat.RequireSingleModelPool(ctx, target.ModelID); err != nil {
			return nil, &modelFlagBatchError{target.modelFlagKey, err}
		}
		state := states[target.modelFlagKey]
		if state.Version != *target.ExpectedVersion {
			return nil, &modelFlagBatchError{target.modelFlagKey, catalog.ErrCatalogVersion}
		}
		if modelFlagAlreadySet(state, enabled, in.EffectiveAt) {
			continue
		}
		if immediate && (state.Version > 0 || state.Plan != nil || !enabled) {
			return nil, &modelFlagBatchError{target.modelFlagKey, catalog.ErrEffectiveTimeRequired}
		}
		if enabled && !checked[target.ModelID] {
			if err := cat.RequireModelForActivation(ctx, op.ID, target.ModelID); err != nil {
				return nil, &modelFlagBatchError{target.modelFlagKey, err}
			}
			checked[target.ModelID] = true
		}
		changes = append(changes, target)
	}
	if len(changes) == 0 {
		out := commandResult(in.Targets[0].ModelID, "unchanged")
		out["message"] = "所选项目已是目标状态，或已有对应的生效计划。"
		return out, nil
	}

	id := changes[0].ModelID
	for i, target := range changes {
		var change catalog.CatalogChange
		if immediate {
			if listing {
				err = cat.SetListing(ctx, op.ID, target.ModelID, enabled, *target.ExpectedVersion)
			} else {
				err = cat.SetAuthorization(ctx, op.ID, target.BuyerID, target.ModelID, enabled, *target.ExpectedVersion)
			}
		} else if listing {
			change, err = controller.ScheduleListing(ctx, op.ID, target.ModelID, enabled, *target.ExpectedVersion, in.EffectiveAt, in.Evidence)
		} else {
			change, err = controller.ScheduleAuthorization(ctx, op.ID, target.BuyerID, target.ModelID, enabled, *target.ExpectedVersion, in.EffectiveAt, in.Evidence)
		}
		if err != nil {
			return nil, &modelFlagBatchError{target.modelFlagKey, err}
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
		out["message"] = "所选模型的变更已生效。"
		return out, nil
	}
	out := commandResult(id, "announced")
	out["message"] = "已预约所选模型的变更。"
	return out, nil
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
