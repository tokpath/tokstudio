package operations

import (
	"context"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"sort"
	"strings"
	"time"
)

// InvoiceBasis belongs to one completed purchase, regardless of its payment mix.
type InvoiceBasis struct {
	Currency       string         `json:"currency"`
	OrderID        string         `json:"order_id"`
	EligibleMoney  ledger.Decimal `json:"eligible_money"`
	ReviewRequired bool           `json:"review_required"`
	Evidence       string         `json:"evidence"`
}
type InvoiceSource interface {
	InvoiceBasis(context.Context, *gorm.DB, string, string, string) (InvoiceBasis, error)
}
type InvoiceLine struct {
	OrderID string `json:"order_id"`
	// Amount is a server-owned snapshot. Clients only select orders.
	AmountMoney ledger.Decimal `json:"-"`
}
type InvoiceDetails struct {
	Title   string `json:"title"`
	TaxID   string `json:"tax_id"`
	Email   string `json:"email"`
	Address string `json:"address,omitempty"`
}
type Invoice struct {
	Currency          string         `json:"currency"`
	ID                string         `json:"id"`
	OperatorID        string         `json:"operator_id"`
	CustomerID        string         `json:"customer_id,omitempty" gorm:"default:null"`
	PartyKind         string         `json:"party_kind" gorm:"default:customer"`
	BuyerOperatorID   *string        `json:"buyer_operator_id,omitempty"`
	ReplacesInvoiceID *string        `json:"replaces_invoice_id,omitempty"`
	BusinessKey       string         `json:"business_key"`
	Fingerprint       string         `json:"-"`
	AmountMoney       ledger.Decimal `json:"amount_money"`
	State             string         `json:"state"`
	DetailsCiphertext string         `json:"-"`
	CreatedAt         time.Time      `json:"created_at"`
	InvoiceReference  string         `json:"invoice_reference,omitempty"`
	EvidenceReference string         `json:"evidence_reference,omitempty"`
	HandledBy         *string        `json:"handled_by,omitempty"`
	HandledAt         *time.Time     `json:"handled_at,omitempty"`
	Reason            string         `json:"reason,omitempty"`
	Instructions      string         `json:"instructions,omitempty"`
}

func (Invoice) TableName() string { return "operations_invoices" }

