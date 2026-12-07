package modelpricing

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"gorm.io/gorm"
)

var ErrDirectoryMatchAmbiguous = errors.New("multiple official model references match")

// These are API hosts with a known pricing section in models.dev. Regional
// hosts stay scoped to their own published offers.
var directoryAPIHosts = map[string]string{
	"api.ai21.com":                      "ai21",
	"api.anthropic.com":                 "anthropic",
	"api.cohere.com":                    "cohere",
	"api.deepseek.com":                  "deepseek",
	"api.elevenlabs.io":                 "elevenlabs",
	"api.meta.ai":                       "meta",
	"api.minimax.cn":                    "minimax-cn",
	"api.minimax.io":                    "minimax",
	"api.mistral.ai":                    "mistral",
	"api.moonshot.ai":                   "moonshotai",
	"api.moonshot.cn":                   "moonshotai-cn",
	"api.openai.com":                    "openai",
	"api.perplexity.ai":                 "perplexity",
	"api.stepfun.com":                   "stepfun",
	"api.x.ai":                          "xai",
	"api.xiaomimimo.com":                "xiaomi",
	"api.z.ai":                          "zai",
	"dashscope-intl.aliyuncs.com":       "alibaba",
	"dashscope.aliyuncs.com":            "alibaba-cn",
	"eu.openrouter.ai":                  "openrouter",
	"generativelanguage.googleapis.com": "google",
	"open.bigmodel.cn":                  "zhipuai",
	"openrouter.ai":                     "openrouter",
}

// DirectoryProviderForURL identifies exact HTTPS API hosts. A custom endpoint
// cannot inherit its protocol adapter's model provider or pricing.
func DirectoryProviderForURL(baseURL string) string {
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" && u.Port() != "443" {
		return ""
	}
	return directoryAPIHosts[strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))]
}

// DirectoryModel resolves an explicitly chosen provider and exact model ID or
// alias. Proxy lookups resolve only through cached first-party mappings.
func (s *Service) DirectoryModel(ctx context.Context, provider, model string) (DirectoryModel, error) {
	provider = normalizeDirectoryProvider(provider)
	if !validDirectoryKey(provider, 100) {
		return DirectoryModel{}, gorm.ErrRecordNotFound
	}
	ref, err := s.matchDirectoryModels(ctx, provider, []string{model})
	if errors.Is(err, ErrDirectoryMatchAmbiguous) {
		return DirectoryModel{}, gorm.ErrRecordNotFound
	}
	return ref, err
}

// MatchDirectoryModel uses known API hosts and exact directory identifiers.
// When a custom connection returns an upstream model ID, a unique first-party
// ID, canonical ID, or confirmed alias can establish its reference.
func (s *Service) MatchDirectoryModel(ctx context.Context, baseURL string, modelIDs ...string) (DirectoryModel, error) {
	return s.matchDirectoryModels(ctx, DirectoryProviderForURL(baseURL), modelIDs)
}

func (s *Service) matchDirectoryModels(ctx context.Context, provider string, modelIDs []string) (DirectoryModel, error) {
	ids := make([]string, 0, len(modelIDs))
	for _, id := range modelIDs {
		id = strings.TrimSpace(id)
		if validDirectoryKey(id, 300) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return DirectoryModel{}, gorm.ErrRecordNotFound
	}
	keys, err := json.Marshal(ids)
	if err != nil {
		return DirectoryModel{}, err
	}
	var rows []directoryResult
	err = s.DB.WithContext(ctx).Raw(`
WITH identifiers AS (
	SELECT DISTINCT model_id FROM jsonb_array_elements_text(?::jsonb) AS ids(model_id)
), candidates AS (
	SELECT r.provider,r.model_id,
		CASE WHEN i.model_id=r.model_id OR (?='' AND i.model_id=r.provider||'/'||r.model_id) THEN 0 ELSE 1 END AS match_rank
	FROM identifiers i JOIN model_directory_rows r
		ON i.model_id=r.model_id OR i.model_id=r.provider||'/'||r.model_id
			OR r.definition->'aliases' @> jsonb_build_array(i.model_id)
	WHERE (?='' OR r.provider=?)
	UNION ALL
	SELECT p.reference_provider,p.reference_model,1 AS match_rank
	FROM identifiers i JOIN model_directory_proxies p ON
		(p.provider=? AND p.model_id=i.model_id) OR
		(?='' AND (p.provider||'/'||p.model_id=i.model_id OR (strpos(i.model_id,'/')>0 AND p.model_id=i.model_id)))
), matches AS (
	SELECT provider,model_id,MIN(match_rank) AS match_rank FROM candidates GROUP BY provider,model_id
)
SELECT r.definition,s.version,s.snapshot_at,m.match_rank
FROM matches m JOIN model_directory_rows r USING (provider,model_id) CROSS JOIN model_directory_settings s
WHERE s.id='platform'
ORDER BY m.match_rank,r.provider,r.model_id
LIMIT 2`, string(keys), provider, provider, provider, provider, provider).Scan(&rows).Error
	if err != nil {
		return DirectoryModel{}, err
	}
	if len(rows) == 0 {
		return DirectoryModel{}, gorm.ErrRecordNotFound
	}
	if len(rows) == 2 && rows[0].MatchRank == rows[1].MatchRank {
		return DirectoryModel{}, ErrDirectoryMatchAmbiguous
	}
	return rows[0].model()
}
