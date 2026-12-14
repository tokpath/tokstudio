package ledger

import (
	"context"
	"time"

	"gorm.io/gorm"
)

// CreditMovements is scoped to the authenticated customer across service
// transfers. Customer IDs are stable even if the serving organization changes.
type MovementFilter struct {
	Wallet, Direction, EntryID string
}

type CreditMovement struct {
	ID           string    `json:"id"`
	JournalID    string    `json:"journal_id"`
	Kind         string    `json:"kind"`
	Wallet       string    `json:"wallet"`
	Amount       Decimal   `json:"amount_atg"`
	BalanceAfter Decimal   `json:"balance_after_atg"`
	OrderID      string    `json:"order_id,omitempty"`
	RequestID    string    `json:"request_id,omitempty"`
	Historical   bool      `json:"historical"`
	CreatedAt    time.Time `json:"created_at"`
}

func (s *Service) CreditMovements(ctx context.Context, tx *gorm.DB, customer string, before *time.Time, beforeID string, filter MovementFilter, limit int) ([]CreditMovement, error) {
	if !validPortalScope(customer, filter.EntryID) || !validPortalScope(customer, beforeID) || limit < 1 || limit > 100 {
		return nil, ErrScope
	}
	var rows []CreditMovement
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		purposes := []string{OrdinaryATGAccountPurpose, ExternalATGAccountPurpose}
		switch filter.Wallet {
		case "ordinary_atg":
			purposes = purposes[:1]
		case "external_atg":
			purposes = purposes[1:]
		case "":
		default:
			return ErrScope
		}
		q := t.Table("ledger_entries e").Joins("JOIN ledger_accounts a ON a.id=e.account_id").
			Where("a.owner_id=? AND a.unit='ATG' AND a.purpose IN ?", customer, purposes).
			Select("e.id,e.journal_id,e.created_at,e.amount,e.balance_after,e.legacy_credit,a.purpose,a.owner_id")
		if filter.EntryID != "" {
			q = q.Where("e.id=?", filter.EntryID)
		}
		switch filter.Direction {
		case "in":
			q = q.Where("e.amount>0")
		case "out":
			q = q.Where("e.amount<0")
		case "":
		default:
			return ErrScope
		}
		if before != nil {
			q = q.Where("(e.created_at,e.id)<(?,?::uuid)", before.UTC(), beforeID)
		}
		q = q.Order("e.created_at DESC,e.id DESC").Limit(limit)
		return t.Table("(?) AS a", q).Joins("JOIN ledger_journal_identities k ON k.id=a.journal_id JOIN ledger_journals j ON j.id=k.id AND j.created_at=k.created_at").
			Select(`a.id,a.journal_id,a.created_at,a.amount,a.balance_after, a.legacy_credit IS NOT NULL AS historical,
    CASE WHEN a.purpose='customer:atg:external' THEN 'external_atg' ELSE 'ordinary_atg' END wallet,
    CASE WHEN j.kind='grant' THEN COALESCE(a.legacy_credit->>'kind','grant') ELSE replace(j.kind,'credit:','') END kind,
    CASE WHEN j.kind='credit:paid' THEN j.source_id WHEN j.kind='grant' THEN COALESCE(a.legacy_credit->>'order_id','') ELSE '' END order_id,
    CASE WHEN j.kind='usage' AND j.business_key LIKE 'usage:%' THEN substr(j.business_key,7)
      WHEN j.kind='credit:usage_correction' THEN j.source_id
      WHEN j.kind='external_usage_reversal' THEN (SELECT w.model_request_id::text FROM ledger_external_wallet_identities i
        JOIN ledger_external_wallet_entries w USING(entry_id,created_at) WHERE i.entry_id=j.source_id::uuid AND w.customer_id=a.owner_id)
      ELSE '' END request_id`).Order("a.created_at DESC,a.id DESC").Scan(&rows).Error
	})
	return rows, err
}
