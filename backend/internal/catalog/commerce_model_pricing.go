package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

const ModelPricingChangeKind = "model_pricing"

var ErrModelPricingPending = errors.New("model already has a pending template and price publication")

type ModelPricingPublication struct {
	ModelID         string
	ExpectedVersion uint64
	Operations      []modelruntime.Operation
	Billing         modelruntime.BillingProfile
	Price           PriceVersion
	EffectiveAt     time.Time
	Evidence        string
}

type modelPricingTerms struct {
	Model      PublicModel              `json:"model"`
	Price      PriceVersion             `json:"price"`
	Operations []modelruntime.Operation `json:"operations,omitempty"`
}

func (c CatalogChange) modelPricingTerms() (modelPricingTerms, error) {
	var terms modelPricingTerms
	if c.Kind != ModelPricingChangeKind || json.Unmarshal(c.Payload, &terms) != nil || terms.Model.ID != c.ResourceID || terms.Price.ModelID != c.ResourceID {
		return modelPricingTerms{}, ErrInvalidInput
	}
	return terms, nil
}

func (c CatalogChange) ModelPricingPrice() (PriceVersion, error) {
	terms, err := c.modelPricingTerms()
	if err != nil {
		return PriceVersion{}, err
	}
	terms.Price.EffectiveAt = c.EffectiveAt
	return terms.Price, nil
}

func (c CatalogChange) ModelPricingOperations() ([]modelruntime.Operation, error) {
	terms, err := c.modelPricingTerms()
	return terms.Operations, err
}

func (c CatalogChange) billingModel() (PublicModel, error) {
	if c.Kind == ModelPricingChangeKind {
		terms, err := c.modelPricingTerms()
		return terms.Model, err
	}
	var model PublicModel
	err := json.Unmarshal(c.Payload, &model)
	return model, err
}

func (s CommerceCatalog) pendingBillingChange(ctx context.Context, current PublicModel) (CatalogChange, error) {
	var change CatalogChange
	err := s.DB.WithContext(ctx).Where("operator_id=? AND resource_id=? AND expected_version=? AND kind IN ? AND state IN ('announcing','announced')",
		s.PlatformOperatorID, current.ID, current.Version, []string{"model", ModelPricingChangeKind}).Order("created_at DESC,id DESC").Take(&change).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return CatalogChange{}, nil
	}
	return change, err
}

func (s CommerceCatalog) requireNoPendingModelPricing(ctx context.Context, current PublicModel) error {
	change, err := s.pendingBillingChange(ctx, current)
	if err == nil && change.Kind == ModelPricingChangeKind {
		return ErrModelPricingPending
	}
	return err
}

func (s CommerceCatalog) requireUnpairedPrice(ctx context.Context, current PublicModel, price PriceVersion) error {
	change, err := s.pendingBillingChange(ctx, current)
	if err != nil || change.Kind != ModelPricingChangeKind {
		return err
	}
	planned, err := change.ModelPricingPrice()
	if err != nil {
		return err
	}
	if planned.Scope == price.Scope && planned.Layer == price.Layer {
		return ErrModelPricingPending
	}
	return nil
}

// PreparedBillingModel exposes the planned measuring contract to price editors.
// Admission still reads the live model and its effective prices.
func (s CommerceCatalog) PreparedBillingModel(ctx context.Context, current PublicModel) (PublicModel, error) {
	change, err := s.pendingBillingChange(ctx, current)
	if err != nil || change.ID == "" {
		return current, err
	}
	model, err := change.billingModel()
	if err != nil {
		return current, err
	}
	model.Version = current.Version + 1
	return model, nil
}

