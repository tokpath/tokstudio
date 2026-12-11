package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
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
	Prices          []PriceVersion
	EffectiveAt     time.Time
	Evidence        string
}

type modelPricingTerms struct {
	Model         PublicModel              `json:"model"`
	Price         *PriceVersion            `json:"price,omitempty"`
	Prices        []PriceVersion           `json:"prices,omitempty"`
	Operations    []modelruntime.Operation `json:"operations,omitempty"`
	OfficialPrice *OfficialModelPrice      `json:"official_price,omitempty"`
}

func (c CatalogChange) modelPricingTerms() (modelPricingTerms, error) {
	var terms modelPricingTerms
	if c.Kind != ModelPricingChangeKind || json.Unmarshal(c.Payload, &terms) != nil || terms.Model.ID != c.ResourceID {
		return modelPricingTerms{}, ErrInvalidInput
	}
	if terms.Price != nil && len(terms.Prices) == 0 {
		terms.Prices = []PriceVersion{*terms.Price}
		terms.Price = nil
	}
	if terms.Price != nil || len(terms.Prices) == 0 && terms.OfficialPrice == nil ||
		terms.OfficialPrice != nil && terms.OfficialPrice.ModelID != c.ResourceID {
		return modelPricingTerms{}, ErrInvalidInput
	}
	for _, price := range terms.Prices {
		if price.ModelID != c.ResourceID {
			return modelPricingTerms{}, ErrInvalidInput
		}
	}
	return terms, nil
}

func (c CatalogChange) PublishesOfficialModelPrice() bool {
	terms, err := c.modelPricingTerms()
	return err == nil && terms.OfficialPrice != nil
}

func (c CatalogChange) ModelPricingPrices() ([]PriceVersion, error) {
	terms, err := c.modelPricingTerms()
	if err != nil {
		return nil, err
	}
	for i := range terms.Prices {
		terms.Prices[i].EffectiveAt = c.EffectiveAt
	}
	return terms.Prices, nil
}

func (c CatalogChange) ModelPricingOperations() ([]modelruntime.Operation, error) {
	terms, err := c.modelPricingTerms()
	return terms.Operations, err
}

func (c CatalogChange) PlannedBillingModel() (PublicModel, error) {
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
	planned, err := change.ModelPricingPrices()
	if err != nil {
		return err
	}
	if slices.ContainsFunc(planned, func(book PriceVersion) bool { return samePriceBook(book, price) }) {
		return ErrModelPricingPending
	}
	return nil
}

func samePriceBook(a, b PriceVersion) bool { return a.Scope == b.Scope && a.Layer == b.Layer }

func samePriceBooks(planned, requested []PriceVersion) bool {
	if len(planned) != len(requested) {
		return false
	}
	layers := make(map[PriceScope]string, len(planned))
	for _, price := range planned {
		layers[price.Scope] = price.Layer
	}
	for _, price := range requested {
		if layer, ok := layers[price.Scope]; !ok || layer != price.Layer {
			return false
		}
	}
	return true
}

