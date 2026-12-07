package modelpricing

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
)

// Provider keys map to their own labs. Regional APIs can have distinct
// prices, so their offerings keep the original provider key.
var directoryProviderLabs = map[string]string{
	"ai21":          "ai21",
	"alibaba":       "alibaba",
	"alibaba-cn":    "alibaba",
	"anthropic":     "anthropic",
	"cohere":        "cohere",
	"deepseek":      "deepseek",
	"elevenlabs":    "elevenlabs",
	"google":        "google",
	"meta":          "meta",
	"minimax":       "minimax",
	"minimax-cn":    "minimax",
	"mistral":       "mistral",
	"moonshotai":    "moonshotai",
	"moonshotai-cn": "moonshotai",
	"openai":        "openai",
	"perplexity":    "perplexity",
	"stepfun":       "stepfun",
	"xai":           "xai",
	"xiaomi":        "xiaomi",
	"zai":           "zhipuai",
	"zhipuai":       "zhipuai",
}

func normalizeDirectoryProvider(provider string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	switch provider {
	case "gemini", "google-gemini":
		return "google"
	case "x-ai":
		return "xai"
	case "moonshot", "kimi":
		return "moonshotai"
	case "qwen", "dashscope":
		return "alibaba"
	}
	return provider
}

type modelsDevProvider struct {
	Name   string                     `json:"name"`
	Models map[string]json.RawMessage `json:"models"`
}

type modelsDevModel struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	CanonicalID string   `json:"canonical_model_id"`
	Type        string   `json:"type"`
	Aliases     []string `json:"aliases"`
	Modalities  struct {
		Input  []string `json:"input"`
		Output []string `json:"output"`
	} `json:"modalities"`
	Limits      DirectoryLimits `json:"limit"`
	Cost        json.RawMessage `json:"cost"`
	Status      string          `json:"status"`
	LastUpdated string          `json:"last_updated"`
	ReleaseDate string          `json:"release_date"`
}

func parseDirectory(payload []byte) ([]DirectoryModel, []directoryProxy, error) {
	var feed map[string]json.RawMessage
	if err := json.Unmarshal(payload, &feed); err != nil {
		return nil, nil, err
	}
	if len(feed) == 0 || len(feed) > 2_000 {
		return nil, nil, ErrInput
	}
	models := []DirectoryModel{}
	for provider, lab := range directoryProviderLabs {
		raw, exists := feed[provider]
		if !exists {
			continue
		}
		var offering modelsDevProvider
		if err := json.Unmarshal(raw, &offering); err != nil || len(offering.Models) == 0 {
			return nil, nil, fmt.Errorf("%w: models.dev provider %s", ErrInput, provider)
		}
		for id, definition := range offering.Models {
			model, firstParty, err := parseDirectoryModel(provider, lab, offering.Name, id, definition)
			if err != nil {
				return nil, nil, fmt.Errorf("models.dev model %q: %w", provider+"/"+id, err)
			}
			if firstParty {
				models = append(models, model)
			}
		}
	}
	if len(models) == 0 || len(models) > 5_000 {
		return nil, nil, ErrInput
	}
	slices.SortFunc(models, func(a, b DirectoryModel) int {
		if a.Provider != b.Provider {
			return strings.Compare(a.Provider, b.Provider)
		}
		return strings.Compare(a.ID, b.ID)
	})
	proxies, err := parseDirectoryProxies(feed, models)
	return models, proxies, err
}

