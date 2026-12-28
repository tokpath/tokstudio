package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

type resolutionChangesKey struct{}

// WithoutResolutionChanges permits pricing of existing sizes while preventing
// the price operation from adding sizes to the public measuring contract.
func WithoutResolutionChanges(ctx context.Context) context.Context {
	return context.WithValue(ctx, resolutionChangesKey{}, true)
}

func (s CommerceCatalog) canAddResolution(ctx context.Context, actor string) bool {
	blocked, _ := ctx.Value(resolutionChangesKey{}).(bool)
	return s.platform(actor) && !blocked
}

// EstimateCharge conservatively reserves the most expensive price available
// within the estimated input context. Input estimates can overstate usage.
func (p ResolvedPrice) EstimateCharge(billing *modelruntime.BillingProfile, quantities map[string]string) (*big.Rat, error) {
	p = p.pinWindow()
	tiered := len(p.ContextTiers) > 0
	maximum, err := p.withContextRates(nil).estimateCharge(billing, quantities, tiered)
	if err != nil || len(p.ContextTiers) == 0 {
		return maximum, err
	}
	input, err := contextInputQuantity(billing, quantities, nil, true)
	if err != nil {
		return nil, err
	}
	for _, tier := range p.ContextTiers {
		if input != nil && input.Cmp(big.NewRat(tier.AboveInputTokens, 1)) <= 0 {
			continue
		}
		amount, err := p.withContextRates(tier.Rates).estimateCharge(billing, quantities, true)
		if err != nil {
			return nil, err
		}
		if amount.Cmp(maximum) > 0 {
			maximum = amount
		}
	}
	return maximum, nil
}

// Before the cache split is known, all tokens in an item with a variable cache
// estimate can take the highest rate in this retail or supply book.
func (p ResolvedPrice) estimateCharge(billing *modelruntime.BillingProfile, quantities map[string]string, priceCacheReads bool) (*big.Rat, error) {
	if billing == nil {
		return p.charge(quantities)
	}
	var reserved map[string]string
	for _, item := range billing.Input {
		if item.Template != "tokens" || len(item.CacheWrite) == 0 && !priceCacheReads {
			continue
		}
		input := item.Key("input")
		total, ok := quantities[input]
		if !ok {
			return nil, fmt.Errorf("missing usage %s", input)
		}
		if reserved == nil {
			reserved = maps.Clone(quantities)
		}
		var highest *big.Rat
		var selected string
		for _, component := range item.Components("input") {
			rate, ok := p.matchingRate(component.Key)
			if !ok && modelruntime.IsCacheWriteComponent(component.Key) {
				delete(reserved, component.Key)
				continue
			}
			if !ok || rate.Unit != component.Unit {
				return nil, fmt.Errorf("%w: unpriced metering component %s", ErrPriceUnavailable, component.Key)
			}
			unitRate, err := extremeRate(rate, false)
			if err != nil {
				return nil, err
			}
			if highest == nil || unitRate.Cmp(highest) > 0 {
				selected, highest = component.Key, unitRate
			}
			reserved[component.Key] = "0"
		}
		reserved[selected] = total
	}
	if reserved != nil {
		quantities = reserved
	}
	return p.charge(quantities)
}

