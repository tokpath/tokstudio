package modelpricing

import (
	"context"
	"strings"

	"gorm.io/gorm"
)

// DirectoryModel resolves an explicitly chosen provider and exact model ID or
// alias. Proxy lookups resolve only through cached first-party mappings.
func (s *Service) DirectoryModel(ctx context.Context, provider, model string) (DirectoryModel, error) {
	provider = normalizeDirectoryProvider(provider)
	model = strings.TrimSpace(model)
	if !validDirectoryKey(provider, 100) || !validDirectoryKey(model, 300) {
		return DirectoryModel{}, gorm.ErrRecordNotFound
	}
	var rows []directoryResult
	err := s.DB.WithContext(ctx).Raw(`
WITH requested AS (
	SELECT ?::text AS provider, ?::text AS model_id
), candidates AS (
	SELECT r.provider,r.model_id,
		CASE WHEN i.model_id=r.model_id THEN 0 ELSE 1 END AS match_rank
	FROM requested i JOIN model_directory_rows r ON i.provider=r.provider
	WHERE i.model_id=r.model_id OR i.model_id=r.provider||'/'||r.model_id
		OR r.definition->'aliases' @> jsonb_build_array(i.model_id)
	UNION ALL
	SELECT p.reference_provider,p.reference_model,1 AS match_rank
	FROM requested i JOIN model_directory_proxies p ON p.provider=i.provider AND p.model_id=i.model_id
), matches AS (
	SELECT provider,model_id,MIN(match_rank) AS match_rank FROM candidates GROUP BY provider,model_id
)
SELECT r.definition,s.version,s.snapshot_at,m.match_rank
FROM matches m JOIN model_directory_rows r USING (provider,model_id) CROSS JOIN model_directory_settings s
WHERE s.id='platform'
ORDER BY m.match_rank,r.provider,r.model_id
LIMIT 2`, provider, model).Scan(&rows).Error
	if err != nil {
		return DirectoryModel{}, err
	}
	if len(rows) == 0 || len(rows) == 2 && rows[0].MatchRank == rows[1].MatchRank {
		return DirectoryModel{}, gorm.ErrRecordNotFound
	}
	return rows[0].model()
}