func parseDirectoryModel(provider, lab, providerName, id string, raw json.RawMessage) (DirectoryModel, bool, error) {
	var in modelsDevModel
	if err := json.Unmarshal(raw, &in); err != nil {
		return DirectoryModel{}, false, err
	}
	if bytes.Equal(raw, []byte("null")) || !validDirectoryKey(id, 300) ||
		in.Limits.Context < 0 || in.Limits.Input < 0 || in.Limits.Output < 0 {
		return DirectoryModel{}, false, ErrInput
	}
	canonicalLab, canonicalModel, qualified := strings.Cut(in.CanonicalID, "/")
	if in.CanonicalID != "" {
		if !qualified || !validDirectoryKey(canonicalLab, 100) || !validDirectoryKey(canonicalModel, 300) {
			return DirectoryModel{}, false, ErrInput
		}
		if canonicalLab != lab {
			return DirectoryModel{}, false, nil
		}
	}
	pricing, err := parseDirectoryPricing(in.Cost)
	if err != nil {
		return DirectoryModel{}, false, err
	}
	model := DirectoryModel{
		Provider: provider, ProviderName: directoryText(providerName, provider), ID: id, Name: directoryText(in.Name, id),
		CanonicalID: in.CanonicalID, Type: directoryText(in.Type, ""),
		InputModalities: directoryModalities(in.Modalities.Input), OutputModalities: directoryModalities(in.Modalities.Output),
		Limits: in.Limits, Pricing: pricing, Status: directoryText(in.Status, ""), LastUpdated: directoryText(in.LastUpdated, in.ReleaseDate),
		Source: "models.dev", SourceURL: ModelsDevSourceURL,
	}
	aliases := append(in.Aliases, in.ID, provider+"/"+id, in.CanonicalID, canonicalModel)
	if provider == "google" {
		aliases = append(aliases, "models/"+id, "gemini/"+id)
	}
	for _, alias := range aliases {
		if alias != id && validDirectoryKey(alias, 300) {
			model.Aliases = append(model.Aliases, alias)
		}
	}
	slices.Sort(model.Aliases)
	model.Aliases = slices.Compact(model.Aliases)
	if len(model.Aliases) > 32 {
		return DirectoryModel{}, false, ErrInput
	}
	return model, true, nil
}