// ValidateModelPriceBatch checks that all targets receive the same terms and
// that each book and each version identifier occurs once.
func ValidateModelPriceBatch(prices []PriceVersion) error {
	if len(prices) == 0 {
		return ErrInvalidInput
	}
	first := prices[0]
	scopes, ids := make(map[PriceScope]bool, len(prices)), make(map[string]bool, len(prices))
	for _, price := range prices {
		if scopes[price.Scope] || ids[price.ID] || price.Layer != first.Layer ||
			!reflect.DeepEqual(price.Rule, first.Rule) || (price.EndsAt == nil) != (first.EndsAt == nil) ||
			price.EndsAt != nil && !price.EndsAt.Equal(*first.EndsAt) {
			return ErrInvalidInput
		}
		scopes[price.Scope], ids[price.ID] = true, true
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
	model, err := change.PlannedBillingModel()
	if err != nil {
		return current, err
	}
	if err = preparePublicCapabilities(&model, &current); err != nil {
		return current, err
	}
	if model.Billing == nil {
		model.Billing = current.Billing
	}
	// An older plan supplies the measuring contract. Across an archive cycle,
	// a billing edit must carry the model's current availability and lifecycle.
	if model.ArchiveVersion != current.ArchiveVersion {
		model.Enabled = current.Enabled
	}
	model.ArchiveVersion, model.ArchivedAt = current.ArchiveVersion, current.ArchivedAt
	model.Version = current.Version + 1
	return model, nil
}

// PublishModelPricing records one change for the model template and its selected
// price books. They become effective together in a single catalog transaction.
func (c ChangeController) PublishModelPricing(ctx context.Context, actor string, in ModelPricingPublication) (CatalogChange, error) {
	if !c.Catalog.platform(actor) || c.ValidateChange == nil || c.ValidateCoverage == nil {
		return CatalogChange{}, ErrCatalogForbidden
	}
	if in.ModelID == "" || len(in.Operations) == 0 || len(in.Operations) > 8 || in.Prices != nil && in.Price.ID != "" {
		return CatalogChange{}, ErrInvalidInput
	}
	prices := slices.Clone(in.Prices)
	if prices == nil {
		prices = []PriceVersion{in.Price}
	}
	if err := ValidateModelPriceBatch(prices); err != nil {
		return CatalogChange{}, err
	}
	for _, price := range prices {
		if price.ModelID != "" && price.ModelID != in.ModelID || !price.EffectiveAt.IsZero() && !price.EffectiveAt.Equal(in.EffectiveAt) {
			return CatalogChange{}, ErrInvalidInput
		}
	}
	var out CatalogChange
	err := c.Catalog.mutate(ctx, func(store CommerceCatalog) error {
		current, err := store.activePublicModel(ctx, in.ModelID)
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
				if pending.PublishesOfficialModelPrice() {
					return ErrModelPricingPending
				}
				planned, err := pending.ModelPricingPrices()
				if err != nil {
					return err
				}
				if !samePriceBooks(planned, prices) {
					return ErrModelPricingPending
				}
			}
			model, err = pending.PlannedBillingModel()
			if err != nil {
				return err
			}
			if err = preparePublicCapabilities(&model, &current); err != nil {
				return err
			}
			if model.Billing == nil {
				model.Billing = current.Billing
			}
			if model.ArchiveVersion != current.ArchiveVersion && !current.Enabled {
				model.Enabled = false
			}
			model.ArchiveVersion = current.ArchiveVersion
		}
		if err = ApplyModelPricingProfile(&model, in.Operations, in.Billing); err != nil {
			return err
		}
		now := c.now().Truncate(time.Microsecond)
		effective := in.EffectiveAt.UTC().Truncate(time.Microsecond)
		immediate := in.EffectiveAt.IsZero()
		if immediate {
			needsNotice, err := store.ModelChangeNoticeRequirements(ctx, []PublicModel{current})
			if err != nil {
				return err
			}
			if needsNotice[current.ID] || prices[0].Layer == "promotion" || pending.ID != "" {
				return ErrEffectiveTimeRequired
			}
			effective = now
		} else if c.Audience == nil || c.Notices == nil {
			return ErrChangeNotice
		}
		if err = store.prepareModelPricingBooks(ctx, actor, &model, prices, effective, immediate); err != nil {
			return err
		}
		terms := modelPricingTerms{Model: model, Prices: prices, Operations: in.Operations}
		if len(prices) == 1 {
			terms.Price, terms.Prices = &prices[0], nil
		}
		raw, err := json.Marshal(terms)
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
				retail := PriceScope{Kind: "retail", SellerID: operator}
				index := slices.IndexFunc(prices, func(price PriceVersion) bool {
					return price.Scope == retail || slices.Contains(scopes, price.Scope)
				})
				if index < 0 {
					continue
				}
				impact, err := store.priceImpact(ctx, current, retail, scopes, prices[index])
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

func (s CommerceCatalog) prepareModelPricingBooks(ctx context.Context, actor string, model *PublicModel, prices []PriceVersion, effective time.Time, immediate bool) error {
	for i := range prices {
		price := &prices[i]
		price.ModelID, price.EffectiveAt, price.Published, price.NoticeID = model.ID, effective, true, ""
		if err := validatePriceDefinition(*price); err != nil {
			return err
		}
		if err := s.validatePriceScope(ctx, actor, *price); err != nil {
			return err
		}
		if immediate {
			history, err := s.HasPriceHistory(ctx, price.Scope, model.ID)
			if err != nil {
				return err
			}
			if history {
				return ErrEffectiveTimeRequired
			}
		}
		if err := s.validatePromotionWindow(ctx, *price); err != nil {
			return err
		}
		if err := s.validateModelPricingPriceID(ctx, *price); err != nil {
			return err
		}
	}
	if prices[0].Rule.Mode == "manual" {
		components := slices.Clone(prices[0].Rule.Components)
		if _, err := applyResolutionPrices(model, &components); err != nil {
			return err
		}
		for i := range prices {
			prices[i].Rule.Components = components
		}
		if err := validateModelPricingRates(*model, prices[0]); err != nil {
			return err
		}
	}
	for _, price := range prices {
		if err := s.validateFutureModelPricingPrices(ctx, *model, price); err != nil {
			return err
		}
	}
	return nil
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
	model.BillingCustomized = true
	return nil
}

func validateModelPricingRates(model PublicModel, price PriceVersion) error {
	if err := validatePriceDefinition(price); err != nil {
		return err
	}
	book := ResolvedPrice{Components: price.Rule.Components, ContextTiers: price.Rule.ContextTiers}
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
	if terms.OfficialPrice != nil {
		return c.applyOfficialModelPricing(ctx, store, change, terms)
	}
	for i := range terms.Prices {
		price := &terms.Prices[i]
		price.EffectiveAt, price.NoticeID = change.EffectiveAt, change.ID
		if err = validatePriceDefinition(*price); err != nil {
			return err
		}
		if err = store.validatePriceScope(ctx, change.OperatorID, *price); err != nil {
			return err
		}
		if err = store.validateModelPricingPriceID(ctx, *price); err != nil {
			return err
		}
	}
	applyCtx := context.WithValue(ctx, catalogApplyKey{}, true)
	if err = store.savePublicModel(applyCtx, change.OperatorID, terms.Model, change.ExpectedVersion); err != nil {
		return err
	}
	for _, price := range terms.Prices {
		if err = store.insertPriceVersion(applyCtx, price); err != nil {
			return err
		}
	}
	if err = c.ValidateChange(applyCtx, store.DB, change); err != nil {
		return err
	}
	for _, price := range terms.Prices {
		if err = c.ValidateCoverage(applyCtx, store.DB, price); err != nil {
			return fmt.Errorf("price coverage validation: %w", err)
		}
	}
	return nil
}
