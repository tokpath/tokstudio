package portal

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/platform/objectstore"
	"gorm.io/gorm"
)

const modelDiagnosticRetention = 7 * 24 * time.Hour

type modelDiagnostic struct {
	ID             string    `json:"capture_id"`
	HTTPRequestID  string    `json:"http_request_id,omitempty" gorm:"column:http_request_id"`
	UsageRequestID string    `json:"model_request_id,omitempty"`
	BatchID        string    `json:"batch_id,omitempty"`
	CustomerID     string    `json:"customer_id,omitempty"`
	KeyID          string    `json:"key_id,omitempty"`
	CFRay          string    `json:"cf_ray,omitempty" gorm:"column:cf_ray"`
	Turn           int       `json:"turn,omitempty"`
	Route          string    `json:"route"`
	Method         string    `json:"method"`
	ContentType    string    `json:"content_type,omitempty"`
	Phase          string    `json:"phase,omitempty"`
	Status         int       `json:"status,omitempty"`
	PayloadState   string    `json:"payload_state"`
	CreatedAt      time.Time `json:"created_at"`
}

func diagnosticObjectKey(id string) string { return "model-diagnostics/" + id + ".json.gz" }

func (a *Application) storeModelDiagnostic(ctx context.Context, rec modelDiagnostic, snapshot []byte) error {
	return writeModelDiagnostic(ctx, a.DB, a.ObjectStore, rec, snapshot)
}

func writeModelDiagnostic(ctx context.Context, db *gorm.DB, blobs objectstore.BlobStore, rec modelDiagnostic, snapshot []byte) error {
	if _, err := uuid.Parse(rec.ID); err != nil || rec.CreatedAt.IsZero() {
		return errors.New("invalid diagnostic identity")
	}
	expires := rec.CreatedAt.Add(modelDiagnosticRetention)
	if !expires.After(time.Now()) {
		return nil
	}
	state := "metadata_only"
	var blobErr error
	if len(snapshot) > 0 {
		var compressed bytes.Buffer
		writer, _ := gzip.NewWriterLevel(&compressed, gzip.BestSpeed)
		_, blobErr = writer.Write(snapshot)
		if closeErr := writer.Close(); blobErr == nil {
			blobErr = closeErr
		}
		if blobErr == nil {
			blobErr = blobs.Put(ctx, diagnosticObjectKey(rec.ID), compressed.Bytes(), "application/gzip", expires)
		}
		state = "stored"
		if blobErr != nil {
			state = "write_failed"
		}
	}
	// A request may be captured before admission. Its later status and billing
	// IDs enrich that same row without rewriting the body or extending its life.
	err := db.WithContext(ctx).Exec(`INSERT INTO portal_model_request_diagnostics AS d
 (id,http_request_id,usage_request_id,batch_id,customer_id,key_id,cf_ray,turn,route,method,content_type,phase,status,payload_state,created_at)
 VALUES (?,?,NULLIF(?,'')::uuid,NULLIF(?,'')::uuid,NULLIF(?,'')::uuid,NULLIF(?,'')::uuid,?,?,?,?,?,?,?,?,?)
 ON CONFLICT (id) DO UPDATE SET usage_request_id=COALESCE(EXCLUDED.usage_request_id,d.usage_request_id),
 batch_id=COALESCE(EXCLUDED.batch_id,d.batch_id),customer_id=COALESCE(EXCLUDED.customer_id,d.customer_id),
 key_id=COALESCE(EXCLUDED.key_id,d.key_id),phase=COALESCE(NULLIF(EXCLUDED.phase,''),d.phase),
 status=COALESCE(NULLIF(EXCLUDED.status,0),d.status),
 payload_state=CASE WHEN d.payload_state='stored' OR EXCLUDED.payload_state='metadata_only'
 THEN d.payload_state ELSE EXCLUDED.payload_state END`,
		rec.ID, rec.HTTPRequestID, rec.UsageRequestID, rec.BatchID, rec.CustomerID, rec.KeyID,
		rec.CFRay, rec.Turn, rec.Route, rec.Method, rec.ContentType, rec.Phase, rec.Status, state, rec.CreatedAt.UTC()).Error
	return errors.Join(blobErr, err)
}

