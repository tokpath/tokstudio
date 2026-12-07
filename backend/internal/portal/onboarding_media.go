package portal

import (
	"context"
	"encoding/json"
	"math/big"
	"slices"
	"strconv"
	"time"

	"github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

type onboardingMediaRate struct {
	Amount    ledger.Decimal
	SourceKey string
	Version   string
	Provider  string
	Model     string
}

func onboardingMediaRates(ctx context.Context, service *modelpricing.Service, conn catalog.SupplierConnection, item catalog.SupplierConnectionModel, model catalog.PublicModel, ref *modelpricing.DirectoryModel) (map[string]onboardingMediaRate, error) {
	meters := model.BillingComponents()
	if !slices.ContainsFunc(meters, func(m modelruntime.BillingComponent) bool { return m.Unit != "token" }) {
		return nil, nil
	}
	provider, upstream := conn.Adapter, item.Model
	if ref != nil {
		provider, upstream = ref.Provider, ref.ID
		if provider == "google" {
			provider = "gemini"
		}
	} else if !standardOnboardingEndpoint(conn) {
		return nil, nil
	}
	raw, err := service.Snapshot(ctx, provider, upstream, time.Time{})
	if err != nil {
		return nil, err
	}
	var sheet modelpricing.Snapshot
	if err := json.Unmarshal(raw, &sheet); err != nil {
		return nil, err
	}
	rates := make(map[string]onboardingMediaRate)
	ambiguous := make(map[string]bool)
	for _, record := range sheet.Rows {
		for _, component := range meters {
			if ambiguous[component.Key] {
				continue
			}
			key, amount, ok := bifrostOnboardingMediaRate(record, component)
			if !ok {
				continue
			}
			if prior, exists := rates[component.Key]; exists && prior.Amount.Cmp(amount) != 0 {
				ambiguous[component.Key] = true
				delete(rates, component.Key)
				continue
			}
			rates[component.Key] = onboardingMediaRate{Amount: amount, SourceKey: key, Version: sheet.Version, Provider: provider, Model: upstream}
		}
	}
	return rates, nil
}

func bifrostOnboardingMediaRate(row tables.TableModelPricing, component modelruntime.BillingComponent) (string, ledger.Decimal, bool) {
	var price *float64
	source := ""
	sourcePer := int64(1)
	switch component.Key {
	case "input_text_characters":
		if row.Mode == "audio_speech" {
			price, source = row.InputCostPerCharacter, "input_cost_per_character"
		}
	case "input_audio_seconds":
		if row.Mode == "audio_transcription" {
			price, source = row.InputCostPerAudioPerSecond, "input_cost_per_audio_per_second"
			if price == nil {
				price, source = row.InputCostPerSecond, "input_cost_per_second"
			}
		}
	case "output_audio_seconds":
		if row.Mode == "audio_speech" {
			price, source = row.OutputCostPerSecond, "output_cost_per_second"
		}
	case "output_video_seconds":
		if row.Mode == "video_generation" {
			price, source = row.OutputCostPerVideoPerSecond, "output_cost_per_video_per_second"
			if price == nil {
				price, source = row.OutputCostPerSecond, "output_cost_per_second"
			}
		}
	case "input_image_images", "output_image_images", "input_image_megapixels", "output_image_megapixels":
		if row.Mode == "image_generation" || row.Mode == "image_edit" {
			switch component.Key {
			case "input_image_images":
				price, source = row.InputCostPerImage, "input_cost_per_image"
			case "output_image_images":
				price, source = row.OutputCostPerImage, "output_cost_per_image"
			case "input_image_megapixels":
				price, source = row.InputCostPerPixel, "input_cost_per_pixel"
				sourcePer = 1000000
			case "output_image_megapixels":
				price, source = row.OutputCostPerPixel, "output_cost_per_pixel"
				sourcePer = 1000000
			}
		}
	}
	if price == nil || *price < 0 {
		return "", ledger.Zero(), false
	}
	value, ok := new(big.Rat).SetString(strconv.FormatFloat(*price, 'g', -1, 64))
	if !ok {
		return "", ledger.Zero(), false
	}
	per, err := catalog.PriceDecimal(component.Per)
	if err != nil {
		return "", ledger.Zero(), false
	}
	value.Mul(value, per)
	value.Mul(value, big.NewRat(sourcePer, 1))
	rate, remainder := ledger.Quantize(value)
	return source, rate, rate.Valid() && remainder.Sign() == 0
}
