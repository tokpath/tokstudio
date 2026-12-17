package operations

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
	"github.com/tokpath/tokstudio/backend/internal/platform/objectstore"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Export struct {
	Locale       string       `json:"locale,omitempty"`
	RequestScope string       `json:"request_scope,omitempty"`
	ToolID       *string      `json:"-"`
	ReportFilter ReportFilter `json:"filter" gorm:"serializer:json;type:jsonb"`
	ReportScope  string       `json:"-"`
	ID           string       `json:"id"`
	OperatorID   string       `json:"operator_id"`
	RequestedBy  string       `json:"requested_by"`
	Kind         string       `json:"kind"`
	FromAt       time.Time    `json:"from_at"`
	ToAt         time.Time    `json:"to_at"`
	State        string       `json:"state"`
	CreatedAt    time.Time    `json:"created_at"`
	ExpiresAt    time.Time    `json:"expires_at"`
	LeaseUntil   *time.Time   `json:"-"`
	ObjectKey    string       `json:"-"`
	AttemptID    *string      `json:"-"`
	SHA256       string       `json:"sha256,omitempty"`
	RowCount     int          `json:"row_count"`
	ErrorCode    string       `json:"error_code,omitempty"`
}

func (Export) TableName() string { return "operations_exports" }

func (v Export) query() ExportQuery {
	return ExportQuery{Kind: v.Kind, From: v.FromAt, To: v.ToAt, Filter: v.ReportFilter, RequestScope: v.RequestScope, Locale: v.Locale}
}

func (v Export) PlatformRequests() bool {
	return v.Kind == "requests" && (v.RequestScope == "platform" || v.RequestScope == "subject")
}

