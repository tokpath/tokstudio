package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

type OfficialModelPricingPublication struct {
	ModelID         string
	ExpectedVersion uint64
	Billing         map[modelruntime.Operation]modelruntime.BillingProfile
	OfficialPrice   OfficialModelPrice
	Prices          []PriceVersion
	EffectiveAt     time.Time
	Evidence        string
}

// PublishOfficialModelPricing schedules a verified first-party price with its
// measuring contract. Existing model-pricing notices and activation handle it.
func (c ChangeController) PublishOfficialModelPricing(ctx context.Context, actor string, in OfficialModelPricingPublication) (CatalogChange, error) {
	if !c.Catalog.platform(actor) || c.ValidateChange == nil || c.ValidateCoverage == nil || c.Audience == nil || c.Notices == nil {
		return CatalogChange{}, ErrCatalogForbidden
	}
	if in.ModelID == "" || in.OfficialPrice.ModelID != in.ModelID {
		return CatalogChange{}, ErrInvalidInput
	}
	effective := in.EffectiveAt.UTC().Truncate(time.Microsecond)
	prices := slices.Clone(in.Prices)
	if len(prices) != 0 {
		if err := ValidateModelPriceBatch(prices); err != nil {
			return CatalogChange{}, err
		}
		for _, price := range prices {
			if price.Official || price.PoolID != "" || price.ModelID != "" && price.ModelID != in.ModelID ||
				!price.EffectiveAt.IsZero() && !price.EffectiveAt.Equal(effective) {
				return CatalogChange{}, ErrInvalidInput
			}
		}
	}
	var change CatalogChange
	err := c.Catalog.mutate(ctx, func(store CommerceCatalog) error {
		now := c.now().Truncate(time.Microsecond)
		if !effective.After(now) {
			return ErrEffectiveTimeRequired
		}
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
		if pending.ID != "" {
			return ErrModelPricingPending
		}
		future, err := store.hasFutureOfficialPrice(ctx, current.ID, now)
		if err != nil {
			return err
		}
		if future {
			return ErrModelPricingPending
		}
		next := current
		next.Billing = maps.Clone(current.Billing)
		if next.Billing == nil {
			next.Billing = map[modelruntime.Operation]modelruntime.BillingProfile{}
		}
		maps.Copy(next.Billing, in.Billing)
		operations := make([]modelruntime.Operation, 0, len(current.Capabilities))
		for _, cap := range current.Capabilities {
			operations = append(operations, cap.Operation)
		}
		if len(operations) == 0 {
			return ErrPublicCapability
		}
		for op, profile := range in.Billing {
			if !slices.Contains(operations, op) || !profile.Valid(op) {
				return ErrInvalidInput
			}
		}
		official := in.OfficialPrice
		official.ID, official.EffectiveAt = uuid.NewString(), effective
		if len(prices) != 0 {
			if err := store.prepareModelPricingBooks(ctx, actor, &next, prices, effective, false); err != nil {
				return err
			}
		}
		if _, err := verifiedOfficialPriceVersion(actor, next, official); err != nil {
			return err
		}
		terms := modelPricingTerms{Model: next, OfficialPrice: &official, Prices: prices, Operations: operations}
		raw, err := json.Marshal(terms)
		if err != nil {
			return err
		}
		change = CatalogChange{ID: uuid.NewString(), OperatorID: actor, Kind: ModelPricingChangeKind, ResourceID: current.ID,
			Payload: raw, Fingerprint: changeFingerprint(ModelPricingChangeKind, current.ID, raw),
			EffectiveAt: effective, ExpectedVersion: current.Version, State: "announcing", Evidence: in.Evidence, CreatedAt: now}
		if err := store.DB.WithContext(ctx).Create(&change).Error; err != nil {
			return err
		}
		operators, err := c.Audience.CatalogNotificationOperators(ctx, store.DB, actor)
		if err != nil {
			return err
		}
		for _, operator := range operators {
			listed, _, err := store.priceNoticeModels(ctx, operator, current.ID, false)
			if err != nil {
				return err
			}
			if len(listed) != 0 {
				if err := store.DB.WithContext(ctx).Table("tokenhub_catalog_change_audiences").Create(map[string]any{
					"change_id": change.ID, "operator_id": operator,
				}).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	return change, err
}

func verifiedOfficialPriceVersion(actor string, model PublicModel, price OfficialModelPrice) (PriceVersion, error) {
	source, err := url.Parse(price.SourceURL)
	if err != nil || source.Scheme != "https" || source.Hostname() == "" || source.User != nil ||
		price.Rule.Mode != "manual" || price.Provider == "" || price.OfficialModel == "" ||
		!strings.HasPrefix(price.SourceVersion, VerifiedFirstPartyPricePrefix) || price.ModelID != model.ID ||
		model.OfficialProvider != "" && (model.OfficialProvider != price.Provider || model.OfficialModel != price.OfficialModel) {
		return PriceVersion{}, ErrInvalidInput
	}
	if _, err := price.factor(); err != nil {
		return PriceVersion{}, err
	}
	book := PriceVersion{ID: price.ID, ModelID: model.ID, Scope: poolPriceScope(actor, ""),
		Official: true, Layer: "regular", EffectiveAt: price.EffectiveAt, Published: true, Rule: price.Rule}
	return book, validateModelPricingRates(model, book)
}

// stageVerifiedOfficialPrices is used under the catalog's write lock when an
// official-price batch and its pool rules share a future activation time.
func (s CommerceCatalog) stageVerifiedOfficialPrices(ctx context.Context, actor string, prices []OfficialModelPrice, now, effective time.Time) ([]PriceVersion, error) {
	if !s.platform(actor) {
		return nil, ErrCatalogForbidden
	}
	if len(prices) == 0 || !effective.After(now) {
		return nil, ErrEffectiveTimeRequired
	}
	out := make([]PriceVersion, 0, len(prices))
	for _, price := range prices {
		current, err := s.activePublicModel(ctx, price.ModelID)
		if err != nil {
			return nil, err
		}
		if price.ModelVersion != current.Version {
			return nil, ErrCatalogVersion
		}
		change, err := s.pendingBillingChange(ctx, current)
		if err != nil {
			return nil, err
		}
		future, err := s.hasFutureOfficialPrice(ctx, current.ID, now)
		if err != nil {
			return nil, err
		}
		if change.ID != "" || future {
			return nil, ErrModelPricingPending
		}
		price.ID, price.EffectiveAt = uuid.NewString(), effective
		version, err := verifiedOfficialPriceVersion(actor, current, price)
		if err != nil {
			return nil, err
		}
		if err := s.insertOfficialModelPrice(ctx, price); err != nil {
			return nil, err
		}
		out = append(out, version)
	}
	return out, nil
}

func (s CommerceCatalog) hasFutureOfficialPrice(ctx context.Context, modelID string, now time.Time) (bool, error) {
	var exists bool
	err := s.DB.WithContext(ctx).Raw(`SELECT EXISTS(SELECT 1 FROM tokenhub_official_model_prices
		WHERE public_model_id=? AND effective_at>?)`, modelID, now).Scan(&exists).Error
	return exists, err
}

func (s CommerceCatalog) officialPricePublicationPending(ctx context.Context, model PublicModel, now time.Time) (bool, error) {
	var exists bool
	err := s.DB.WithContext(ctx).Raw(`SELECT EXISTS(SELECT 1 FROM tokenhub_catalog_changes
		WHERE operator_id=? AND resource_id=? AND expected_version=? AND kind=? AND state IN ('announcing','announced')
		AND jsonb_typeof(payload->'official_price')='object')
		OR EXISTS(SELECT 1 FROM tokenhub_official_model_prices
		WHERE public_model_id=? AND effective_at>? AND starts_with(definition->>'source_version', ?))`,
		s.PlatformOperatorID, model.ID, model.Version, ModelPricingChangeKind, model.ID, now, VerifiedFirstPartyPricePrefix).Scan(&exists).Error
	return exists, err
}

func (c ChangeController) applyOfficialModelPricing(ctx context.Context, store CommerceCatalog, change CatalogChange, terms modelPricingTerms) error {
	current, err := store.PublicModel(ctx, change.ResourceID)
	if err != nil {
		return err
	}
	if current.Version != change.ExpectedVersion {
		return ErrCatalogVersion
	}
	next := terms.Model
	if err := preparePublicCapabilities(&next, &current); err != nil {
		return err
	}
	price := *terms.OfficialPrice
	price.EffectiveAt = change.EffectiveAt
	official, err := verifiedOfficialPriceVersion(change.OperatorID, next, price)
	if err != nil {
		return err
	}
	if terms.Model.Billing != nil && billingTemplateChanged(current, next) {
		if err := store.savePublicModel(ctx, change.OperatorID, next, change.ExpectedVersion); err != nil {
			return err
		}
	}
	if err := store.insertOfficialModelPrice(ctx, price); err != nil {
		return err
	}
	for _, price := range terms.Prices {
		price.EffectiveAt, price.NoticeID = change.EffectiveAt, change.ID
		if err := validatePriceDefinition(price); err != nil {
			return err
		}
		if err := store.validatePriceScope(ctx, change.OperatorID, price); err != nil {
			return err
		}
		if err := store.validatePromotionWindow(ctx, price); err != nil {
			return err
		}
		if err := store.validateModelPricingPriceID(ctx, price); err != nil {
			return err
		}
		if err := store.insertPriceVersion(ctx, price); err != nil {
			return err
		}
	}
	if err := c.ValidateChange(ctx, store.DB, change); err != nil {
		return err
	}
	for _, price := range append(terms.Prices, official) {
		price.EffectiveAt = change.EffectiveAt
		if err := c.ValidateCoverage(ctx, store.DB, price); err != nil {
			return fmt.Errorf("price coverage validation: %w", err)
		}
	}
	return nil
}

// ResolvePlannedOfficialModelPrice verifies a scheduled publication against
// the selected scope using the same inheritance rules as the public preview.
func (s CommerceCatalog) ResolvePlannedOfficialModelPrice(ctx context.Context, change CatalogChange, scope PriceScope) (ResolvedPrice, error) {
	terms, err := change.modelPricingTerms()
	if err != nil || terms.OfficialPrice == nil {
		return ResolvedPrice{}, ErrInvalidInput
	}
	source := s.plannedOfficialPriceSource(change, terms)
	return (PriceResolver{Source: source}).Resolve(ctx, scope, change.ResourceID, change.EffectiveAt)
}

func (s CommerceCatalog) plannedOfficialPriceSource(change CatalogChange, terms modelPricingTerms) plannedPriceSource {
	official := *terms.OfficialPrice
	official.EffectiveAt = change.EffectiveAt
	plans := slices.Clone(terms.Prices)
	for i := range plans {
		plans[i].EffectiveAt = change.EffectiveAt
	}
	return plannedPriceSource{Base: plannedOfficialPriceVersions{CommerceCatalog: s, Price: official}, Plans: plans}
}

type plannedOfficialPriceVersions struct {
	CommerceCatalog
	Price OfficialModelPrice
}

func (s plannedOfficialPriceVersions) EffectivePriceVersions(ctx context.Context, scope PriceScope, model string, at time.Time) ([]PriceVersion, error) {
	versions, err := s.CommerceCatalog.EffectivePriceVersions(ctx, scope, model, at)
	if err != nil || !s.platform(scope.SellerID) || model != s.Price.ModelID || at.Before(s.Price.EffectiveAt) {
		return versions, err
	}
	pool, err := s.PoolIDForModel(ctx, model)
	if err != nil {
		return nil, err
	}
	rule, err := s.poolPriceRule(ctx, pool, scope, at, "")
	if errors.Is(err, ErrPriceUnavailable) {
		return versions, nil
	}
	if err != nil {
		return nil, err
	}
	versions = slices.DeleteFunc(versions, func(version PriceVersion) bool { return version.PoolID != "" })
	return append(versions, rule.withOfficialPoolBase(s.Price, model)), nil
}
