package portal

import (
	"encoding/json"
	"errors"
	"math/big"

	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

type onboardingContextRate struct {
	AboveInputTokens int64  `json:"above_input_tokens"`
	SourcePrice      string `json:"source_price,omitempty"`
	AmountATG        string `json:"amount_atg"`
}

type onboardingPriceReview struct {
	ContextRates    []onboardingContextRate `json:"context_rates,omitempty"`
	Component       string                  `json:"component"`
	Label           string                  `json:"label"`
	Unit            string                  `json:"unit"`
	Per             string                  `json:"per"`
	BuyerID         string                  `json:"buyer_id,omitempty"`
	Source          string                  `json:"source,omitempty"`
	SourceURL       string                  `json:"source_url,omitempty"`
	SourceVersion   string                  `json:"source_version,omitempty"`
	SourceProvider  string                  `json:"source_provider,omitempty"`
	SourceModel     string                  `json:"source_model,omitempty"`
	SourceCurrency  string                  `json:"source_currency,omitempty"`
	SourceComponent string                  `json:"source_component,omitempty"`
	SourcePrice     string                  `json:"source_price,omitempty"`
	AmountATG       string                  `json:"amount_atg,omitempty"`
	SuggestedATG    string                  `json:"suggested_atg,omitempty"`
	PreviousATG     string                  `json:"previous_atg,omitempty"`
	Method          string                  `json:"method"`
}

func validOnboardingMultiplier(value string) bool {
	if value == "" {
		return true
	}
	rate, err := ledger.ParseDecimal(value)
	return err == nil && rate.Sign() > 0
}

func validOnboardingOverrides(values map[string]string) bool {
	if len(values) > 128 {
		return false
	}
	for key, value := range values {
		if len(key) > 100 || key == "" || len(value) > 45 {
			return false
		}
		if _, err := catalog.PriceDecimal(value); err != nil {
			return false
		}
	}
	return true
}

func onboardingATG(amount, fx, ratio ledger.Decimal, multiplier string) (string, bool) {
	multiple, err := catalog.PriceDecimal(multiplier)
	if err != nil {
		return "", false
	}
	value := new(big.Rat).Mul(amount.Rat(), fx.Rat())
	value.Mul(value, ratio.Rat())
	value.Mul(value, multiple)
	text := onboardingDecimal(value)
	whole, _, _ := strings.Cut(text, ".")
	return text, len(whole) <= 20 && (text != "0" || value.Sign() == 0)
}

func onboardingDecimal(amount *big.Rat) string {
	return strings.TrimRight(strings.TrimRight(amount.FloatString(24), "0"), ".")
}

// The official directory expresses these amounts in currency per million
// tokens. An absent cache-read discount uses the base input rate. Explicit
// zero values are retained. Each context tier uses the same meter mapping.
// Separate rates inside an aggregate meter require an operator choice.
func onboardingOfficialRate(ref *modelpricing.DirectoryModel, component modelruntime.BillingComponent) (ledger.Decimal, string, bool) {
	if ref == nil || component.Unit != "token" || component.Per != "1000000" {
		return ledger.Zero(), "", false
	}
	return onboardingRateForMeter(ref.Pricing.Base, component)
}

func onboardingRateForMeter(rates map[string]ledger.Decimal, component modelruntime.BillingComponent) (ledger.Decimal, string, bool) {
	key, inputKey := "", ""
	switch component.Key {
	case "input", "output", "input_audio_tokens", "output_audio_tokens":
		key = strings.TrimSuffix(component.Key, "_tokens")
	case "input_text_tokens", "output_text_tokens":
		key = strings.SplitN(component.Key, "_", 2)[0]
	case "cache", "cache_text":
		key, inputKey = "cache_read", "input"
	case "cache_write", "cache_write_text":
		key = "cache_write"
	}
	if key == "" {
		return ledger.Zero(), "", false
	}
	rate, exists := rates[key]
	if !exists && key == "cache_write" {
		return rate, "", false
	}
	if !exists && inputKey != "" {
		key = inputKey
		rate, exists = rates[key]
	}
	// The official output audio or reasoning price can differ from the rate
	// of the inclusive total-token meter. The pricing template distinguishes
	// those amounts only if it can reliably meter them separately.
	conflictingKeys := map[string][]string{
		"input":  {"input_audio"},
		"output": {"output_audio", "reasoning"},
	}
	for _, subKey := range conflictingKeys[component.Key] {
		if separate, ok := rates[subKey]; ok && separate.Cmp(rate) != 0 {
			return rate, key, false
		}
	}
	return rate, key, exists
}

type onboardingBookInput struct {
	Scope      catalog.PriceScope
	Multiplier string
	Overrides  map[string]string
}

type onboardingBookState struct {
	Versions  []catalog.PriceVersion
	Automatic []string
}

func (book onboardingBookState) current(at time.Time) *catalog.PriceVersion {
	for _, v := range book.Versions {
		if v.Published && v.Layer == "regular" && !v.EffectiveAt.After(at) && (v.EndsAt == nil || v.EndsAt.After(at)) {
			return &v
		}
	}
	return nil
}

func (book onboardingBookState) hasScheduled(at time.Time) bool {
	return slices.ContainsFunc(book.Versions, func(v catalog.PriceVersion) bool {
		return v.Layer == "regular" && v.EffectiveAt.After(at)
	})
}

func (book onboardingBookState) hasPromotion(at time.Time) bool {
	return slices.ContainsFunc(book.Versions, func(v catalog.PriceVersion) bool {
		return v.Layer == "promotion" && (v.EndsAt == nil || v.EndsAt.After(at))
	})
}

func onboardingPriceOrigins(db *gorm.DB, priceID string) ([]string, error) {
	var origin struct{ AutomaticComponents json.RawMessage }
	err := db.Table("portal_onboarding_price_origins").Select("automatic_components").Where("price_id=?", priceID).Take(&origin).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	var components []string
	if err == nil {
		err = json.Unmarshal(origin.AutomaticComponents, &components)
	}
	return components, err
}

func planOnboardingBook(result *onboardingRowReview, preview onboardingPreviewResult, meters []modelruntime.BillingComponent, in onboardingBookInput, book onboardingBookState, media map[string]onboardingMediaRate, updateExisting bool) *onboardingBookPlan {
	label := "ATG"
	if in.Scope.BuyerID != "" {
		for _, target := range result.Targets {
			if target.OperatorID == in.Scope.BuyerID {
				label = target.Name
				break
			}
		}
	}
	current := book.current(preview.ReviewedAt)
	if book.hasPromotion(preview.ReviewedAt) {
		result.difference("价本 {scope} 已有活动价，保留原活动价及时间。", "scope", label)
	}
	previous := make(map[string]catalog.ComponentRate)
	if current != nil {
		for _, rate := range current.Rule.Components {
			previous[rate.Key] = rate
		}
	}
	next := make(map[string]catalog.ComponentRate, len(meters))
	plan := onboardingBookPlan{
		Price:  catalog.PriceVersion{ID: uuid.NewString(), Scope: in.Scope, ModelID: result.PublicModelID, Layer: "regular", Rule: catalog.PriceRule{Mode: "manual"}},
		Notice: len(book.Versions) > 0,
	}
	known := make(map[string]bool, len(meters))
	var missing []string
	firstPrice := len(result.Prices)
	for _, meter := range meters {
		known[meter.Key] = true
		prior := previous[meter.Key]
		parent, _, variant := strings.Cut(meter.Key, ":")
		inherited := variant && prior.Key == "" && previous[parent].Unit == meter.Unit
		if inherited {
			prior = previous[parent]
		}
		row, rate, automatic := reviewOnboardingRate(result.Official, preview, meter, in, prior, slices.Contains(book.Automatic, meter.Key), media[meter.Key], updateExisting)
		result.Prices = append(result.Prices, row)
		if inherited && row.Method == "preserved" {
			continue
		}
		if rate.Rate != "" {
			next[meter.Key] = rate
		} else if !modelruntime.IsCacheWriteComponent(meter.Key) || row.SourceComponent != "" {
			missing = append(missing, meter.Key)
		}
		if automatic {
			plan.Automatic = append(plan.Automatic, meter.Key)
		}
	}
	plan.Price.Rule.ContextTiers = onboardingContextPrices(result, result.Prices[firstPrice:], preview, meters, in, current, next)
	for key := range in.Overrides {
		if !known[key] {
			result.issue("价本 {scope} 的单价项 {component} 不属于当前计量模板。", "scope", label, "component", key)
		}
	}
	if current != nil && current.Rule.Mode != "manual" {
		result.difference("价本 {scope} 采用跟随规则，该规则已保留。", "scope", label)
		if len(in.Overrides) > 0 {
			result.issue("价本 {scope} 采用跟随规则，请在定价工作台审核改价。", "scope", label)
		}
		return nil
	}
	if len(missing) > 0 {
		result.issue("价本 {scope} 需要填写 ATG 单价（{components}）。", "scope", label, "components", strings.Join(missing, ", "))
		return nil
	}
	if current != nil && !updateExisting {
		if len(in.Overrides) > 0 {
			result.issue("改动现有价本 {scope} 前，请确认更新已有价。", "scope", label)
		}
		return nil
	}

	changed := current == nil || !slices.EqualFunc(current.Rule.ContextTiers, plan.Price.Rule.ContextTiers, sameOnboardingTier)
	for _, meter := range meters {
		if rate, ok := next[meter.Key]; ok {
			plan.Price.Rule.Components = append(plan.Price.Rule.Components, rate)
			changed = changed || !sameOnboardingRate(rate, previous[meter.Key])
		}
	}
	// Keep all existing manual keys, even if an older book still carries
	// entries used by another meter or the buy-side pricing editor.
	if current != nil {
		for _, rate := range current.Rule.Components {
			if !known[rate.Key] {
				plan.Price.Rule.Components = append(plan.Price.Rule.Components, rate)
			}
		}
	}
	if !changed || len(plan.Price.Rule.Components) == 0 {
		return nil
	}
	result.difference("拟为价本 {scope} 发布常规价。", "scope", label)
	if book.hasScheduled(preview.ReviewedAt) {
		result.issue("价本 {scope} 已有生效计划，请先在定价工作台核对。", "scope", label)
	}
	return &plan
}

func sameOnboardingRate(a, b catalog.ComponentRate) bool {
	if a.Key != b.Key || a.Unit != b.Unit {
		return false
	}
	rateA, errA := catalog.PriceDecimal(a.Rate)
	rateB, errB := catalog.PriceDecimal(b.Rate)
	perA, perErrA := catalog.PriceDecimal(a.Per)
	perB, perErrB := catalog.PriceDecimal(b.Per)
	return errA == nil && errB == nil && perErrA == nil && perErrB == nil && rateA.Mul(rateA, perB).Cmp(rateB.Mul(rateB, perA)) == 0
}

func reviewOnboardingRate(ref *modelpricing.DirectoryModel, preview onboardingPreviewResult, meter modelruntime.BillingComponent, in onboardingBookInput, previous catalog.ComponentRate, wasAutomatic bool, media onboardingMediaRate, updateExisting bool) (onboardingPriceReview, catalog.ComponentRate, bool) {
	row := onboardingPriceReview{Component: meter.Key, Label: meter.Label, Unit: meter.Unit, Per: meter.Per, BuyerID: in.Scope.BuyerID, Method: "manual_required"}
	if previous.Unit == meter.Unit {
		amount, amountErr := catalog.PriceDecimal(previous.Rate)
		per, perErr := catalog.PriceDecimal(previous.Per)
		nextPer, _ := catalog.PriceDecimal(meter.Per)
		if amountErr == nil && perErr == nil && per.Sign() > 0 {
			row.PreviousATG = onboardingDecimal(amount.Mul(amount, nextPer).Quo(amount, per))
		}
	}
	amount, sourceKey, auto := onboardingOfficialRate(ref, meter)
	if sourceKey != "" {
		row.SourceCurrency, row.SourceComponent = ref.Pricing.Currency, sourceKey
		row.Source, row.SourceURL, row.SourceVersion = ref.Source, ref.SourceURL, ref.Version
		row.SourceProvider, row.SourceModel = ref.Provider, ref.ID
		if baseAmount, hasBase := ref.Pricing.Base[sourceKey]; hasBase {
			row.SourcePrice = baseAmount.String()
		}
	}
	if media.SourceKey != "" {
		row.SourceCurrency, row.SourceComponent, row.SourcePrice = "USD", media.SourceKey, media.Amount.String()
		row.Source, row.SourceURL, row.SourceVersion = "Bifrost", "https://getbifrost.ai/datasheet", media.Version
		row.SourceProvider, row.SourceModel = media.Provider, media.Model
		amount, auto = media.Amount, true
	}
	if auto && preview.FXQuote != nil && preview.Monetary != nil && preview.FXQuote.BaseCurrency == row.SourceCurrency {
		row.SuggestedATG, auto = onboardingATG(amount, preview.FXQuote.Rate, preview.Monetary.AtgPerUnit, in.Multiplier)
		if !auto {
			row.SuggestedATG = ""
		}
	}
	rate := catalog.ComponentRate{Key: meter.Key, Unit: meter.Unit, Per: meter.Per}
	switch {
	case in.Overrides[meter.Key] != "" && (updateExisting || previous.Key == ""):
		row.AmountATG, row.Method = in.Overrides[meter.Key], "manual"
	case row.PreviousATG != "" && (!updateExisting || !wasAutomatic || row.SuggestedATG == ""):
		row.AmountATG, row.Method = row.PreviousATG, "preserved"
		return row, previous, wasAutomatic
	case row.SuggestedATG != "":
		row.AmountATG, row.Method = row.SuggestedATG, "official"
	}
	rate.Rate = row.AmountATG
	return row, rate, row.Method == "official"
}