// RequestInvoice invoices each completed order once at its actual paid value.
func (s *Service) RequestInvoice(ctx context.Context, customer, operator, key string, lines []InvoiceLine, details InvoiceDetails) (Invoice, error) {
	return s.requestInvoice(ctx, "customer", customer, operator, key, lines, details, func(t *gorm.DB) error { _, e := s.self(ctx, t, customer, operator); return e })
}
func (s *Service) requestInvoice(ctx context.Context, partyKind, party, operator, key string, lines []InvoiceLine, details InvoiceDetails, authorize func(*gorm.DB) error) (Invoice, error) {
	out := Invoice{}
	if partyKind == "customer" && s.Invoices == nil || partyKind == "procurement" && s.ProcurementInvoices == nil {
		return out, ErrNotReady
	}
	if key == "" || len(lines) == 0 || len(lines) > 100 || strings.TrimSpace(details.Title) == "" || len(details.Title) > 300 || len(details.TaxID) > 100 || len(details.Address) > 1000 {
		return out, ErrInvalid
	}
	lines = append([]InvoiceLine(nil), lines...)
	sort.Slice(lines, func(i, j int) bool { return lines[i].OrderID < lines[j].OrderID })
	ids := make([]string, len(lines))
	for i, l := range lines {
		if !validID(l.OrderID) || i > 0 && lines[i-1].OrderID == l.OrderID {
			return out, ErrInvalid
		}
		ids[i] = l.OrderID
	}
	fp := hash(struct {
		Orders  []string
		Details InvoiceDetails
	}{ids, details})
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		if e := authorize(t); e != nil {
			return e
		}
		if e := lock(t, "invoice:"+operator+partyKind+party+key); e != nil {
			return e
		}
		partyColumn := "customer_id"
		if partyKind == "procurement" {
			partyColumn = "buyer_operator_id"
		}
		q := t.Where("operator_id=? AND party_kind=? AND "+partyColumn+"=? AND business_key=?", operator, partyKind, party, key).Limit(1).Find(&out)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected > 0 {
			if out.Fingerprint != fp {
				return ErrConflict
			}
			return nil
		}
		var instructions InvoiceInstructions
		if e := t.Where("operator_id=?", operator).Limit(1).Find(&instructions).Error; e != nil {
			return e
		}
		amount := ledger.Zero()
		currency := ""
		for i, l := range lines {
			if e := lock(t, "invoice-order:"+operator+":"+partyKind+":"+l.OrderID); e != nil {
				return e
			}
			basis, e := s.invoiceBasis(ctx, t, Invoice{PartyKind: partyKind, CustomerID: party, BuyerOperatorID: &party, OperatorID: operator}, l.OrderID)
			if e != nil {
				return e
			}
			if currency != "" && currency != basis.Currency {
				return ErrInvoiceCurrency
			}
			currency = basis.Currency
			if basis.OrderID != l.OrderID || basis.ReviewRequired || basis.EligibleMoney.Sign() <= 0 || !basis.EligibleMoney.Valid() {
				return ErrConflict
			}
			var count int64
			if e = t.Table("operations_invoice_orders src").Joins("JOIN operations_invoices i ON i.id=src.invoice_id").Where("i.operator_id=? AND i.party_kind=? AND src.order_id=? AND i.state NOT IN ('rejected','voided')", operator, partyKind, l.OrderID).Count(&count).Error; e != nil {
				return e
			}
			if count > 0 {
				return ErrInvoiceOrderUsed
			}
			lines[i].AmountMoney = basis.EligibleMoney
			amount = amount.Add(basis.EligibleMoney)
		}
		if !amount.Valid() {
			return ErrInvalid
		}
		cipher, e := s.seal(details)
		if e != nil {
			return e
		}
		out = Invoice{Currency: currency, ID: uuid.NewString(), OperatorID: operator, PartyKind: partyKind, BusinessKey: key, Fingerprint: fp, AmountMoney: amount, State: "requested", Instructions: instructions.Instructions, DetailsCiphertext: cipher, CreatedAt: time.Now().UTC()}
		if partyKind == "procurement" {
			out.BuyerOperatorID = &party
		} else {
			out.CustomerID = party
		}
		if e = t.Create(&out).Error; e != nil {
			return e
		}
		for _, l := range lines {
			if e = t.Table("operations_invoice_orders").Create(map[string]any{"invoice_id": out.ID, "order_id": l.OrderID, "amount_money": l.AmountMoney.String()}).Error; e != nil {
				return e
			}
		}
		return nil
	})
	return out, e
}
func (s *Service) ListInvoices(ctx context.Context, actor, operator string, customer bool, search ...string) ([]Invoice, error) {
	out := []Invoice{}
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		q := t.Where("operator_id=?", operator)
		if customer {
			if _, e := s.self(ctx, t, actor, operator); e != nil {
				return e
			}
			q = q.Where("party_kind='customer' AND customer_id=?", actor)
		} else {
			if e := s.require(ctx, t, actor, operator, "invoices.manage"); e != nil {
				return e
			}
		}
		return invoiceSearch(q, search).Order("created_at DESC,id DESC").Limit(100).Find(&out).Error
	})
	return out, e
}
func (s *Service) InvoiceDetails(ctx context.Context, actor, operator, id string) (InvoiceDetails, error) {
	var out InvoiceDetails
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		if e := s.require(ctx, t, actor, operator, "invoices.manage"); e != nil {
			return e
		}
		var row Invoice
		if e := t.First(&row, "id=? AND operator_id=?", id, operator).Error; e != nil {
			return e
		}
		return s.open(row.DetailsCiphertext, &out)
	})
	return out, e
}
func (s *Service) RegisterInvoice(ctx context.Context, actor, operator, id, state, invoiceRef, evidence, reason string) (Invoice, error) {
	out := Invoice{}
	if state != "issued" && state != "rejected" && state != "voided" {
		return out, ErrInvalid
	}
	if reason == "" || (state == "issued" && (invoiceRef == "" || evidence == "")) {
		return out, ErrInvalid
	}
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		if e := s.require(ctx, t, actor, operator, "invoices.manage"); e != nil {
			return e
		}
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&out, "id=? AND operator_id=?", id, operator).Error; e != nil {
			return e
		}
		if state == "voided" {
			invoiceRef, evidence = out.InvoiceReference, out.EvidenceReference
		}
		if out.State == state && out.InvoiceReference == invoiceRef && out.EvidenceReference == evidence {
			return nil
		}
		if (state == "issued" && out.State != "requested") || (state == "rejected" && out.State != "requested") || (state == "voided" && !out.HasIssuedDocument()) {
			return ErrConflict
		}
		if state == "issued" {
			if out.PartyKind == "procurement" && s.ProcurementInvoices == nil || out.PartyKind != "procurement" && s.Invoices == nil {
				return ErrNotReady
			}
			var files int64
			if e := t.Model(&InvoiceFile{}).Where("invoice_id=? AND state='ready'", id).Count(&files).Error; e != nil {
				return e
			}
			if files == 0 {
				return ErrInvoiceDocument
			}
			if valid, e := s.invoiceOrdersValid(ctx, t, out); e != nil {
				return e
			} else if !valid {
				return ErrConflict
			}
		}
		var now time.Time
		if e := t.Raw("SELECT clock_timestamp()").Scan(&now).Error; e != nil {
			return e
		}
		previousState := out.State
		out.State = state
		out.InvoiceReference = invoiceRef
		out.EvidenceReference = evidence
		out.Reason = reason
		out.HandledBy = &actor
		out.HandledAt = &now
		// Only the handling result changes. Procurement invoices have no customer
		// UUID; writing a zero string back would also corrupt the party shape.
		if e := t.Model(&Invoice{}).Where("id=?", out.ID).Updates(map[string]any{"state": out.State, "invoice_reference": out.InvoiceReference, "evidence_reference": out.EvidenceReference, "reason": out.Reason, "handled_by": actor, "handled_at": now}).Error; e != nil {
			return e
		}
		return t.Exec(`INSERT INTO operations_invoice_transitions(id,invoice_id,from_state,to_state,invoice_reference,evidence_reference,reason,actor_id,at) VALUES(?,?,?,?,?,?,?,?,?)`, uuid.NewString(), out.ID, previousState, state, invoiceRef, evidence, reason, actor, now).Error
	})
	return out, e
}