// This reader is exposed only by the worker's host-side diagnostic command.
// A repeated HTTP ID or a WebSocket connection can name several captures.
// Return their metadata first so the operator can choose an exact capture.
func ReadModelDiagnostic(ctx context.Context, db *gorm.DB, blobs objectstore.BlobStore, lookup string, out io.Writer) error {
	if lookup == "" || len(lookup) > 128 {
		return errors.New("invalid diagnostic lookup")
	}
	query := db.WithContext(ctx).Table("portal_model_request_diagnostics").
		Where("created_at>statement_timestamp()-interval '168 hours'")
	if id, err := uuid.Parse(lookup); err == nil {
		lookup = id.String()
		query = query.Where(`(id=? OR http_request_id=? OR usage_request_id=? OR batch_id=?
 OR batch_id=(SELECT batch_id FROM usage_image_batch_items WHERE request_id=?))`,
			id, lookup, id, id, id)
	} else {
		query = query.Where("cf_ray<>'' AND cf_ray=?", lookup)
	}
	var rows []modelDiagnostic
	if err := query.Order("created_at,id").Find(&rows).Error; err != nil {
		return err
	}
	if len(rows) == 0 {
		return gorm.ErrRecordNotFound
	}
	encoder := json.NewEncoder(out)
	// Client-supplied trace IDs can coincide with a capture ID. The exact
	// capture reference must still be usable to open a single result.
	for _, r := range rows {
		if r.ID == lookup {
			rows = []modelDiagnostic{r}
			break
		}
	}
	if len(rows) > 1 {
		return encoder.Encode(rows)
	}
	row := rows[0]
	result := struct {
		modelDiagnostic
		Payload json.RawMessage `json:"payload,omitempty"`
	}{modelDiagnostic: row}
	if row.PayloadState == "stored" {
		raw, err := blobs.Get(ctx, diagnosticObjectKey(row.ID))
		if err != nil {
			return err
		}
		zipped, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return err
		}
		defer zipped.Close()
		result.Payload, err = io.ReadAll(io.LimitReader(zipped, objectstore.MaxObjectBytes+1))
		if err != nil || len(result.Payload) > objectstore.MaxObjectBytes || !json.Valid(result.Payload) {
			return errors.New("invalid diagnostic payload")
		}
	}
	read := db.WithContext(ctx).Exec(`UPDATE portal_model_request_diagnostics SET
 last_read_at=statement_timestamp(),read_count=read_count+1
 WHERE id=? AND created_at>statement_timestamp()-interval '168 hours'`, row.ID)
	if read.Error != nil {
		return read.Error
	}
	if read.RowsAffected != 1 {
		return gorm.ErrRecordNotFound
	}
	return encoder.Encode(result)
}

func purgeModelDiagnostics(ctx context.Context, db *gorm.DB, blobs objectstore.BlobStore, now time.Time, limit int) (int64, error) {
	var rows []modelDiagnostic
	expired := db.WithContext(ctx).Table("portal_model_request_diagnostics").Where("created_at<=?", now.Add(-modelDiagnosticRetention))
	if err := expired.Select("id,payload_state").Order("created_at,id").Limit(limit).Find(&rows).Error; err != nil {
		return 0, err
	}
	var ids []string
	var blobErr error
	for _, r := range rows {
		if r.PayloadState != "metadata_only" {
			if err := blobs.Delete(ctx, diagnosticObjectKey(r.ID)); err != nil {
				blobErr = err
				break
			}
		}
		ids = append(ids, r.ID)
	}
	if len(ids) == 0 {
		return 0, blobErr
	}
	removed := db.WithContext(ctx).Exec("DELETE FROM portal_model_request_diagnostics WHERE id IN ?", ids)
	return removed.RowsAffected, errors.Join(blobErr, removed.Error)
}
