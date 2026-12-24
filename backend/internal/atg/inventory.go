package atg

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Supply struct {
	ProofName      string     `json:"proof_name,omitempty"`
	ProofType      string     `json:"-"`
	ProofDigest    string     `json:"-"`
	ID             string     `json:"id"`
	SupplierID     string     `json:"supplier_id"`
	BuyerID        string     `json:"buyer_id"`
	Currency       string     `json:"currency"`
	Amount         Amount     `json:"amount"`
	Quantity       Amount     `json:"quantity"`
	Reference      string     `json:"reference"`
	ReceivedAt     time.Time  `json:"received_at"`
	Note           string     `json:"note"`
	StaffID        string     `json:"staff_id"`
	CreatedAt      time.Time  `json:"created_at"`
	ReversedAt     *time.Time `json:"reversed_at,omitempty"`
	ReversedBy     *string    `json:"reversed_by,omitempty"`
	ReversalReason string     `json:"reversal_reason,omitempty"`
}

func (Supply) TableName() string { return "atg_supplies" }

type SupplyInput struct {
	ProofName   string    `json:"-"`
	ProofType   string    `json:"-"`
	ProofDigest string    `json:"-"`
	BuyerID     string    `json:"buyer_id"`
	Currency    string    `json:"currency"`
	Amount      Amount    `json:"amount"`
	Quantity    Amount    `json:"quantity"`
	Reference   string    `json:"reference"`
	ReceivedAt  time.Time `json:"received_at"`
	Note        string    `json:"note"`
}

func (s *Service) supplyStock(ctx context.Context, tx *gorm.DB, supplier organization.Operator, record Supply, actor string, reverse bool) error {
	amount, key, kind := record.Quantity, record.ID, "supply"
	if reverse {
		amount, key, kind = amount.Neg(), "reverse:"+key, "supply_reversal"
	}
	// A platform receipt issues stock. An OEM transfers exactly the amount it owns.
	if supplier.Kind != organization.Platform {
		if _, err := s.Ledger.MoveStock(ctx, tx, supplier.ID, actor, key, kind+"_out", record.ID, "", amount.Neg()); err != nil {
			return stockError(err)
		}
	}
	_, err := s.Ledger.MoveStock(ctx, tx, record.BuyerID, actor, key, kind+"_in", record.ID, "", amount)
	return stockError(err)
}