func (s *Service) RequestExport(ctx context.Context, actor, operator string, q ExportQuery) (Export, error) {
	return s.RequestExportFor(ctx, nil, actor, operator, nil, q)
}
func (s *Service) RequestExportFor(ctx context.Context, tx *gorm.DB, actor, operator string, tool *string, q ExportQuery) (Export, error) {
	var out Export
	if q.Locale == "" {
		q.Locale = "zh"
	}
	e := s.within(ctx, tx, func(t *gorm.DB) error {
		scope, err := s.exportScope(ctx, t, actor, operator, q)
		if err != nil {
			return err
		}
		if c, ok := s.Source.(exportCounter); ok {
			preview, err := c.CountExport(ctx, t, operator, q)
			if err != nil {
				return err
			}
			if preview.OverLimit {
				return ErrTooLarge
			}
			if !preview.CanExport {
				return ErrEmptyExport
			}
		}
		now := time.Now().UTC()
		out = Export{ToolID: tool, ReportScope: scope, ReportFilter: q.Filter, Locale: q.Locale, RequestScope: q.RequestScope,
			ID: uuid.NewString(), OperatorID: operator, RequestedBy: actor, Kind: q.Kind, FromAt: q.From.UTC(), ToAt: q.To.UTC(),
			State: "pending", CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour)}
		return t.Create(&out).Error
	})
	return out, e
}
func (s *Service) ListExports(ctx context.Context, actor, operator string) ([]Export, error) {
	out := []Export{}
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		if e := s.require(ctx, t, actor, operator, "reports.export"); e != nil {
			return e
		}
		if e := t.Where("operator_id=? AND requested_by=? AND tool_id IS NULL", operator, actor).Order("created_at DESC").Limit(100).Find(&out).Error; e != nil {
			return e
		}
		return s.FilterExportHistory(ctx, t, actor, operator, nil, out)
	})
	return out, e
}
func (s *Service) RunExports(ctx context.Context, limit int) ([]Export, error) {
	if s.Source == nil || s.ExportStore == nil {
		return nil, ErrNotReady
	}
	if limit < 1 || limit > 20 {
		limit = 5
	}
	jobs := []Export{}
	e := s.DB.WithContext(ctx).Transaction(func(t *gorm.DB) error {
		var now time.Time
		if err := t.Raw("SELECT clock_timestamp()").Row().Scan(&now); err != nil {
			return err
		}
		if e := t.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Where("expires_at>? AND (state='pending' OR (state='processing' AND lease_until<?))", now, now).Order("created_at").Limit(limit).Find(&jobs).Error; e != nil {
			return e
		}
		for i := range jobs {
			j := &jobs[i]
			id := uuid.NewString()
			j.AttemptID = &id
			if e := t.Model(&Export{}).Where("id=?", j.ID).Updates(map[string]any{"state": "processing", "lease_until": now.Add(time.Minute), "attempt_id": id}).Error; e != nil {
				return e
			}
		}
		return nil
	})
	if e != nil {
		return nil, e
	}
	completed := make([]Export, 0, len(jobs))
	for i := range jobs {
		j := &jobs[i]
		j.State = "ready"
		j.ErrorCode = ""
		var ciphertext string
		e = s.DB.WithContext(ctx).Transaction(func(t *gorm.DB) error {
			if e := s.CheckExportAccess(ctx, t, *j); e != nil {
				return e
			}
			rows, e := s.Source.Export(ctx, t, j.OperatorID, j.query())
			if e != nil {
				return e
			}
			if len(rows) > MaxExportRows {
				return ErrTooLarge
			}
			// The object, task digest and both download paths refer to exactly
			// the same final bytes, including the UTF-8 signature.
			b, e := buildExportCSV(ctx, t, j.OperatorID, j.Kind, rows, func(src string) string {
				return httpx.LocalizedText(j.Locale, src)
			})
			if e != nil {
				return e
			}
			digest := sha256.Sum256(b)
			j.SHA256 = hex.EncodeToString(digest[:])
			j.RowCount = len(rows)
			ciphertext, e = s.seal(b)
			if len(ciphertext) > objectstore.MaxObjectBytes {
				return ErrTooLarge
			}
			return e
		}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
		if e == nil {
			j.ObjectKey = "exports/" + j.ID + "/" + *j.AttemptID
			e = s.ExportStore.Put(ctx, j.ObjectKey, []byte(ciphertext), "application/octet-stream", j.ExpiresAt)
			if errors.Is(e, objectstore.ErrSize) {
				e = ErrTooLarge
			}
		}
		if e != nil {
			j.State = "failed"
			j.ErrorCode = "source_unavailable"
			if errors.Is(e, ErrForbidden) {
				j.ErrorCode = "forbidden"
			}
			if errors.Is(e, ErrTooLarge) {
				j.ErrorCode = "range_too_large"
			}
			j.ObjectKey, j.SHA256, j.RowCount = "", "", 0
		}
		result := s.DB.WithContext(ctx).Model(&Export{}).
			Where("id=? AND state='processing' AND attempt_id=? AND lease_until>clock_timestamp() AND expires_at>clock_timestamp()", j.ID, *j.AttemptID).
			Updates(map[string]any{"state": j.State, "object_key": j.ObjectKey, "sha256": j.SHA256, "row_count": j.RowCount, "error_code": j.ErrorCode, "lease_until": nil, "attempt_id": nil})
		if result.Error != nil {
			return completed, result.Error
		}
		if result.RowsAffected == 0 {
			if j.ObjectKey != "" {
				_ = s.ExportStore.Delete(ctx, j.ObjectKey)
			}
			continue
		}
		completed = append(completed, *j)
	}
	return completed, nil
}
func (s *Service) DownloadExport(ctx context.Context, actor, operator, id string) ([]byte, error) {
	return s.DownloadExportFor(ctx, actor, operator, id, nil)
}
func (s *Service) DownloadExportFor(ctx context.Context, actor, operator, id string, tool *string) ([]byte, error) {
	var out []byte
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		var row Export
		if e := t.First(&row, "id=? AND operator_id=? AND requested_by=? AND tool_id IS NOT DISTINCT FROM ?", id, operator, actor, tool).Error; e != nil {
			return e
		}
		if e := s.CheckExportAccess(ctx, t, row); e != nil {
			return e
		}
		if row.State != "ready" || !time.Now().UTC().Before(row.ExpiresAt) {
			return ErrExpired
		}
		if s.ExportStore == nil {
			return ErrNotReady
		}
		ciphertext, e := s.ExportStore.Get(ctx, row.ObjectKey)
		if e != nil {
			return e
		}
		if e := s.open(string(ciphertext), &out); e != nil {
			return e
		}
		digest := sha256.Sum256(out)
		if row.SHA256 != "" && hex.EncodeToString(digest[:]) != row.SHA256 {
			return ErrNotReady
		}
		return t.Table("operations_export_access").Create(map[string]any{"id": uuid.NewString(), "export_id": id, "actor_id": actor, "at": time.Now().UTC()}).Error
	})
	if e != nil {
		return nil, e
	}
	return out, nil
}
