package portal

import (
	"errors"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

// Explicit projections. No credential, checkout URL or payment destination
// belongs in historical statements. Keep amounts in their recorded units.
type historicalOrder struct {
	ID          string         `json:"id,omitempty"`
	Kind        string         `json:"kind,omitempty"`
	Name        string         `json:"name,omitempty"`
	Seller      string         `json:"seller,omitempty"`
	Status      string         `json:"status,omitempty"`
	Amount      ledger.Decimal `json:"amount"`
	Currency    string         `json:"currency,omitempty"`
	Quantity    ledger.Decimal `json:"quantity"`
	BonusATG    ledger.Decimal `json:"bonus_atg"`
	CreatedAt   time.Time      `json:"created_at"`
	CompletedAt *time.Time     `json:"completed_at,omitempty"`
	ClosedAt    *time.Time     `json:"closed_at,omitempty"`
	ExpiresAt   *time.Time     `json:"expires_at,omitempty"`
	Terms       string         `json:"terms,omitempty"`
	TermsRef    string         `json:"terms_ref,omitempty"`
	ContractID  string         `json:"contract_id,omitempty"`
}

type historyFact struct {
	ID          string          `json:"id,omitempty"`
	Kind        string          `json:"kind,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	OccurredAt  *time.Time      `json:"occurred_at,omitempty"`
	OrderID     string          `json:"order_id,omitempty"`
	ParentRef   string          `json:"parent_ref,omitempty"`
	ReceiptID   string          `json:"receipt_id,omitempty"`
	Status      string          `json:"status,omitempty"`
	Reference   string          `json:"reference,omitempty"`
	EvidenceRef string          `json:"evidence_ref,omitempty"`
	Currency    string          `json:"currency,omitempty"`
	Amount      *ledger.Decimal `json:"amount,omitempty"`
	Quantity    *ledger.Decimal `json:"quantity,omitempty"`
	Basis       *ledger.Decimal `json:"basis,omitempty"`
	Rate        *ledger.Decimal `json:"rate,omitempty"`
	Fee         *ledger.Decimal `json:"fee,omitempty"`
	Reversed    *ledger.Decimal `json:"reversed,omitempty"`
}

func (a *Application) customerATGHistory(c *gin.Context) {
	_, id := atgParties(c)
	a.historyPage(c, c.DefaultQuery("view", "orders"), "", id, false)
}

func (a *Application) staffATGHistory(c *gin.Context) {
	view := c.DefaultQuery("view", "orders")
	resource := map[string]string{"orders": "orders", "incoming": "procurement", "commissions": "commissions", "payouts": "withdrawals", "events": "ledger", "receipts": "payments"}[view]
	if resource == "" {
		handleError(c, atg.ErrInvalid)
		return
	}
	op, actor, ok := a.staffScope(c, resource)
	if !ok {
		return
	}
	finance := view == "receipts" || view == "events" || view == "orders" && a.Organization.RequirePermission(c.Request.Context(), nil, actor, op.ID, "payments.manage") == nil
	a.historyPage(c, view, op.ID, "", finance)
}

func (a *Application) historyPage(c *gin.Context, view, op, customer string, finance bool) {
	db := a.DB.WithContext(c.Request.Context())
	record := strings.TrimSpace(c.Query("record"))
	if record != "" {
		if _, err := uuid.Parse(record); err != nil {
			handleError(c, atg.ErrInvalid)
			return
		}
	}
	scope := func(q *gorm.DB) *gorm.DB {
		if customer != "" {
			return q.Where("customer_id=?", customer)
		}
		if view == "incoming" {
			return q.Where("buyer_id=?", op)
		}
		return q.Where("operator_id=?", op)
	}
	switch view {
	case "orders", "incoming":
		if customer != "" && view == "incoming" {
			handleError(c, atg.ErrInvalid)
			return
		}
		q := scope(db.Table("history_orders")).Select(historicalOrdersSQL)
		if record == "" {
			atgPage[historicalOrder](c, q, nil)
			return
		}
		var order historicalOrder
		if err := q.Where("id=?", record).Take(&order).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				fail(c, 404, "not_found", "订单不存在", false)
				return
			}
			handleError(c, err)
			return
		}
		facts, err := orderTimeline(db, order, op, customer, finance)
		if err != nil {
			handleError(c, err)
			return
		}
		c.JSON(200, gin.H{"order": order, "facts": facts})
	case "commissions":
		q := scope(db.Table("history_commissions")).Select(historicalCommissionSQL)
		if record != "" {
			q = q.Where("order_id=? OR entry_id=? OR event_id=?", record, record, record)
		}
		atgPage[historyFact](c, q, nil)
	case "payouts", "events":
		if view == "events" && !finance {
			handleError(c, atg.ErrInvalid)
			return
		}
		q := scope(db.Table("history_events")).Where("kind<>'notification_preference'")
		fields := historicalEventSQL
		if view == "payouts" {
			q = q.Where("kind='withdrawal'")
		}
		if customer == "" {
			fields += ",reference,evidence_ref"
		}
		if record != "" {
			q = q.Where("source_key=? OR order_id=? OR receipt_id=? OR parent_ref=?", record, record, record, record)
		}
		atgPage[historyFact](c, q.Select(fields), nil)
	case "receipts":
		if !finance {
			handleError(c, atg.ErrInvalid)
			return
		}
		q := scope(db.Table("history_receipts")).Select(historicalReceiptSQL)
		if record != "" {
			q = q.Where("id=? OR verified_order_id=?", record, record)
		}
		atgPage[historyFact](c, q, nil)
	default:
		handleError(c, atg.ErrInvalid)
	}
}

// One payment can cover several orders. Show a buyer only their allocation,
// not a shared receipt total, other payers, staff notes or payment proof.
func orderTimeline(db *gorm.DB, order historicalOrder, op, customer string, finance bool) ([]historyFact, error) {
	facts := []historyFact{}
	query := `SELECT a.id::text AS id,'allocation' AS kind,a.amount,?::text AS currency,r.paid_at AS occurred_at,
 a.created_at,NULL::text AS status,a.receipt_id,NULL::text AS parent_ref,NULL::text AS reference,NULL::text AS evidence_ref,NULL::numeric AS fee
 FROM history_allocations a JOIN history_receipts r ON r.id=a.receipt_id WHERE a.order_id=?`
	args := []any{order.Currency, order.ID}
	if finance {
		query += ` UNION ALL SELECT id::text,'receipt',amount,currency,paid_at,registered_at,fee_status,id,NULL,reference,proof_ref,recipient_fee
 FROM history_receipts r WHERE operator_id=? AND (verified_order_id=? OR EXISTS(SELECT FROM history_allocations WHERE receipt_id=r.id AND order_id=?))
 UNION ALL SELECT source_ref,'channel_'||kind,NULL,NULL,observed_at,recorded_at,coalesce(nullif(terminal_status,''),status),NULL,NULL,channel_ref,review_ref,NULL
 FROM history_channels WHERE order_ref=? AND operator_ref=?
 UNION ALL SELECT source_key,kind,amount,currency,occurred_at,created_at,status,receipt_id,parent_ref,reference,evidence_ref,NULL
 FROM history_events WHERE operator_id=? AND order_id=?`
		args = append(args, op, order.ID, order.ID, order.ID, op, op, order.ID)
	} else if customer != "" {
		query += ` UNION ALL SELECT source_key,kind,amount,currency,occurred_at,created_at,status,receipt_id,parent_ref,NULL,NULL,NULL
 FROM history_events WHERE order_id=? AND customer_id=? AND kind IN('case','refund_leg','refund_payment','refund_closure','wallet_refund')`
		args = append(args, order.ID, customer)
	}
	err := db.Raw(query+" ORDER BY created_at,id", args...).Scan(&facts).Error
	return facts, err
}

const (
	historicalOrdersSQL = `id,kind,name,status,amount,currency,paid_atg+bonus_atg AS quantity,bonus_atg,created_at,completed_at,closed_at,expires_at,terms,terms_ref,contract_id,
    (SELECT name FROM organization_operators WHERE id=history_orders.operator_id) AS seller`
	historicalCommissionSQL = `coalesce(entry_id::text,event_id::text||'/'||hop) AS id,
   'commission' AS kind,event_id AS parent_ref,order_id,amount,currency,basis,rate,reversed,status,confirmed_at AS occurred_at,created_at`
	historicalEventSQL   = "source_key AS id,kind,created_at,status,currency,amount,quantity,occurred_at,order_id,receipt_id,parent_ref"
	historicalReceiptSQL = "id,'receipt' AS kind,registered_at AS created_at,paid_at AS occurred_at,amount,currency,reference,proof_ref AS evidence_ref,recipient_fee AS fee,fee_status AS status,verified_order_id AS order_id"
)