// Supply is an offline receipt. The agreed quantity is independent of retail
// rates and the original currency never creates a spendable fiat wallet.
func (s *Service) Supply(ctx context.Context, tx *gorm.DB, seller, actor string, in SupplyInput) (Supply, error) {
	var result Supply
	in.Reference = strings.TrimSpace(in.Reference)
	if usdtReference(in.Reference) || strings.HasPrefix(strings.ToLower(strings.TrimSpace(in.Reference)), "kvoucher:") {
		return result, ErrInvalid
	}
	in.Currency = currencyCode(in.Currency)
	if !validID(in.BuyerID) || in.Currency == "" || !positive(in.Amount) || fiat(in.Amount.Rat(), in.Currency, false).Cmp(in.Amount) != 0 || !positive(in.Quantity) || !required(in.Reference, 160) || !textOK(in.Note, 1000) {
		return result, ErrInvalid
	}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if err := s.Organization.RequirePermission(ctx, t, actor, seller, "payments.manage"); err != nil {
			return err
		}
		if err := lock(t, "receipt:"+seller+":"+in.Reference); err != nil {
			return err
		}
		prev := t.Where("supplier_id=? AND reference=?", seller, in.Reference).Take(&result)
		if prev.Error == nil {
			if result.ProofName != in.ProofName || result.ProofType != in.ProofType || result.ProofDigest != in.ProofDigest || result.BuyerID != in.BuyerID || result.Currency != in.Currency || in.Amount.Cmp(result.Amount) != 0 || in.Quantity.Cmp(result.Quantity) != 0 || in.Note != result.Note || !in.ReceivedAt.IsZero() && !in.ReceivedAt.Truncate(time.Microsecond).Equal(result.ReceivedAt) {
				return ErrReceipt
			}
			return nil
		}
		if !errors.Is(prev.Error, gorm.ErrRecordNotFound) {
			return prev.Error
		}
		var used bool
		if err := t.Raw("SELECT EXISTS(SELECT 1 FROM atg_receipts WHERE operator_id=? AND reference=?)", seller, in.Reference).Scan(&used).Error; err != nil {
			return err
		}
		if used {
			return ErrReceipt
		}
		for _, op := range []string{seller, in.BuyerID} {
			if err := s.Organization.LockOperatorResponsibility(ctx, t, op); err != nil {
				return err
			}
			if err := s.Organization.RequireNoTakeover(ctx, t, op); err != nil {
				return err
			}
		}
		supplier, err := s.Organization.GetOperator(ctx, t, seller)
		if err != nil {
			return err
		}
		buyer, err := s.Organization.GetOperator(ctx, t, in.BuyerID)
		if err != nil {
			return err
		}
		if buyer.ParentOperatorID == nil || *buyer.ParentOperatorID != seller || supplier.Kind == organization.Channel {
			return organization.ErrForbidden
		}
		if supplier.Lifecycle != "active" || buyer.Lifecycle != "active" {
			return organization.ErrBusinessClosed
		}
		if err = s.Organization.RequireUnfrozen(ctx, t, buyer.BrandID, buyer.ID, "", "all_new_business"); err != nil {
			return err
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		if in.ReceivedAt.IsZero() {
			in.ReceivedAt = at
		}
		if in.ReceivedAt.After(at.Add(time.Minute)) {
			return ErrInvalid
		}
		result = Supply{ProofName: in.ProofName, ProofType: in.ProofType, ProofDigest: in.ProofDigest, ID: uuid.NewString(), SupplierID: seller, BuyerID: buyer.ID, Currency: in.Currency, Amount: in.Amount, Quantity: in.Quantity, Reference: in.Reference, ReceivedAt: in.ReceivedAt.UTC(), Note: in.Note, StaffID: actor, CreatedAt: at}
		if err = t.Create(&result).Error; err != nil {
			return err
		}
		return s.supplyStock(ctx, t, supplier, result, actor, false)
	})
	return result, err
}

// Correct a mistaken registration only while the buyer can return the entire
// quantity from unreserved stock. Original receipts remain visible.
func (s *Service) ReverseSupply(ctx context.Context, tx *gorm.DB, seller, actor, id, reason string) (Supply, error) {
	var result Supply
	if !validID(id) || !required(reason, 500) {
		return result, ErrInvalid
	}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if err := s.Organization.RequirePermission(ctx, t, actor, seller, "payments.manage"); err != nil {
			return err
		}
		if err := t.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND supplier_id=?", id, seller).Take(&result).Error; err != nil {
			return err
		}
		if result.ReversedAt != nil {
			if result.ReversalReason != reason {
				return ErrConflict
			}
			return nil
		}
		supplier, err := s.Organization.GetOperator(ctx, t, seller)
		if err != nil {
			return err
		}
		for _, op := range []string{seller, result.BuyerID} {
			if err := s.Organization.LockOperatorResponsibility(ctx, t, op); err != nil {
				return err
			}
			if err := s.Organization.RequireNoTakeover(ctx, t, op); err != nil {
				return err
			}
		}
		var invoiced bool
		if err = t.Raw("SELECT EXISTS(SELECT 1 FROM operations_invoice_orders l JOIN operations_invoices i ON i.id=l.invoice_id WHERE l.order_id=? AND i.party_kind='procurement' AND i.state NOT IN ('rejected','voided'))", id).Scan(&invoiced).Error; err != nil {
			return err
		}
		if invoiced {
			return ErrConflict
		}
		if err = s.supplyStock(ctx, t, supplier, result, actor, true); err != nil {
			return err
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		result.ReversedAt, result.ReversedBy, result.ReversalReason = &at, &actor, reason
		return t.Save(&result).Error
	})
	return result, err
}

