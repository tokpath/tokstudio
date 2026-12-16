package portal

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/platform/objectstore"
)

type opsInterruptedStore struct {
	objectstore.BlobStore
	failed bool
}

func (s *opsInterruptedStore) Put(ctx context.Context, key string, data []byte, media string, expiry time.Time) error {
	if e := s.BlobStore.Put(ctx, key, data, media, expiry); e != nil {
		return e
	}
	if !s.failed {
		s.failed = true
		return objectstore.ErrUnavailable
	}
	return nil
}

func TestPostgresOperationsInvoicesAndFiles(t *testing.T) {
	f, customer, orders := pooledInvoiceFixture(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	a, p := f.issueOps(t, orders[0].OperatorID), f.issueOps(t, f.a.Installation.OperatorID)
	pdf := workspaceInvoicePDF()
	put := func(tool opsClient, id any, key string, want int) any {
		t.Helper()
		return tool.upload(t, "invoiceFile.upload", gin.H{"invoice_id": id}, "file.pdf", "application/pdf", pdf, want, key)["file_id"]
	}
	key := uuid.NewString()
	p.upload(t, "evidence.upload", gin.H{}, "file.pdf", "application/pdf", []byte("text"), 400, key)
	data := p.upload(t, "evidence.upload", gin.H{}, "file.pdf", "application/pdf", pdf, 200, key)
	ev := gin.H{"evidence_id": data["evidence_id"]}
	if got := p.ok(t, "evidence.download", ev); !bytes.Equal(pdf, got["bytes"].([]byte)) {
		t.Fatal("evidence data")
	}
	a.call(t, "evidence.download", ev, 404)
	supplier := p.space
	sale := invoiceProcurementOrder(t, f, supplier, a.space, 50)
	info := gin.H{"expected_version": 0, "instructions": "Bill once, by order"}
	p.previewAndApply(t, "invoice.setInstructions", info)
	p.call(t, "invoice.setInstructions", info, 409)
	details := gin.H{"title": "Partner", "email": "billing@example.test", "tax_id": "TEST"}
	in := gin.H{"supplier_id": supplier, "lines": []gin.H{{"order_id": sale.ID}}, "details": details, "dry_run": true}
	a.ok(t, "purchaseInvoice.request", in)
	if len(a.ok(t, "purchaseInvoice.list", nil)["items"].([]any)) != 0 {
		t.Fatal("preview persisted")
	}
	delete(in, "dry_run")
	id := a.ok(t, "purchaseInvoice.request", in)["invoice_id"]
	row := gin.H{"invoice_id": id}
	if p.ok(t, "invoice.list", gin.H{"buyer_id": a.space})["instructions"].(map[string]any)["instructions"] != info["instructions"] {
		t.Fatal("instructions")
	}
	v := p.ok(t, "invoice.get", row)
	if v["details"].(map[string]any)["title"] != "Partner" || v["orders"].([]any)[0].(map[string]any)["amount_money"] != "50" {
		t.Fatal(v)
	}
	a.call(t, "invoice.get", row, 403)
	note := gin.H{"invoice_id": id, "invoice_reference": "TEST-123", "evidence_reference": "entry-123", "reason": "complete"}
	p.call(t, "invoice.issue", note, 400)
	// Force the connection to fail immediately after the actual object write.
	store := f.a.Operations.InvoiceStore
	interrupted := &opsInterruptedStore{BlobStore: store}
	f.a.Operations.InvoiceStore = interrupted
	k := uuid.NewString()
	put(p, id, k, 503)
	first := put(p, id, k, 200)
	if first == nil || put(p, id, k, 200) != first {
		t.Fatal("upload retry")
	}
	var n int64
	opsCheck(t, f.a.DB.Table("operations_invoice_files").Where("invoice_id=?", id).Count(&n).Error)
	if n != 1 {
		t.Fatal("orphan copies")
	}
	f.a.Operations.InvoiceStore = store
	p.ok(t, "invoiceFile.delete", gin.H{"invoice_id": id, "file_id": first})
	file := put(p, id, uuid.NewString(), 200)
	scope := gin.H{"invoice_id": id, "direction": "issuer"}
	page := p.ok(t, "invoiceFile.list", scope)
	if len(page["items"].([]any)) != 1 || opsFind(t, page, "id", file)["object_key"] != nil {
		t.Fatal("unavailable or leaked path")
	}
	receiver := gin.H{"invoice_id": id, "direction": "buyer", "file_id": file}
	a.call(t, "invoiceFile.download", receiver, 409)
	p.previewAndApply(t, "invoice.issue", note)
	if opsFind(t, a.ok(t, "purchaseInvoice.list", nil), "id", id)["state"] != "issued" {
		t.Fatal("invoice state")
	}
	if !bytes.Equal(a.ok(t, "invoiceFile.download", receiver)["bytes"].([]byte), pdf) {
		t.Fatal("file data")
	}
	p.call(t, "invoiceFile.delete", gin.H{"invoice_id": id, "file_id": file}, 409)
	collector, err := f.a.Operations.RequestInvoice(t.Context(), customer, a.space, uuid.NewString(), []operations.InvoiceLine{{OrderID: orders[0].ID}}, operations.InvoiceDetails{Title: "Customer", Email: "recipient@example.test"})
	opsCheck(t, err)
	cid := collector.ID
	a.call(t, "invoiceFile.download", gin.H{"invoice_id": cid, "direction": "issuer", "file_id": file}, 404)
	p.call(t, "invoiceFile.download", gin.H{"invoice_id": cid, "direction": "issuer", "file_id": file}, 403)
	for _, h := range []string{"customer.get", "invoice.list"} {
		sel := gin.H{"customer_id": customer}
		if h == "customer.get" {
			sel["section"] = "invoices"
		}
		opsFind(t, a.ok(t, h, sel), "id", cid)
	}
	put(a, cid, uuid.NewString(), 200)
	doc := gin.H{"invoice_id": cid, "invoice_reference": "C123", "evidence_reference": "proof123", "reason": "complete"}
	a.ok(t, "invoice.issue", doc)
	if got, err := f.a.Operations.ListInvoiceFiles(t.Context(), customer, a.space, cid, true); err != nil || len(got) != 1 {
		t.Fatal(err, got)
	}
	doc["reason"] = "customer correction"
	a.previewAndApply(t, "invoice.void", doc)
	_, err = f.a.Operations.RequestInvoiceReplacement(t.Context(), customer, a.space, cid, uuid.NewString(), nil, operations.InvoiceDetails{Title: "Corrected", Email: "recipient@example.test"})
	opsCheck(t, err)
	note["reason"] = "correction"
	p.ok(t, "invoice.void", note)
	args := gin.H{"invoice_id": id, "details": details}
	k = uuid.NewString()
	replacement := a.previewAndApply(t, "purchaseInvoice.requestReplacement", args, k)["invoice_id"]
	if replacement == id || a.call(t, "purchaseInvoice.requestReplacement", args, 200, k)["invoice_id"] != replacement {
		t.Fatal("replacement duplicated")
	}
	p.previewAndApply(t, "invoice.reject", gin.H{"invoice_id": replacement, "reason": "revise"})
	r := opsFind(t, a.ok(t, "purchaseInvoice.list", nil), "id", replacement)
	if r["state"] != "rejected" || r["invoice_reference"] != nil || r["replaces_invoice_id"] != id {
		t.Fatal("replacement", r)
	}
}
