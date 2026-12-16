package portal

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm/clause"
)

func (o *operationCall) sources() (gin.H, error) {
	p := o.p
	if strings.HasPrefix(o.spec.Method, "directory.") {
		return o.directory()
	}
	s := *o.a.ModelPricing
	s.DB = o.tx
	source := p.str("source")
	if source != "" {
		table := "model_pricing_settings"
		if source == "models.dev" {
			table = "model_directory_settings"
		}
		var row struct {
			SyncRequested       bool
			SyncSettingsVersion int64
			SyncIntervalHours   int
		}
		if e := o.tx.Table(table).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&row, "id='platform'").Error; e != nil {
			return nil, e
		}
		o.target = source
		if o.spec.Method == "source.sync" {
			if row.SyncRequested {
				return gin.H{"source": source, "status": "unchanged", "sync_requested": true}, nil
			}
			fn := s.RequestSync
			if source == "models.dev" {
				fn = s.RequestDirectorySync
			}
			return gin.H{"source": source, "status": "queued"}, fn(o.ctx)
		}
		if e := checkOpVersion(p, row.SyncSettingsVersion); e != nil {
			return nil, e
		}
		hours := int(p.num("interval_hours"))
		if hours == row.SyncIntervalHours {
			return gin.H{"source": source, "status": "unchanged", "version": row.SyncSettingsVersion}, nil
		}
		fn := s.SetSyncInterval
		if source == "models.dev" {
			fn = s.SetDirectorySyncInterval
		}
		if e := fn(o.ctx, hours, uint64(row.SyncSettingsVersion)); e != nil {
			return nil, e
		}
	}
	b, e := s.Settings(o.ctx)
	if e != nil {
		return nil, e
	}
	d, e := s.DirectorySettings(o.ctx)
	if e != nil {
		return nil, e
	}
	item := func(name string, config any, version string, next time.Time, requested bool, last *time.Time, note string) gin.H {
		out := opObject(config)
		out["id"], out["source"], out["data_version"] = name, name, version
		out["status"] = modelReferenceStatus(requested, last, note)
		out["next_sync_at"] = nil
		if !next.IsZero() {
			out["next_sync_at"] = next
		}
		out["version"] = out["sync_settings_version"]
		return out
	}
	items := []gin.H{
		item("bifrost", b, b.SheetVersion, b.NextSyncAt(), b.SyncRequested, b.LastSuccessAt, b.LastError),
		item("models.dev", d, d.Version, d.NextSyncAt(), d.SyncRequested, d.LastSuccessAt, d.LastError),
	}
	if source != "" {
		for _, v := range items {
			if v["source"] == source {
				return gin.H{"source": source, "version": v["version"], "next_sync_at": v["next_sync_at"], "interval_hours": p.num("interval_hours")}, nil
			}
		}
	}
	return opSlice(o, items, func(item gin.H) string { return item["source"].(string) })
}

func (o *operationCall) directory() (gin.H, error) {
	p := o.p
	if p.str("source") == "bifrost" {
		return o.bifrostDirectory()
	}
	providers := []string{}
	if p.has("provider") {
		providers = append(providers, p.str("provider"))
	}
	_, rows, e := o.a.ModelPricing.BrowseDirectory(o.ctx, p.str("query"), providers)
	if e != nil {
		return nil, e
	}
	items := []supplierModelDirectoryItem{}
	for _, r := range rows {
		v := supplierDirectoryItem(r)
		if p.has("id") {
			if v.ID == p.str("id") && v.Provider == p.str("provider") {
				out := opObject(v)
				out["verified"] = false
				out["price_unit"] = "USD_per_million_tokens"
				return out, nil
			}
			continue
		}
		if p.has("adapter") && p.str("adapter") != v.Adapter || p.has("capability") && !slices.Contains(v.Operations, modelruntime.Operation(p.str("capability"))) {
			continue
		}
		items = append(items, v)
	}
	if p.has("id") {
		return nil, organization.ErrNotFound
	}
	out, e := opSlice(o, items, func(v supplierModelDirectoryItem) string { return string(opJSON([]string{v.Provider, v.ID})) })
	if e == nil {
		out["verified"] = false
		out["source"] = "models.dev"
	}
	return out, e
}

func (o *operationCall) bifrostDirectory() (gin.H, error) {
	p := o.p
	q := o.tx.Model(&modelpricing.Row{})
	if p.has("provider") {
		q = q.Where("provider=?", p.str("provider"))
	}
	if p.has("id") {
		q = q.Where("id=?", p.str("id"))
	}
	if p.has("query") {
		q = q.Where("strpos(lower(provider||'/'||model),lower(?))>0", p.str("query"))
	}
	if p.has("adapter") {
		q = q.Where("provider=?", p.str("adapter"))
	}
	if p.has("capability") {
		modes := map[string][]string{"image": {"image_generation", "image"}, "image_edit": {"image_edit"}, "speech": {"audio_speech", "speech"}, "transcription": {"audio_transcription", "transcription"}, "embedding": {"embedding"}, "video": {"video_generation", "video"}, "chat": {"chat"}, "responses": {"responses", "chat"}}
		q = q.Where("mode IN ?", modes[p.str("capability")])
	}
	var rows []modelpricing.Row
	if e := q.Where("id>?", o.position.ID).Order("id").Limit(o.limit + 1).Find(&rows).Error; e != nil {
		return nil, e
	}
	settings, e := o.a.ModelPricing.Settings(o.ctx)
	if e != nil {
		return nil, e
	}
	var next string
	if len(rows) > o.limit {
		rows = rows[:o.limit]
		next = rows[o.limit-1].ID
	}
	items := []gin.H{}
	for _, r := range rows {
		v := opObject(r)
		v["source"], v["version"], v["verified"] = "bifrost", settings.SheetVersion, false
		v["pricing"] = json.RawMessage(r.Definition)
		v["currency"] = "USD"
		if p.has("id") {
			return v, nil
		}
		items = append(items, v)
	}
	if p.has("id") {
		return nil, organization.ErrNotFound
	}
	return o.page(items, next, time.Time{}), nil
}