type Gift struct {
	ID              string    `json:"id"`
	OperatorID      string    `json:"operator_id"`
	CustomerID      string    `json:"customer_id"`
	StaffID         string    `json:"staff_id"`
	Kind            string    `json:"kind"`
	Quantity        Amount    `json:"quantity"`
	Reason          string    `json:"reason"`
	CreatedAt       time.Time `json:"created_at"`
	CreditJournalID string    `json:"credit_journal_id"`
}

func (Gift) TableName() string { return "atg_gifts" }
func (s *Service) Gift(ctx context.Context, tx *gorm.DB, operator, actor, id, customer, kind, reason string, quantity Amount) (Gift, error) {
	var out Gift
	if !validID(id) || !positive(quantity) || !required(reason, 500) || kind != "gift" && kind != "compensation" {
		return out, ErrInvalid
	}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if err := s.Organization.RequirePermission(ctx, t, actor, operator, "marketing.manage"); err != nil {
			return err
		}
		if err := lock(t, "gift:"+id); err != nil {
			return err
		}
		err := t.Where("id=?", id).Take(&out).Error
		if err == nil {
			if out.OperatorID != operator || out.CustomerID != customer || out.Quantity.Cmp(quantity) != 0 || out.Kind != kind || out.Reason != reason {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if err = s.retail(ctx, t, operator); err != nil {
			return err
		}
		if err = s.customer(ctx, t, operator, customer, true); err != nil {
			return err
		}
		if err = s.Organization.RequireCustomerAction(ctx, t, customer, operator, "activity"); err != nil {
			return err
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		if _, err = s.Ledger.MoveStock(ctx, t, operator, actor, "gift:"+id, kind, id, "", quantity.Neg()); err != nil {
			return stockError(err)
		}
		credit, err := s.Ledger.IssueCredit(ctx, t, ledger.CreditInput{OperatorID: operator, CustomerID: customer, BusinessKey: "gift:" + id, ActorID: actor, Reason: reason, SourceID: id, Kind: map[string]string{"gift": "manual_gift", "compensation": "compensation"}[kind], Amount: quantity})
		if err != nil {
			return err
		}
		out = Gift{ID: id, OperatorID: operator, CustomerID: customer, StaffID: actor, Kind: kind, Quantity: quantity, Reason: reason, CreatedAt: at, CreditJournalID: credit.ID}
		return t.Create(&out).Error
	})
	return out, err
}

func (s *Service) ReserveRegistration(ctx context.Context, tx *gorm.DB, p incentives.RegistrationPromise) (incentives.Commitment, error) {
	h, err := s.Ledger.ReserveStock(ctx, tx, p.OperatorID, "registration:"+p.IntentID, p.InviteeATG.Add(p.InviterATG), p.ExpiresAt)
	return incentives.Commitment{Reference: h.ID, Version: 1}, stockError(err)
}
func (s *Service) FulfillRegistration(ctx context.Context, tx *gorm.DB, p incentives.RegistrationPromise, actual Amount) error {
	if actual.IsZero() {
		return s.ReleaseRegistration(ctx, tx, p)
	}
	if actual.Sign() < 0 || actual.Cmp(p.InviteeATG.Add(p.InviterATG)) > 0 {
		return ErrInvalid
	}
	_, err := s.Ledger.MoveStock(ctx, tx, p.OperatorID, "system:registration", "registration:"+p.IntentID, "registration", p.IntentID, p.CoverageReference, actual.Neg())
	return stockError(err)
}
func (s *Service) ReleaseRegistration(ctx context.Context, tx *gorm.DB, p incentives.RegistrationPromise) error {
	_, err := s.Ledger.Release(ctx, tx, p.OperatorID, p.CoverageReference, "registration:"+p.IntentID)
	return err
}

type Stock struct {
	OperatorID string `json:"operator_id"`
	Balance    Amount `json:"balance"`
	Held       Amount `json:"held"`
	Available  Amount `json:"available"`
	Threshold  Amount `json:"threshold"`
	Days       int    `json:"days"`
	Outflow    Amount `json:"outflow"`
	Low        bool   `json:"low"`
}

// Use complete UTC days to avoid counting today's partial traffic twice. The
// ledger index is (account_id, created_at); usage billing touches no stock.
func (s *Service) Stocks(ctx context.Context, tx *gorm.DB, ids []string, at time.Time) ([]Stock, error) {
	rows := []Stock{}
	if len(ids) == 0 {
		return rows, nil
	}
	day := at.UTC().Truncate(24 * time.Hour)
	if tx == nil {
		tx = s.DB
	}
	err := tx.WithContext(ctx).Raw(`WITH inventory AS (
 SELECT o.id AS operator_id, a.id AS account_id, coalesce(a.balance,0) AS balance, coalesce(a.held,0) AS held,
 least(28,greatest(0,?::date-(greatest(o.created_at,coalesce(c.created_at,o.created_at)) at time zone 'UTC')::date)) AS days
 FROM organization_operators o
 LEFT JOIN ledger_accounts a ON a.operator_id=o.id AND a.owner_id=o.id AND a.purpose='procurement:atg' AND a.unit='ATG'
 LEFT JOIN atg_cutover c ON c.id='retail'
 WHERE o.kind<>'platform' AND o.id IN ?
 ), flows AS (
 SELECT i.*,coalesce(x.outflow,0) AS outflow FROM inventory i LEFT JOIN LATERAL (
 SELECT greatest(0,-sum(e.amount) FILTER(WHERE j.kind IN ('stock_sale','stock_supply_out','stock_supply_reversal_out','stock_gift','stock_compensation','stock_registration','external_wallet_credit','external_wallet_debit'))) AS outflow
 FROM ledger_entries e JOIN ledger_journal_identities k ON k.id=e.journal_id JOIN ledger_journals j ON j.id=k.id AND j.created_at=k.created_at
 WHERE e.account_id=i.account_id AND e.created_at>=? AND e.created_at<?) x ON true
 ) SELECT operator_id,balance,held,balance-held AS available,days,outflow,
 coalesce(trunc(7*outflow/nullif(days,0),18),0) AS threshold,
 balance=held OR (days>0 AND (balance-held)*days<7*outflow) AS low FROM flows ORDER BY operator_id`,
		day.Format("2006-01-02"), ids, day.AddDate(0, 0, -28), day).Scan(&rows).Error
	return rows, err
}
func (s *Service) Stock(ctx context.Context, tx *gorm.DB, operator string) (Stock, error) {
	rows, err := s.Stocks(ctx, tx, []string{operator}, time.Now())
	if err != nil {
		return Stock{}, err
	}
	if len(rows) == 0 {
		return Stock{}, organization.ErrNotFound
	}
	return rows[0], nil
}

// CheckStock processes threshold transitions only. The caller delivers the
// notification inside this same transaction. No heartbeat or empty job row.
func (s *Service) CheckStock(ctx context.Context, notify func(*gorm.DB, Stock) error) error {
	return s.checkStockAt(ctx, time.Now(), notify)
}
func (s *Service) checkStockAt(ctx context.Context, at time.Time, notify func(*gorm.DB, Stock) error) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ids []string
		if err := tx.Table("organization_operators").Where("kind<>'platform' AND lifecycle='active'").Pluck("id", &ids).Error; err != nil {
			return err
		}
		stocks, err := s.Stocks(ctx, tx, ids, at)
		if err != nil {
			return err
		}
		var active []string
		if err = tx.Table("atg_stock_alerts").Pluck("operator_id", &active).Error; err != nil {
			return err
		}
		open := map[string]bool{}
		for _, id := range active {
			open[id] = true
		}
		for _, st := range stocks {
			if open[st.OperatorID] == st.Low {
				continue
			}
			if !st.Low {
				if err = tx.Exec("DELETE FROM atg_stock_alerts WHERE operator_id=?", st.OperatorID).Error; err != nil {
					return err
				}
				continue
			}
			inserted := tx.Exec(`INSERT INTO atg_stock_alerts(operator_id,opened_at,available,threshold) VALUES(?,now(),?,?) ON CONFLICT DO NOTHING`, st.OperatorID, st.Available, st.Threshold)
			if inserted.Error != nil {
				return inserted.Error
			}
			if inserted.RowsAffected > 0 {
				if err = notify(tx, st); err != nil {
					return err
				}
			}
		}
		return nil
	})
}