// PublishModelPricing records one change for the entire model template and one
// price book. The price remains absent from the live book until the model and
// price pass their normal checks in the same catalog transaction.
func (c ChangeController) PublishModelPricing(ctx context.Context, actor string, in ModelPricingPublication) (CatalogChange, error) {
	if !c.Catalog.platform(actor) || c.ValidateChange == nil || c.ValidateCoverage == nil {
		return CatalogChange{}, ErrCatalogForbidden
	}
	if in.ModelID == "" || len(in.Operations) == 0 || len(in.Operations) > 8 ||
		in.Price.ModelID != "" && in.Price.ModelID != in.ModelID ||
		!in.Price.EffectiveAt.IsZero() && !in.Price.EffectiveAt.Equal(in.EffectiveAt) {
		return CatalogChange{}, ErrInvalidInput
	}
	var out CatalogChange
	err := c.Catalog.mutate(ctx, func(store CommerceCatalog) error {
		current, err := store.PublicModel(ctx, in.ModelID)
		if err != nil {
			return err
		}
		if current.Version != in.ExpectedVersion {
			return ErrCatalogVersion
		}
		pending, err := store.pendingBillingChange(ctx, current)
		if err != nil {
			return err
		}
		model := current
		if pending.ID != "" {
			if pending.Kind == ModelPricingChangeKind {
				price, err := pending.ModelPricingPrice()
				if err != nil {
					return err
				}
				if price.Scope != in.Price.Scope || price.Layer != in.Price.Layer {
					return ErrModelPricingPending
				}
			}
			model, err = pending.billingModel()
			if err != nil {
				return err
			}
			if model.Billing == nil {
				model.Billing = current.Billing
			}
		}
		if err = ApplyModelPricingProfile(&model, in.Operations, in.Billing); err != nil {
			return err
		}
		now := c.now().Truncate(time.Microsecond)
		effective := in.EffectiveAt.UTC().Truncate(time.Microsecond)
		immediate := in.EffectiveAt.IsZero()
		price := in.Price
		price.ModelID, price.Published, price.NoticeID = in.ModelID, true, ""
		if immediate {
			needsNotice, err := store.ModelChangeNoticeRequirements(ctx, []PublicModel{current})
			if err != nil {
				return err
			}
			history, err := store.HasPriceHistory(ctx, price.Scope, price.ModelID)
			if err != nil {
				return err
			}
			if needsNotice[current.ID] || history || price.Layer == "promotion" || pending.ID != "" {
				return ErrEffectiveTimeRequired
			}
			effective = now
		} else if c.Audience == nil || c.Notices == nil {
			return ErrChangeNotice
		}
		price.EffectiveAt = effective
		if err = validatePriceDefinition(price); err != nil {
			return err
		}
		if err = store.validatePriceScope(ctx, actor, price); err != nil {
			return err
		}
		if err = store.validatePromotionWindow(ctx, price); err != nil {
			return err
		}
		if price.Rule.Mode == "manual" {
			price.Rule.Components = slices.Clone(price.Rule.Components)
			if _, err = applyResolutionPrices(&model, &price.Rule.Components); err != nil {
				return err
			}
			if err = validateModelPricingRates(model, price); err != nil {
				return err
			}
		}
		if err = store.validateModelPricingPriceID(ctx, price); err != nil {
			return err
		}
		if err = store.validateFutureModelPricingPrices(ctx, model, price); err != nil {
			return err
		}
		raw, err := json.Marshal(modelPricingTerms{Model: model, Price: price, Operations: in.Operations})
		if err != nil {
			return err
		}
		out = CatalogChange{ID: uuid.NewString(), OperatorID: actor, Kind: ModelPricingChangeKind, ResourceID: model.ID,
			Payload: raw, Fingerprint: changeFingerprint(ModelPricingChangeKind, model.ID, raw), EffectiveAt: effective,
			ExpectedVersion: current.Version, State: "announced", Evidence: in.Evidence, CreatedAt: now, AnnouncedAt: &now}
		if out.Evidence == "" {
			out.Evidence = "system:catalog-publication"
		}
		if pending.ID != "" {
			if err = store.DB.WithContext(ctx).Model(&pending).Updates(map[string]any{"state": "superseded", "error_code": ""}).Error; err != nil {
				return err
			}
		}
		if err = store.DB.WithContext(ctx).Create(&out).Error; err != nil {
			return err
		}
		if immediate {
			if err = c.applyModelPricing(ctx, store, out); err != nil {
				return err
			}
			out.State, out.AppliedAt = "applied", &now
			return store.DB.WithContext(ctx).Model(&out).Updates(map[string]any{"state": out.State, "applied_at": now}).Error
		}
		operators, err := c.Audience.CatalogNotificationOperators(ctx, store.DB, actor)
		if err != nil {
			return err
		}
		templateChanged := billingTemplateChanged(current, model)
		for _, operator := range operators {
			listed, _, err := store.priceNoticeModels(ctx, operator, model.ID, false)
			if err != nil {
				return err
			}
			if len(listed) == 0 {
				continue
			}
			if !templateChanged {
				scopes, err := store.supplyScopes(ctx, operator)
				if err != nil {
					return err
				}
				impact, err := store.priceImpact(ctx, current, PriceScope{Kind: "retail", SellerID: operator}, scopes, price)
				if err != nil {
					return err
				}
				if impact.ModelID == "" {
					continue
				}
			}
			if err = store.DB.WithContext(ctx).Table("tokenhub_catalog_change_audiences").Create(map[string]any{"change_id": out.ID, "operator_id": operator}).Error; err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func billingTemplateChanged(current, next PublicModel) bool {
	sameItem := func(left, right modelruntime.BillingItem) bool {
		return left.Modality == right.Modality && left.Template == right.Template &&
			slices.Equal(left.Variants, right.Variants) && slices.Equal(left.CacheWrite, right.CacheWrite)
	}
	for _, capability := range current.Capabilities {
		before, after := current.billingProfile(capability.Operation), next.billingProfile(capability.Operation)
		if !slices.EqualFunc(before.Input, after.Input, sameItem) || !slices.EqualFunc(before.Output, after.Output, sameItem) {
			return true
		}
	}
	return false
}

// ApplyModelPricingProfile applies the same contract to the selected capabilities
// after validating every selection against the model.
func ApplyModelPricingProfile(model *PublicModel, operations []modelruntime.Operation, profile modelruntime.BillingProfile) error {
	if len(operations) == 0 {
		return ErrInvalidInput
	}
	offered := make(map[modelruntime.Operation]bool, len(model.Capabilities))
	for _, capability := range model.Capabilities {
		offered[capability.Operation] = true
	}
	for _, operation := range operations {
		if !offered[operation] || !profile.Valid(operation) {
			return ErrInvalidInput
		}
		delete(offered, operation)
	}
	model.Billing = maps.Clone(model.Billing)
	if model.Billing == nil {
		model.Billing = map[modelruntime.Operation]modelruntime.BillingProfile{}
	}
	// Clone the form's item slices so size preparation cannot mutate its input.
	profile.Input, profile.Output = slices.Clone(profile.Input), slices.Clone(profile.Output)
	for _, operation := range operations {
		model.Billing[operation] = profile
	}
	return nil
}

func validateModelPricingRates(model PublicModel, price PriceVersion) error {
	if err := validatePriceDefinition(price); err != nil {
		return err
	}
	book := ResolvedPrice{Components: price.Rule.Components}
	for _, capability := range model.Capabilities {
		contract := model.billingProfile(capability.Operation).Capability(capability.Operation, capability.Streaming)
		if err := checkMeterPrices(activePrice(book, contract.BillableBounds), contract); err != nil {
			return err
		}
	}
	return nil
}

func (s CommerceCatalog) validateModelPricingPriceID(ctx context.Context, price PriceVersion) error {
	var count int64
	err := s.DB.WithContext(ctx).Table("tokenhub_model_price_versions").Where("id=? OR (scope_key=? AND public_model_id=? AND layer=? AND effective_at=?)",
		price.ID, price.Scope.Key(), price.ModelID, price.Layer, price.EffectiveAt).Count(&count).Error
	if err != nil {
		return err
	}
	if count != 0 {
		return ErrCatalogVersion
	}
	return nil
}

// Existing scheduled revisions keep their dates. Refuse a template that an
// already booked revision in the same price book would make unpriceable.
func (s CommerceCatalog) validateFutureModelPricingPrices(ctx context.Context, model PublicModel, price PriceVersion) error {
	var rows []catalogJSONRow
	if err := s.DB.WithContext(ctx).Table("tokenhub_model_price_versions").Select("definition").Where(
		"scope_key=? AND public_model_id=? AND layer=? AND effective_at>? AND definition->>'published'='true'",
		price.Scope.Key(), price.ModelID, price.Layer, price.EffectiveAt).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		var future PriceVersion
		if err := json.Unmarshal(row.Definition, &future); err != nil {
			return err
		}
		if future.Rule.Mode == "manual" {
			if err := validateModelPricingRates(model, future); err != nil {
				return fmt.Errorf("%w: %v", ErrModelPricingPending, err)
			}
		}
	}
	return nil
}

func (c ChangeController) applyModelPricing(ctx context.Context, store CommerceCatalog, change CatalogChange) error {
	if c.ValidateCoverage == nil || c.ValidateChange == nil || change.AnnouncedAt == nil ||
		change.Fingerprint != changeFingerprint(ModelPricingChangeKind, change.ResourceID, change.Payload) {
		return ErrChangeNotice
	}
	terms, err := change.modelPricingTerms()
	if err != nil {
		return err
	}
	price := terms.Price
	price.EffectiveAt, price.NoticeID = change.EffectiveAt, change.ID
	if err = validatePriceDefinition(price); err != nil {
		return err
	}
	if err = store.validatePriceScope(ctx, change.OperatorID, price); err != nil {
		return err
	}
	if err = store.validateModelPricingPriceID(ctx, price); err != nil {
		return err
	}
	applyCtx := context.WithValue(ctx, catalogApplyKey{}, true)
	if err = store.savePublicModel(applyCtx, change.OperatorID, terms.Model, change.ExpectedVersion); err != nil {
		return err
	}
	return store.insertPublishedPrice(applyCtx, price, func(ctx context.Context, tx *gorm.DB, version PriceVersion) error {
		if err := c.ValidateChange(ctx, tx, change); err != nil {
			return err
		}
		return c.ValidateCoverage(ctx, tx, version)
	})
}
