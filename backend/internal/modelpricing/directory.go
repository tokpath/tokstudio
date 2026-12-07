package modelpricing

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

const ModelsDevSourceURL = "https://models.dev/api.json"

type DirectorySettings struct {
	ID                              string     `json:"id"`
	Version                         string     `json:"version"`
	SnapshotAt                      *time.Time `json:"snapshot_at"`
	LastSuccessAt                   *time.Time `json:"last_success_at"`
	LastAttemptAt                   *time.Time `json:"last_attempt_at"`
	LastError                       string     `json:"last_error"`
	SyncRequested                   bool       `json:"sync_requested"`
	RequestedVersion                int64      `json:"-"`
	SyncIntervalHours               int        `json:"sync_interval_hours"`
	SyncSettingsVersion             uint64     `json:"sync_settings_version"`
	PriceProjectionRequestedVersion int64      `json:"-"`
	PriceProjectionCompletedVersion int64      `json:"-"`
	PriceProjectionAttemptedAt      *time.Time `json:"-"`
}

func (DirectorySettings) TableName() string { return "model_directory_settings" }

// DirectoryModel describes a first-party offering in the cached models.dev directory.
type DirectoryModel struct {
	Provider         string           `json:"provider"`
	ProviderName     string           `json:"provider_name"`
	ID               string           `json:"id"`
	Name             string           `json:"name"`
	CanonicalID      string           `json:"canonical_id,omitempty"`
	Type             string           `json:"type,omitempty"`
	Aliases          []string         `json:"aliases,omitempty"`
	InputModalities  []string         `json:"input_modalities"`
	OutputModalities []string         `json:"output_modalities"`
	Limits           DirectoryLimits  `json:"limits"`
	Pricing          DirectoryPricing `json:"pricing"`
	Status           string           `json:"status,omitempty"`
	LastUpdated      string           `json:"last_updated,omitempty"`
	Source           string           `json:"source"`
	SourceURL        string           `json:"source_url"`
	Version          string           `json:"version"`
	SyncedAt         time.Time        `json:"synced_at"`
}

type DirectoryLimits struct {
	Context int64 `json:"context"`
	Input   int64 `json:"input"`
	Output  int64 `json:"output"`
}

// DirectoryPricing preserves published USD rates per million tokens. Missing
// dimensions are absent, while values explicitly published as zero are kept.
type DirectoryPricing struct {
	Currency string                    `json:"currency"`
	Base     map[string]ledger.Decimal `json:"base,omitempty"`
	Tiers    []DirectoryPriceTier      `json:"tiers,omitempty"`
}

type DirectoryPriceTier struct {
	AboveInputTokens int64                     `json:"above_input_tokens"`
	Rates            map[string]ledger.Decimal `json:"rates"`
}

type directoryProxy struct {
	Provider          string `json:"provider"`
	ModelID           string `json:"model_id"`
	ReferenceProvider string `json:"reference_provider"`
	ReferenceModel    string `json:"reference_model"`
}

func (s *Service) DirectorySettings(ctx context.Context) (DirectorySettings, error) {
	var settings DirectorySettings
	err := s.DB.WithContext(ctx).Take(&settings, "id='platform'").Error
	return settings, err
}

func (s *Service) RequestDirectorySync(ctx context.Context) error {
	return s.DB.WithContext(ctx).Model(&DirectorySettings{}).Where("id='platform'").
		UpdateColumn("requested_version", gorm.Expr("requested_version + 1")).Error
}

func (s *Service) NextDirectorySyncAt(ctx context.Context) (time.Time, error) {
	settings, err := s.DirectorySettings(ctx)
	return settings.nextSyncAt(), err
}

func (s DirectorySettings) nextSyncAt() time.Time {
	return nextModelReferenceSync(s.SyncRequested, s.LastSuccessAt, s.LastAttemptAt, s.LastError, s.SyncIntervalHours)
}

func (s *Service) RunDirectorySync(ctx context.Context) error {
	var syncErr error
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var locked bool
		if err := tx.Raw("SELECT pg_try_advisory_xact_lock(hashtextextended(current_schema() || ':model-directory-sync',0))").Scan(&locked).Error; err != nil || !locked {
			return err
		}
		scoped := *s
		scoped.DB = tx
		settings, err := scoped.DirectorySettings(ctx)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if now.Before(settings.nextSyncAt()) {
			return nil
		}
		updates := map[string]any{"last_attempt_at": now, "completed_version": settings.RequestedVersion}
		source := ModelsDevSourceURL
		if s.AllowTestLoopback && s.TestDirectorySourceURL != "" {
			source = s.TestDirectorySourceURL
		}
		models, proxies, version, err := scoped.fetchDirectory(ctx, source)
		if err != nil {
			syncErr = err
			updates["last_error"] = "目录同步失败，系统将自动重试。上次成功同步的数据继续可用。"
		} else {
			acceptedAt := time.Now().UTC()
			if version != settings.Version {
				if err = saveDirectory(tx, models, proxies); err != nil {
					return err
				}
				updates["version"], updates["snapshot_at"] = version, acceptedAt
			}
			updates["last_success_at"], updates["last_error"] = acceptedAt, ""
			updates["price_projection_requested_version"] = gorm.Expr("price_projection_requested_version + 1")
		}
		return tx.Model(&DirectorySettings{}).Where("id='platform'").Updates(updates).Error
	})
	return errors.Join(err, syncErr)
}

