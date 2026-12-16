package portal

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm/clause"
)

func (o *operationCall) resumableFile() bool {
	switch o.spec.Method {
	case "evidence.upload", "invoiceFile.upload", "invoiceFile.delete", "contract.upload":
		return true
	}
	return false
}

func (o *operationCall) invoices() (gin.H, error) {
	p, op, actor, ctx := o.p, o.op.ID, o.actor, o.ctx
	id := p.str("invoice_id")
	// Existing invoice operations start their own transactions. GORM uses
	// savepoints on the outer transaction so the receipt commits with the bill.
	s := *o.a.Operations
	s.DB = o.tx
	switch o.spec.Method {
	case "invoice.list", "purchaseInvoice.list":
		buyer := o.spec.Method == "purchaseInvoice.list"
		q := o.tx.Where("operator_id=?", op)
		if buyer {
			q = o.tx.Where("party_kind='procurement' AND buyer_operator_id=?", op)
			if p.has("supplier_id") {
				q = q.Where("operator_id=?", p.str("supplier_id"))
			}
		} else {
			q = o.filter(q, "party_kind", "customer_id")
			if p.has("buyer_id") {
				q = q.Where("buyer_operator_id=?", p.str("buyer_id"))
			}
		}
		if id != "" {
			q = q.Where("id=?", id)
		}
		page, e := opRows(o, o.filter(q, "state"), func(v operations.Invoice) gin.H {
			item := opObject(v)
			delete(item, "business_key")
			delete(item, "evidence_reference")
			if buyer {
				delete(item, "handled_by")
			}
			return item
		})
		if e != nil {
			return nil, e
		}
		if buyer {
			var notices []struct {
				SupplierID   string `json:"supplier_id"`
				Instructions string `json:"instructions"`
			}
			if e = o.tx.Raw(`SELECT DISTINCT operator_id AS supplier_id,instructions FROM operations_invoice_instructions
   WHERE instructions<>'' AND (operator_id=? OR operator_id IN (SELECT supplier_id FROM atg_supplies WHERE buyer_id=? AND reversed_at IS NULL)) ORDER BY supplier_id`, o.op.ParentOperatorID, op).Scan(&notices).Error; e != nil {
				return nil, e
			}
			page["instructions"] = notices
		} else {
			page["instructions"], e = s.GetInvoiceInstructions(ctx, actor, op, false)
		}
		return page, e
	case "invoice.get":
		v, e := s.ReadInvoiceApplication(ctx, actor, op, id, false, "")
		if e != nil {
			return nil, e
		}
		invoice := opObject(v.Invoice)
		delete(invoice, "business_key")
		return gin.H{"invoice": invoice, "details": v.Details, "orders": v.Orders}, nil
	case "invoice.setInstructions":
		v, e := s.SaveInvoiceInstructions(ctx, actor, op, p.str("instructions"), p.num("expected_version"))
		return gin.H{"version": v.Version}, e
	case "invoice.issue", "invoice.reject", "invoice.void":
		st := map[string]string{"invoice.issue": "issued", "invoice.reject": "rejected", "invoice.void": "voided"}[o.spec.Method]
		if st == "voided" {
			var original operations.Invoice
			if e := o.tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&original, "operator_id=? AND id=?", op, id).Error; e != nil {
				return nil, e
			}
			if original.InvoiceReference != p.str("invoice_reference") || original.EvidenceReference != p.str("evidence_reference") {
				return nil, operations.ErrConflict
			}
		}
		v, e := s.RegisterInvoice(ctx, actor, op, id, st, p.str("invoice_reference"), p.str("evidence_reference"), p.str("reason"))
		return gin.H{"invoice_id": v.ID, "state": v.State}, e
	case "purchaseInvoice.request", "purchaseInvoice.requestReplacement":
		var in struct {
			Lines   []operations.InvoiceLine  `json:"lines"`
			Details operations.InvoiceDetails `json:"details"`
		}
		if e := p.decode(&in); e != nil {
			return nil, e
		}
		var row operations.Invoice
		var e error
		if id != "" {
			row, e = s.RequestProcurementInvoiceReplacement(ctx, actor, op, id, o.businessID, nil, in.Details)
		} else {
			row, e = s.RequestProcurementInvoice(ctx, actor, op, p.str("supplier_id"), o.businessID, in.Lines, in.Details)
		}
		if e != nil {
			return nil, e
		}
		out := gin.H{"state": row.State, "amount_money": row.AmountMoney, "currency": row.Currency}
		if row.ReplacesInvoiceID != nil {
			out["replaces_invoice_id"] = *row.ReplacesInvoiceID
		}
		if !o.preview() {
			out["invoice_id"] = row.ID
		}
		return out, nil
	case "invoiceFile.list", "invoiceFile.download":
		buyer := p.str("direction") == "buyer"
		if (buyer && (!o.has("cooperation.manage") || o.op.Kind == organization.Platform)) || (!buyer && !o.has("invoices.manage")) {
			return nil, organization.ErrForbidden
		}
		if o.spec.Method == "invoiceFile.list" {
			var files []operations.InvoiceFile
			var e error
			if buyer {
				files, e = s.ListProcurementInvoiceFiles(ctx, actor, op, id)
			} else {
				files, e = s.ListInvoiceFiles(ctx, actor, op, id, false)
			}
			if e != nil {
				return nil, e
			}
			safe := make([]gin.H, 0, len(files))
			for _, v := range files {
				item := opObject(v)
				if buyer {
					delete(item, "created_by")
				}
				safe = append(safe, item)
			}
			return opSlice(o, safe, func(v gin.H) string { return v["id"].(string) })
		}
		var file operations.InvoiceDownload
		var e error
		if buyer {
			file, e = s.DownloadProcurementInvoiceFile(ctx, actor, op, id, p.str("file_id"))
		} else {
			file, e = s.DownloadInvoiceFile(ctx, actor, op, id, p.str("file_id"), false)
		}
		if e != nil {
			return nil, e
		}
		return o.file(file.Filename, file.ContentType, file.Data)
	case "invoiceFile.upload", "invoiceFile.delete":
		var row operations.Invoice
		if e := o.tx.Take(&row, "operator_id=? AND id=?", op, id).Error; e != nil {
			return nil, e
		}
		if o.spec.Method == "invoiceFile.delete" {
			if row.State != "requested" {
				return nil, operations.ErrInvoiceFileKept
			}
			fileID := p.str("file_id")
			var file operations.InvoiceFile
			if e := o.tx.Take(&file, "operator_id=? AND invoice_id=? AND id=?", op, id, fileID).Error; e != nil {
				return nil, e
			}
			o.remote = func() (gin.H, error) {
				e := o.a.Operations.DeleteInvoiceFile(ctx, actor, op, id, fileID)
				return gin.H{"file_id": fileID, "state": "removed"}, e
			}
		} else {
			if row.State == "rejected" {
				return nil, operations.ErrConflict
			}
			in := operations.InvoiceUpload{Filename: o.filename, ContentType: o.media, Data: o.input}
			if _, e := operations.ValidateDocument(&in); e != nil {
				return nil, e
			}
			o.remote = func() (gin.H, error) {
				v, e := o.a.Operations.UploadInvoiceFile(ctx, actor, op, id, o.businessID, in)
				return gin.H{"file_id": v.ID, "state": v.State, "sha256": v.SHA256, "size_bytes": v.SizeBytes}, e
			}
		}
		return gin.H{"invoice_id": id}, nil
	case "evidence.upload":
		in := operations.InvoiceUpload{Filename: o.filename, ContentType: o.media, Data: o.input}
		if _, e := operations.ValidateDocument(&in); e != nil {
			return nil, e
		}
		o.remote = func() (gin.H, error) {
			v, e := o.a.saveEvidence(ctx, op, actor, o.businessID, o.filename, o.input)
			hash := sha256.Sum256(o.input)
			return gin.H{"evidence_id": v.ID, "state": v.Status, "sha256": hex.EncodeToString(hash[:])}, e
		}
		return gin.H{}, nil
	case "evidence.download":
		v, data, e := o.a.readEvidence(ctx, op, p.str("evidence_id"))
		if e != nil {
			return nil, e
		}
		return o.file(v.Filename, v.ContentType, data)
	}
	return nil, organization.ErrForbidden
}