func validDirectoryKey(value string, maxLength int) bool {
	return value != "" && len(value) <= maxLength && value == strings.TrimSpace(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func directoryText(value, fallback string) string {
	value = strings.TrimSpace(value)
	if validDirectoryKey(value, 300) {
		return value
	}
	if validDirectoryKey(fallback, 300) {
		return fallback
	}
	return ""
}

func directoryModalities(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if validDirectoryKey(value, 64) {
			out = append(out, value)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func parseDirectoryPricing(raw json.RawMessage) (DirectoryPricing, error) {
	out := DirectoryPricing{Currency: "USD"}
	if len(raw) == 0 {
		return out, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return out, err
	}
	var err error
	out.Base, err = directoryRates(fields)
	if err != nil {
		return out, err
	}
	var tiers []map[string]json.RawMessage
	if value := fields["tiers"]; value != nil {
		if err := json.Unmarshal(value, &tiers); err != nil || len(tiers) > 32 {
			return out, ErrInput
		}
	}
	for _, tier := range tiers {
		var when struct {
			Type string `json:"type"`
			Size *int64 `json:"size"`
		}
		if err := json.Unmarshal(tier["tier"], &when); err != nil || when.Size == nil || *when.Size < 0 {
			return out, ErrInput
		}
		if when.Type != "" && when.Type != "context" {
			continue
		}
		rates, err := directoryRates(tier)
		if err != nil || len(rates) == 0 {
			return out, ErrInput
		}
		out.Tiers = append(out.Tiers, DirectoryPriceTier{AboveInputTokens: *when.Size, Rates: rates})
	}
	slices.SortFunc(out.Tiers, func(a, b DirectoryPriceTier) int {
		if a.AboveInputTokens < b.AboveInputTokens {
			return -1
		}
		if a.AboveInputTokens > b.AboveInputTokens {
			return 1
		}
		return 0
	})
	for i := 1; i < len(out.Tiers); i++ {
		if out.Tiers[i-1].AboveInputTokens == out.Tiers[i].AboveInputTokens {
			return out, ErrInput
		}
	}
	// The deprecated field can duplicate the first explicit tier at a
	// different threshold in the current feed.
	if len(out.Tiers) == 0 && fields["context_over_200k"] != nil {
		var legacy map[string]json.RawMessage
		if err := json.Unmarshal(fields["context_over_200k"], &legacy); err != nil {
			return out, err
		}
		rates, err := directoryRates(legacy)
		if err != nil {
			return out, err
		}
		if len(rates) > 0 {
			out.Tiers = []DirectoryPriceTier{{AboveInputTokens: 200_000, Rates: rates}}
		}
	}
	return out, nil
}

func directoryRates(fields map[string]json.RawMessage) (map[string]ledger.Decimal, error) {
	rates := make(map[string]ledger.Decimal)
	for _, key := range []string{"input", "output", "reasoning", "cache_read", "cache_write", "input_audio", "output_audio"} {
		raw := fields[key]
		if raw == nil || bytes.Equal(raw, []byte("null")) {
			continue
		}
		text := string(raw)
		if len(text) > 64 {
			return nil, ErrInput
		}
		if i := strings.IndexAny(text, "eE"); i >= 0 {
			exponent, err := strconv.Atoi(text[i+1:])
			if err != nil || exponent < -64 || exponent > 64 {
				return nil, ErrInput
			}
		}
		value, ok := new(big.Rat).SetString(text)
		if !ok || value.Sign() < 0 {
			return nil, ErrInput
		}
		amount, remainder := ledger.Quantize(value)
		if !amount.Valid() || remainder.Sign() != 0 {
			return nil, ErrInput
		}
		rates[key] = amount
	}
	return rates, nil
}

func parseDirectoryProxies(feed map[string]json.RawMessage, models []DirectoryModel) ([]directoryProxy, error) {
	canonical := canonicalDirectoryModels(models)
	proxies := []directoryProxy{}
	for provider, raw := range feed {
		if !validDirectoryKey(provider, 100) {
			continue
		}
		var offering modelsDevProvider
		if json.Unmarshal(raw, &offering) != nil {
			continue
		}
		for id, definition := range offering.Models {
			var proxy struct {
				CanonicalID string `json:"canonical_model_id"`
			}
			if !validDirectoryKey(id, 300) || json.Unmarshal(definition, &proxy) != nil {
				continue
			}
			ref, found := canonical[proxy.CanonicalID]
			if found && directoryProviderLabs[provider] != directoryProviderLabs[ref.Provider] {
				proxies = append(proxies, directoryProxy{Provider: provider, ModelID: id, ReferenceProvider: ref.Provider, ReferenceModel: ref.ID})
			}
		}
	}
	if len(proxies) > 25_000 {
		return nil, ErrInput
	}
	slices.SortFunc(proxies, func(a, b directoryProxy) int {
		if a.Provider != b.Provider {
			return strings.Compare(a.Provider, b.Provider)
		}
		return strings.Compare(a.ModelID, b.ModelID)
	})
	return proxies, nil
}

func canonicalDirectoryModels(models []DirectoryModel) map[string]DirectoryModel {
	candidates := make(map[string][]DirectoryModel)
	for _, model := range models {
		canonicalID := model.CanonicalID
		if canonicalID == "" {
			canonicalID = directoryProviderLabs[model.Provider] + "/" + model.ID
		}
		candidates[canonicalID] = append(candidates[canonicalID], model)
	}
	resolved := make(map[string]DirectoryModel)
	for id, rows := range candidates {
		if len(rows) == 1 {
			resolved[id] = rows[0]
			continue
		}
		lab, modelID, _ := strings.Cut(id, "/")
		var primary []DirectoryModel
		for _, row := range rows {
			if row.Provider == lab {
				primary = append(primary, row)
			}
		}
		if len(primary) == 1 {
			resolved[id] = primary[0]
			continue
		}
		for _, row := range primary {
			if row.ID == modelID {
				resolved[id] = row
			}
		}
	}
	return resolved
}