func (s *Service) fetchDirectory(ctx context.Context, source string) (models, proxies []byte, version string, err error) {
	payload, err := s.fetch(ctx, source, false)
	if err != nil {
		return nil, nil, "", err
	}
	modelRows, proxyRows, err := parseDirectory(payload)
	if err != nil {
		return nil, nil, "", err
	}
	models, err = json.Marshal(modelRows)
	if err != nil {
		return nil, nil, "", err
	}
	proxies, err = json.Marshal(proxyRows)
	if err != nil {
		return nil, nil, "", err
	}
	digest := sha256.New()
	digest.Write(models)
	digest.Write(proxies)
	return models, proxies, hex.EncodeToString(digest.Sum(nil)), nil
}

func saveDirectory(tx *gorm.DB, models, proxies []byte) error {
	err := tx.Exec(`
WITH incoming AS (
	SELECT definition->>'provider' AS provider, definition->>'id' AS model_id, definition,
		lower(concat_ws(' ', definition->>'provider_name', definition->>'name', definition->>'id',
			definition->>'canonical_id', definition->>'aliases')) AS search_text
	FROM jsonb_array_elements(?::jsonb) AS rows(definition)
), removed AS (
	DELETE FROM model_directory_rows r
	WHERE NOT EXISTS (SELECT 1 FROM incoming i WHERE (i.provider,i.model_id)=(r.provider,r.model_id))
)
INSERT INTO model_directory_rows (provider,model_id,definition,search_text)
SELECT i.provider,i.model_id,i.definition,i.search_text
FROM incoming i LEFT JOIN model_directory_rows r USING (provider,model_id)
WHERE (r.definition,r.search_text) IS DISTINCT FROM (i.definition,i.search_text)
ON CONFLICT (provider,model_id) DO UPDATE SET definition=excluded.definition,search_text=excluded.search_text`, string(models)).Error
	if err != nil {
		return err
	}
	return tx.Exec(`
WITH incoming AS (
	SELECT provider,model_id,reference_provider,reference_model
	FROM jsonb_to_recordset(?::jsonb) AS rows(provider text,model_id text,reference_provider text,reference_model text)
), removed AS (
	DELETE FROM model_directory_proxies p
	WHERE NOT EXISTS (SELECT 1 FROM incoming i WHERE (i.provider,i.model_id)=(p.provider,p.model_id))
)
INSERT INTO model_directory_proxies (provider,model_id,reference_provider,reference_model)
SELECT i.provider,i.model_id,i.reference_provider,i.reference_model
FROM incoming i LEFT JOIN model_directory_proxies p USING (provider,model_id)
WHERE (p.reference_provider,p.reference_model) IS DISTINCT FROM (i.reference_provider,i.reference_model)
ON CONFLICT (provider,model_id) DO UPDATE SET reference_provider=excluded.reference_provider,reference_model=excluded.reference_model`, string(proxies)).Error
}

type directoryResult struct {
	Definition json.RawMessage
	Version    string
	SnapshotAt time.Time
	MatchRank  int
}

func (r directoryResult) model() (DirectoryModel, error) {
	var model DirectoryModel
	if err := json.Unmarshal(r.Definition, &model); err != nil {
		return model, err
	}
	model.Version, model.SyncedAt = r.Version, r.SnapshotAt
	return model, nil
}

func (s *Service) SearchDirectory(ctx context.Context, search, provider string) ([]DirectoryModel, error) {
	search = strings.ToLower(strings.TrimSpace(search))
	provider = normalizeDirectoryProvider(provider)
	if len(search) > 200 || strings.ContainsRune(search, 0) || (provider != "" && !validDirectoryKey(provider, 100)) {
		return nil, ErrInput
	}
	query := `
WITH matched_aliases AS (
	SELECT p.reference_provider, p.reference_model, bool_or(lower(p.model_id)=?) AS exact
	FROM model_directory_proxies p
	WHERE (?<>'' OR ?<>'') AND (?='' OR p.provider=? OR p.reference_provider=?)
	 AND strpos(lower(p.provider||'/'||p.model_id),?)>0
	GROUP BY p.reference_provider, p.reference_model
)
SELECT r.definition,s.version,s.snapshot_at
FROM model_directory_rows r CROSS JOIN model_directory_settings s
LEFT JOIN matched_aliases a ON (a.reference_provider,a.reference_model)=(r.provider,r.model_id)
WHERE s.id='platform'
 AND (?='' OR r.provider=? OR (? AND a.reference_provider IS NOT NULL))
 AND (?='' OR strpos(r.search_text,?)>0 OR a.reference_provider IS NOT NULL)
 ORDER BY (lower(r.model_id)=? OR lower(r.provider||'/'||r.model_id)=? OR coalesce(a.exact,false)) DESC,
	 (r.definition->>'status' IS NOT DISTINCT FROM 'deprecated'),r.provider,r.model_id LIMIT 30`
	var rows []directoryResult
	err := s.DB.WithContext(ctx).Raw(query, search, search, provider, provider, provider, provider, search,
		provider, provider, directoryProviderLabs[provider] == "", search, search, search, search).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	models := make([]DirectoryModel, 0, len(rows))
	for _, row := range rows {
		model, err := row.model()
		if err != nil {
			return nil, err
		}
		models = append(models, model)
	}
	return models, nil
}
