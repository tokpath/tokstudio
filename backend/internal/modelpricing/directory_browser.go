package modelpricing

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

type DirectoryCompany struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	ModelCount int    `json:"model_count"`
}

// BrowseDirectory returns the company counts and selected first-party offers
// from the same local snapshot.
func (s *Service) BrowseDirectory(ctx context.Context, search string, companies []string) ([]DirectoryCompany, []DirectoryModel, error) {
	search = strings.ToLower(strings.TrimSpace(search))
	if len(search) > 200 || strings.ContainsRune(search, 0) || len(companies) > 50 {
		return nil, nil, ErrInput
	}
	providers := make([]string, 0, len(companies))
	for _, company := range companies {
		id := normalizeDirectoryProvider(company)
		if !validDirectoryKey(id, 100) {
			return nil, nil, ErrInput
		}
		providers = append(providers, id)
	}
	filter, err := json.Marshal(providers)
	if err != nil {
		return nil, nil, err
	}
	var result struct {
		Companies  json.RawMessage
		Items      json.RawMessage
		Version    string
		SnapshotAt time.Time
	}
	err = s.DB.WithContext(ctx).Raw(`
WITH companies AS (
	SELECT provider AS id,MIN(definition->>'provider_name') AS name,COUNT(*) AS model_count
	FROM model_directory_rows GROUP BY provider
), selected_companies AS (
	SELECT jsonb_array_elements_text(?::jsonb) AS provider
), matching_aliases AS (
	SELECT DISTINCT reference_provider AS provider,reference_model AS model_id
	FROM model_directory_proxies WHERE ?<>'' AND strpos(lower(provider||'/'||model_id),?)>0
), offers AS (
	SELECT r.provider,r.model_id,r.definition
	FROM model_directory_rows r LEFT JOIN matching_aliases a USING (provider,model_id)
	WHERE (NOT EXISTS (SELECT 1 FROM selected_companies) OR r.provider IN (SELECT provider FROM selected_companies))
	  AND (?='' OR strpos(r.search_text,?)>0 OR a.provider IS NOT NULL)
)
SELECT s.version,s.snapshot_at,
	COALESCE((SELECT jsonb_agg(to_jsonb(c) ORDER BY lower(c.name),c.id) FROM companies c),'[]') AS companies,
	COALESCE((SELECT jsonb_agg(o.definition ORDER BY lower(o.definition->>'provider_name'),o.provider,
		lower(o.definition->>'name'),o.model_id) FROM offers o),'[]') AS items
FROM model_directory_settings s WHERE s.id='platform'`, string(filter), search, search, search, search).Scan(&result).Error
	if err != nil {
		return nil, nil, err
	}
	var companyRows []DirectoryCompany
	var offers []DirectoryModel
	if err := json.Unmarshal(result.Companies, &companyRows); err != nil {
		return nil, nil, err
	}
	if err := json.Unmarshal(result.Items, &offers); err != nil {
		return nil, nil, err
	}
	for i := range offers {
		offers[i].Version, offers[i].SyncedAt = result.Version, result.SnapshotAt
	}
	return companyRows, offers, nil
}