func activePrice(price ResolvedPrice, keys map[string]string) ResolvedPrice {
	needed := map[string]bool{}
	for key := range keys {
		needed[key] = true
		if parent, ok := resolutionParent(key); ok {
			needed[parent] = true
		}
	}
	out := price
	out.Components = nil
	for _, component := range price.Components {
		if needed[component.Key] {
			out.Components = append(out.Components, component)
		}
	}
	out.ContextTiers = nil
	if len(price.ContextTiers) > 0 {
		tiers := cloneContextPriceTiers(price.ContextTiers)
		hasOverrides := false
		for _, tier := range tiers {
			maps.DeleteFunc(tier.Rates, func(key, _ string) bool { return !needed[key] })
			hasOverrides = hasOverrides || len(tier.Rates) > 0
		}
		if hasOverrides {
			out.ContextTiers = tiers
		}
	}
	return out
}
func mergeBillingLabel(current, next string) string {
	head, tail, ok := strings.Cut(current, " · ")
	nextHead, nextTail, nextOK := strings.Cut(next, " · ")
	if !ok || !nextOK || tail != nextTail {
		return current
	}
	for _, name := range strings.Split(head, "、") {
		if name == nextHead {
			return current
		}
	}
	return head + "、" + nextHead + " · " + tail
}
func (m PublicModel) BillingComponents() []modelruntime.BillingComponent {
	index := map[string]int{}
	out := []modelruntime.BillingComponent{}
	for _, capability := range m.Capabilities {
		profile := m.billingProfile(capability.Operation)
		for _, component := range profile.Components(capability.Operation) {
			if at, seen := index[component.Key]; seen {
				out[at].Label = mergeBillingLabel(out[at].Label, component.Label)
				continue
			}
			index[component.Key] = len(out)
			out = append(out, component)
		}
	}
	return out
}
func (m PublicModel) billingProfile(op modelruntime.Operation) modelruntime.BillingProfile {
	if profile, exists := m.Billing[op]; exists {
		return profile
	}
	return modelruntime.DefaultBilling(op)
}
func (s CommerceCatalog) UpdateBilling(ctx context.Context, actor, id string, op modelruntime.Operation, profile modelruntime.BillingProfile, expected uint64) error {
	if !s.platform(actor) {
		return ErrCatalogForbidden
	}
	if !profile.Valid(op) {
		return ErrInvalidInput
	}
	m, e := s.PublicModel(ctx, id)
	if e != nil {
		return e
	}
	found := false
	for _, c := range m.Capabilities {
		if c.Operation == op {
			found = true
		}
	}
	if !found {
		return ErrInvalidInput
	}
	if m.Billing == nil {
		m.Billing = map[modelruntime.Operation]modelruntime.BillingProfile{}
	}
	m.Billing[op] = profile
	m.BillingCustomized = true
	return s.SavePublicModel(ctx, actor, m, expected)
}

// applyResolutionPrices records a size across every capability using the
// meter. Legacy identifiers stay valid and share the supplied size price.
func applyResolutionPrices(model *PublicModel, components *[]ComponentRate) (bool, error) {
	if model.Billing == nil {
		model.Billing = map[modelruntime.Operation]modelruntime.BillingProfile{}
	}
	changed := false
	var aliases []ComponentRate
	for i, component := range *components {
		parent, size, ok := modelruntime.SplitResolution(component.Key)
		if !ok {
			continue
		}
		ids, added, e := ensureModelSize(model, parent, size)
		if e != nil {
			return false, e
		}
		(*components)[i].Key = parent + ":" + ids[0]
		for _, id := range ids[1:] {
			component.Key = parent + ":" + id
			aliases = append(aliases, component)
		}
		changed = changed || added
	}
	*components = append(*components, aliases...)
	return changed, nil
}

func ensureModelSize(model *PublicModel, parent, size string) ([]string, bool, error) {
	type meter struct {
		operation modelruntime.Operation
		direction string
		index     int
	}
	var missing []meter
	var existing []modelruntime.BillingVariant
	seen := map[modelruntime.Operation]bool{}
	for _, capability := range model.Capabilities {
		operation := capability.Operation
		if seen[operation] {
			continue
		}
		seen[operation] = true
		profile := model.billingProfile(operation)
		for _, direction := range []string{"input", "output"} {
			for index, item := range profile.Items(direction) {
				if item.Key(direction) != parent {
					continue
				}
				if item.Template == "tokens" || item.Modality != "image" && item.Modality != "video" {
					return nil, false, ErrInvalidInput
				}
				item.Variants = slices.Clone(item.Variants)
				id, added, e := item.EnsureSize(size)
				if e != nil {
					return nil, false, ErrInvalidInput
				}
				if added {
					missing = append(missing, meter{operation, direction, index})
					continue
				}
				for _, variant := range item.Variants {
					if variant.ID != id {
						continue
					}
					if variant.Size != size || len(existing) > 0 && existing[0].Quality != variant.Quality {
						return nil, false, ErrInvalidInput
					}
					if !slices.ContainsFunc(existing, func(source modelruntime.BillingVariant) bool { return source.ID == id }) {
						existing = append(existing, variant)
					}
				}
			}
		}
	}
	if len(existing) == 0 {
		if len(missing) == 0 {
			return nil, false, ErrInvalidInput
		}
		existing = append(existing, modelruntime.BillingVariant{ID: size, Name: size, Size: size})
	}
	for _, target := range missing {
		profile := model.billingProfile(target.operation)
		items := slices.Clone(profile.Items(target.direction))
		items[target.index].Variants = append(slices.Clone(items[target.index].Variants), existing[0])
		if target.direction == "output" {
			profile.Output = items
		} else {
			profile.Input = items
		}
		if !profile.Valid(target.operation) {
			return nil, false, ErrInvalidInput
		}
		model.Billing[target.operation] = profile
	}
	ids := make([]string, 0, len(existing))
	for _, variant := range existing {
		ids = append(ids, variant.ID)
	}
	return ids, len(missing) > 0, nil
}
func (s CommerceCatalog) syncResolutionPrices(ctx context.Context, actor string, v *PriceVersion) error {
	model, e := s.PublicModel(ctx, v.ModelID)
	if e != nil {
		return e
	}
	pending, e := s.pendingBillingChange(ctx, model)
	if e != nil {
		return e
	}
	if pending.ID != "" {
		return s.preparePendingBillingPrice(ctx, actor, model, &pending, v)
	}
	changed, e := applyResolutionPrices(&model, &v.Rule.Components)
	if e != nil || !changed {
		return e
	}
	if !s.canAddResolution(ctx, actor) {
		return ErrResolutionPrice
	}
	// The price publication is the notice. Resolution meters have to exist at
	// the same moment, including for a model that is already open.
	return s.savePublicModel(context.WithValue(ctx, catalogApplyKey{}, true), actor, model, model.Version)
}