func (i Invoice) HasIssuedDocument() bool {
	return i.InvoiceReference != "" && (i.State == "issued" || i.State == "review_required" || i.State == "voided")
}

func dueInvoiceReviews(db *gorm.DB, operator string) *gorm.DB {
	return invoicesDueForReview(db).Where("operator_id=?", operator)
}

func invoicesDueForReview(db *gorm.DB) *gorm.DB {
	return db.Model(&Invoice{}).Where("state='issued' AND last_reviewed_at<=statement_timestamp()-interval '15 minutes'")
}

// ReviewInvoices flags external refunds/corrections without changing tax facts.
// An issued invoice remains reserved until a documented void is registered.
func (s *Service) ReviewInvoices(ctx context.Context, operator string, limit int) (int, error) {
	if s.Invoices == nil && s.ProcurementInvoices == nil {
		return 0, ErrNotReady
	}
	if limit < 1 || limit > 100 {
		limit = 50
	}
	count := 0
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		rows := []Invoice{}
		if e := dueInvoiceReviews(t, operator).Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Order("last_reviewed_at,id").Limit(limit).Find(&rows).Error; e != nil {
			return e
		}
		for _, r := range rows {
			valid, e := s.invoiceOrdersValid(ctx, t, r)
			if e != nil {
				return e
			}
			updates := map[string]any{"last_reviewed_at": gorm.Expr("clock_timestamp()")}
			if !valid {
				updates["state"] = "review_required"
				count++
			}
			if e := t.Model(&Invoice{}).Where("id=?", r.ID).Updates(updates).Error; e != nil {
				return e
			}
		}
		return nil
	})
	return count, e
}

func (s *Service) invoiceOrdersValid(ctx context.Context, tx *gorm.DB, i Invoice) (bool, error) {
	var lines []InvoiceLine
	if e := tx.Table("operations_invoice_orders").Where("invoice_id=?", i.ID).Order("order_id").Find(&lines).Error; e != nil {
		return false, e
	}
	if len(lines) == 0 {
		return false, nil
	}
	for _, l := range lines {
		var duplicate int64
		if err := tx.Table("operations_invoice_orders s").Joins("JOIN operations_invoices other ON other.id=s.invoice_id").Where("s.order_id=? AND other.id<>? AND other.operator_id=? AND other.party_kind=? AND other.state NOT IN ('rejected','voided')", l.OrderID, i.ID, i.OperatorID, i.PartyKind).Count(&duplicate).Error; err != nil {
			return false, err
		}
		if duplicate > 0 {
			return false, nil
		}
		basis, e := s.invoiceBasis(ctx, tx, i, l.OrderID)
		if e != nil {
			return false, e
		}
		if basis.Currency != i.Currency || basis.ReviewRequired || basis.OrderID != l.OrderID || basis.EligibleMoney.Cmp(l.AmountMoney) != 0 {
			return false, nil
		}
	}
	return true, nil
}

// InvoiceApplication exposes only the authorized application's submitted details
// and fixed order amounts. Unissued files remain private to the issuer.
type InvoiceOrder struct {
	OrderID     string         `json:"order_id"`
	AmountMoney ledger.Decimal `json:"amount_money"`
}
type InvoiceApplication struct {
	Invoice Invoice        `json:"invoice"`
	Details InvoiceDetails `json:"details"`
	Orders  []InvoiceOrder `json:"orders"`
}

func (s *Service) ReadInvoiceApplication(ctx context.Context, actor, operator, id string, customer bool, buyer string) (InvoiceApplication, error) {
	out := InvoiceApplication{Orders: []InvoiceOrder{}}
	err := s.within(ctx, nil, func(tx *gorm.DB) error {
		row, err := s.invoiceReader(ctx, tx, actor, operator, id, customer, buyer, true)
		if err != nil {
			return err
		}
		out.Invoice = row
		if err = s.open(row.DetailsCiphertext, &out.Details); err != nil {
			return err
		}
		return tx.Table("operations_invoice_orders").Where("invoice_id=?", id).Order("order_id").Find(&out.Orders).Error
	})
	return out, err
}
