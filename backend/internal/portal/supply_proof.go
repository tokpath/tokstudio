package portal

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"mime"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"gorm.io/gorm"
)

func proofKey(s atg.Supply) string { return "supply-proofs/" + s.SupplierID + "/" + s.ID }

func readSupply(c *gin.Context, in *atg.SupplyInput) ([]byte, error) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, operations.MaxInvoiceBytes+(64<<10))
	if err := c.Request.ParseMultipartForm(operations.MaxInvoiceBytes + (64 << 10)); err != nil {
		return nil, atg.ErrInvalid
	}
	form := c.Request.MultipartForm
	defer form.RemoveAll()
	if len(form.Value) != 1 || len(form.Value["data"]) != 1 || len(form.File) != 1 || len(form.File["file"]) != 1 {
		return nil, atg.ErrInvalid
	}
	decoder := json.NewDecoder(strings.NewReader(form.Value["data"][0]))
	decoder.DisallowUnknownFields()
	if decoder.Decode(in) != nil || decoder.Decode(new(any)) != io.EOF || in.ReceivedAt.IsZero() {
		return nil, atg.ErrInvalid
	}
	header := form.File["file"][0]
	file, err := header.Open()
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, operations.MaxInvoiceBytes+1))
	if err != nil {
		return nil, err
	}
	return validateSupplyFile(in, raw, header.Filename, header.Header.Get("Content-Type"))
}
func validateSupplyFile(in *atg.SupplyInput, raw []byte, name, media string) ([]byte, error) {
	upload := operations.InvoiceUpload{Filename: name, ContentType: media, Data: raw}
	digest, err := operations.ValidateDocument(&upload)
	if err != nil {
		return nil, err
	}
	if upload.ContentType == "application/pdf" {
		if !bytes.Contains(raw[max(0, len(raw)-1024):], []byte("%%EOF")) {
			return nil, atg.ErrInvalid
		}
	} else {
		if _, _, err := image.DecodeConfig(bytes.NewReader(raw)); err != nil {
			return nil, atg.ErrInvalid
		}
	}
	in.ProofName, in.ProofType, in.ProofDigest = upload.Filename, upload.ContentType, digest
	return raw, nil
}

func (a *Application) supplyCommand(c *gin.Context, scope, operator, actor string) {
	var in atg.SupplyInput
	ctx := c.Request.Context()
	var data []byte
	if c.ContentType() == "multipart/form-data" {
		var err error
		data, err = readSupply(c, &in)
		if err != nil {
			handleError(c, err)
			return
		}
	} else if !body(c, &in) {
		return
	}
	if in.ReceivedAt.IsZero() {
		handleError(c, atg.ErrInvalid)
		return
	}
	fingerprint := struct {
		atg.SupplyInput
		Name, Digest string
	}{in, in.ProofName, in.ProofDigest}
	var uploaded atg.Supply
	result, err := a.command(c, scope, fingerprint, func(tx *gorm.DB) (any, error) {
		row, err := a.ATG.Supply(ctx, tx, operator, actor, in)
		if err != nil || len(data) == 0 {
			return row, err
		}
		// The immutable transaction and digest were checked under the receipt
		// lock. A retry may write only the same document, never a different one.
		call, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		uploaded = row
		return row, a.Operations.StoreDocument(call, proofKey(row), data)
	})
	if err != nil {
		a.cleanupSupply(ctx, uploaded)
	}
	jsonResponse(c, result, err)
}
func (a *Application) cleanupSupply(ctx context.Context, uploaded atg.Supply) {
	if uploaded.ID != "" && a.Operations.InvoiceStore != nil {
		// Do not remove an existing receipt's object on replay or uncertain commit.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		var exists bool
		if a.DB.WithContext(cleanup).Raw("SELECT EXISTS(SELECT 1 FROM atg_supplies WHERE id=?)", uploaded.ID).Scan(&exists).Error == nil && !exists {
			_ = a.Operations.InvoiceStore.Delete(cleanup, proofKey(uploaded))
		}
	}
}

func (a *Application) supplyProof(c *gin.Context) {
	op, _, ok := a.staffScope(c, "payments")
	if !ok {
		return
	}
	if _, err := uuid.Parse(c.Param("id")); err != nil {
		handleError(c, atg.ErrInvalid)
		return
	}
	var row atg.Supply
	ctx := c.Request.Context()
	if err := a.DB.WithContext(ctx).Take(&row, "supplier_id=? AND id=? AND proof_digest<>''", op.ID, c.Param("id")).Error; err != nil {
		handleError(c, err)
		return
	}
	data, err := a.Operations.ReadDocument(ctx, proofKey(row), row.ProofName, row.ProofType, row.ProofDigest)
	if err != nil {
		handleError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": row.ProofName}))
	c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, row.ProofType, data)
}