// Prices can be prepared while a template is being announced. Sizes belong to
// that pending template, so saving a price must not advance the live model CAS
// and invalidate its pending change. Old meters retain their previous rates
// until the runtime switches templates; only the selected profile is billed.
func (s CommerceCatalog) preparePendingBillingPrice(ctx context.Context, actor string, current PublicModel, change *CatalogChange, price *PriceVersion) error {
	next, e := change.PlannedBillingModel()
	if e != nil {
		return e
	}
	if e = preparePublicCapabilities(&next, &current); e != nil {
		return e
	}
	if next.Billing == nil {
		next.Billing = current.Billing
	}
	changed, e := applyResolutionPrices(&next, &price.Rule.Components)
	if e != nil {
		return e
	}
	if changed {
		if !s.canAddResolution(ctx, actor) {
			return ErrResolutionPrice
		}
		var payload any = next
		if change.Kind == ModelPricingChangeKind {
			terms, e := change.modelPricingTerms()
			if e != nil {
				return e
			}
			terms.Model = next
			payload = terms
		}
		raw, e := json.Marshal(payload)
		if e != nil {
			return e
		}
		if e = s.DB.WithContext(ctx).Model(change).Updates(map[string]any{"payload": raw, "fingerprint": changeFingerprint(change.Kind, next.ID, raw)}).Error; e != nil {
			return e
		}
	}
	previous, e := (PriceResolver{Source: billingRegularSource{CommerceCatalog: s, Scope: price.Scope}}).Resolve(ctx, price.Scope, current.ID, price.EffectiveAt)
	if errors.Is(e, ErrPriceUnavailable) {
		return nil
	}
	if e != nil {
		return e
	}
	factor, e := previous.Factor()
	if e != nil {
		return e
	}
	wanted, provided := map[string]bool{}, map[string]bool{}
	for _, component := range current.BillingComponents() {
		wanted[component.Key] = true
	}
	for _, component := range next.BillingComponents() {
		if modelruntime.IsCacheWriteComponent(component.Key) {
			// The new version can intentionally omit a shared optional write price.
			delete(wanted, component.Key)
		}
	}
	for _, component := range price.Rule.Components {
		provided[component.Key] = true
	}
	carried := map[string]bool{}
	for _, component := range previous.Components {
		if !wanted[component.Key] || provided[component.Key] {
			continue
		}
		rate, e := PriceDecimal(component.Rate)
		if e != nil {
			return e
		}
		component.Rate, e = exactPublicDecimal(new(big.Rat).Mul(rate, factor))
		if e != nil {
			return e
		}
		price.Rule.Components = append(price.Rule.Components, component)
		provided[component.Key] = true
		carried[component.Key] = true
	}
	for _, win := range previous.WorkdayWindows {
		for key := range win.Rates {
			if carried[key] {
				return ErrInvalidInput
			}
		}
	}
	return carryContextPrices(&price.Rule, previous.ContextTiers, carried, factor)
}

type billingRegularSource struct {
	CommerceCatalog
	Scope PriceScope
}

func (s billingRegularSource) EffectivePriceVersions(ctx context.Context, scope PriceScope, model string, at time.Time) ([]PriceVersion, error) {
	rows, e := s.CommerceCatalog.EffectivePriceVersions(ctx, scope, model, at)
	if e != nil || scope != s.Scope {
		return rows, e
	}
	regular := []PriceVersion{}
	for _, row := range rows {
		if row.Layer == "regular" {
			regular = append(regular, row)
		}
	}
	return regular, nil
}
