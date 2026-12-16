package portal

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	pc "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"github.com/tokpath/tokstudio/backend/internal/platform/objectstore"
	"gorm.io/gorm"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

type financeEvidence struct {
	ID          string    `json:"id"`
	OperatorID  string    `json:"-"`
	BusinessKey string    `json:"-"`
	Fingerprint string    `json:"-"`
	ObjectKey   string    `json:"-"`
	Filename    string    `json:"filename"`
	ContentType string    `json:"content_type"`
	SizeBytes   int       `json:"size_bytes"`
	Status      string    `json:"status"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
}

func (financeEvidence) TableName() string { return "portal_finance_evidence" }
func (a *Application) uploadEvidence(c *gin.Context, op organization.Operator, actor string) {
	if a.ObjectStore == nil {
		handleError(c, objectstore.ErrUnavailable)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 11<<20)
	if e := c.Request.ParseMultipartForm(11 << 20); e != nil {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	defer c.Request.MultipartForm.RemoveAll()
	file, header, e := c.Request.FormFile("file")
	if e != nil {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	defer file.Close()
	data, e := io.ReadAll(io.LimitReader(file, 10<<20+1))
	if e != nil || len(data) == 0 || len(data) > 10<<20 {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	key, _ := key(c)
	row, e := a.saveEvidence(c.Request.Context(), op.ID, actor, key, header.Filename, data)
	if e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, gin.H{"id": row.ID, "status": "ready", "message": "凭据已加密保存，请使用此证据ID关联原业务核实记录。"})
}
func (a *Application) downloadEvidence(c *gin.Context) {
	op, _, ok := a.staffScope(c, "evidence")
	if !ok {
		return
	}
	row, data, e := a.readEvidence(c.Request.Context(), op.ID, c.Param("id"))
	if e != nil {
		handleError(c, e)
		return
	}
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": row.Filename}))
	c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
	c.Data(200, row.ContentType, []byte(data))
}

func (a *Application) saveEvidence(ctx context.Context, operator, actor, businessKey, name string, data []byte) (financeEvidence, error) {
	if a.ObjectStore == nil {
		return financeEvidence{}, objectstore.ErrUnavailable
	}
	if len(data) == 0 || len(data) > 10<<20 {
		return financeEvidence{}, organization.ErrInvalidInput
	}
	var e error
	contentType := http.DetectContentType(data)
	if contentType != "application/pdf" && contentType != "image/png" && contentType != "image/jpeg" {
		return financeEvidence{}, organization.ErrInvalidInput
	}
	filename := filepath.Base(strings.ReplaceAll(name, "\\", "/"))
	if filename == "" || len(filename) > 255 || strings.ContainsAny(filename, "\x00\r\n") {
		return financeEvidence{}, organization.ErrInvalidInput
	}
	hash := sha256.Sum256(append([]byte(contentType+":"+filename+":"), data...))
	digest := hex.EncodeToString(hash[:])

	row := financeEvidence{}
	e = a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", "evidence:"+operator+businessKey).Error; e != nil {
			return e
		}
		e := tx.First(&row, "operator_id=? AND business_key=?", operator, businessKey).Error
		if e == nil {
			if row.Fingerprint != digest {
				return organization.ErrConflict
			}
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		row = financeEvidence{ID: uuid.NewString(), OperatorID: operator, BusinessKey: businessKey, Fingerprint: digest, Filename: filename, ContentType: contentType, SizeBytes: len(data), Status: "pending", CreatedBy: actor, CreatedAt: time.Now().UTC()}
		row.ObjectKey = "finance-evidence/" + operator + "/" + row.ID
		return tx.Create(&row).Error
	})
	if e != nil {
		return financeEvidence{}, e
	}
	if row.Status != "ready" {
		cipher, e := pc.Seal(a.Config.AppKey, string(data))
		if e != nil {
			return financeEvidence{}, e
		}
		if e = a.ObjectStore.Put(ctx, row.ObjectKey, []byte(cipher), "application/octet-stream", time.Time{}); e != nil {
			return financeEvidence{}, e
		}
		if e = a.DB.WithContext(ctx).Model(&row).Update("status", "ready").Error; e != nil {
			return financeEvidence{}, e
		}
	}
	row.Status = "ready"
	return row, nil
}
func (a *Application) readEvidence(ctx context.Context, operator, id string) (financeEvidence, []byte, error) {
	if a.ObjectStore == nil {
		return financeEvidence{}, nil, objectstore.ErrUnavailable
	}
	var row financeEvidence
	if e := a.DB.WithContext(ctx).First(&row, "id=? AND operator_id=? AND status='ready'", id, operator).Error; e != nil {
		return row, nil, e
	}
	cipher, e := a.ObjectStore.Get(ctx, row.ObjectKey)
	if e != nil {
		return row, nil, e
	}
	data, e := pc.Open(a.Config.AppKey, string(cipher))
	if e != nil {
		return row, nil, objectstore.ErrUnavailable
	}
	hash := sha256.Sum256(append([]byte(row.ContentType+":"+row.Filename+":"), []byte(data)...))
	if hex.EncodeToString(hash[:]) != row.Fingerprint {
		return row, nil, objectstore.ErrUnavailable
	}
	return row, []byte(data), nil
}
