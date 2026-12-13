package operations

import (
	"context"
	"database/sql"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

type CurrencyFlow struct {
	OperatorID string         `json:"-"`
	Currency   string         `json:"currency"`
	Income     ledger.Decimal `json:"income"`
	Purchases  ledger.Decimal `json:"purchases"`
	Payouts    ledger.Decimal `json:"payouts"`
	Cost       ledger.Decimal `json:"cost"`
	Entries    int64          `json:"cost_entries"`
}

type Performance struct {
	OperatorID    string         `json:"operator_id"`
	ParentID      string         `json:"parent_id"`
	Kind          string         `json:"kind"`
	Name          string         `json:"name"`
	Customers     int64          `json:"customers"`
	Stock         ledger.Decimal `json:"stock"`
	Held          ledger.Decimal `json:"held"`
	SoldATG       ledger.Decimal `json:"sold_atg" gorm:"column:sold_atg"`
	SuppliedATG   ledger.Decimal `json:"supplied_atg" gorm:"column:supplied_atg"`
	CommissionATG ledger.Decimal `json:"commission_atg" gorm:"column:commission_atg"`
	GiftATG       ledger.Decimal `json:"gift_atg" gorm:"column:gift_atg"`
	ExternalATG   ledger.Decimal `json:"external_atg" gorm:"column:external_atg"`
	ChargedATG    ledger.Decimal `json:"charged_atg" gorm:"column:charged_atg"`
	Requests      int64          `json:"requests"`
	Errors        int64          `json:"errors"`
	Estimated     int64          `json:"estimated"`
	Unmetered     int64          `json:"unmetered"`
	Money         []CurrencyFlow `json:"money" gorm:"-"`
}

type FinancialReport struct {
	From      time.Time     `json:"from"`
	To        time.Time     `json:"to"`
	Self      Performance   `json:"self"`
	Operators []Performance `json:"operators"`
}

func (s *Service) FinancialReport(ctx context.Context, actor, operator string, from, to time.Time) (FinancialReport, error) {
	var out FinancialReport
	if !validID(operator) || from.IsZero() || !to.After(from) || to.Sub(from) > 366*24*time.Hour {
		return out, ErrInvalid
	}
	source, ok := s.Source.(interface {
		FinancialReport(context.Context, *gorm.DB, string, time.Time, time.Time) (FinancialReport, error)
	})
	if !ok {
		return out, ErrNotReady
	}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.require(ctx, tx, actor, operator, "reports.view"); err != nil {
			return err
		}
		var err error
		out, err = source.FinancialReport(ctx, tx, operator, from.UTC(), to.UTC())
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return out, err
}

// Show direct operations separately so a transfer is never counted as both
// a wholesale sale and a downstream retail receipt of the same operator.
func (d DomainSource) FinancialReport(ctx context.Context, t *gorm.DB, op string, from, to time.Time) (FinancialReport, error) {
	r := FinancialReport{From: from, To: to, Operators: []Performance{}}
	if t == nil || !validID(op) || !to.After(from) {
		return r, ErrInvalid
	}
	t = t.WithContext(ctx)
	args := map[string]any{"op": op, "start": from, "end": to}
	const scope = `WITH scope AS (
 SELECT o.id,o.name,o.kind,o.parent_operator_id
 FROM organization_operators current_op JOIN organization_operators o ON current_op.kind='platform' OR o.id=current_op.id OR o.parent_operator_id=current_op.id
 WHERE current_op.id=@op)`
	var rows []Performance
	err := t.Raw(scope+`, sales AS(
 SELECT operator_id,sum(quantity) sold,sum(commission_atg) commissions FROM atg_orders WHERE operator_id IN (SELECT id FROM scope) AND status='completed' AND completed_at>=@start AND completed_at<@end GROUP BY 1
 ),supplies AS(
 SELECT supplier_id,sum(quantity) supplied FROM atg_supplies WHERE supplier_id IN (SELECT id FROM scope) AND reversed_at IS NULL AND received_at>=@start AND received_at<@end GROUP BY 1
 ), calls AS(
 SELECT operator_id,count(*) requests,count(*) FILTER(WHERE status IN ('failed','rejected')) errors,
 count(*) FILTER(WHERE reason='estimated_usage') estimated,count(*) FILTER(WHERE reason='usage_unavailable') unmetered,
 sum(charged_atg-corrected_charged_atg) charged FROM usage_requests WHERE operator_id IN (SELECT id FROM scope) AND accepted_at>=@start AND accepted_at<@end GROUP BY 1
 ), issued AS(
 SELECT a.operator_id,-sum(e.amount) FILTER(WHERE j.kind IN ('stock_gift','stock_compensation','stock_registration')) gifts,
 -sum(e.amount) FILTER(WHERE j.kind IN ('external_wallet_credit','external_wallet_debit')) allocations
 FROM ledger_accounts a JOIN ledger_entries e ON e.account_id=a.id JOIN ledger_journals j ON j.id=e.journal_id
 WHERE a.operator_id IN (SELECT id FROM scope) AND a.purpose='procurement:atg' AND a.operator_id=a.owner_id AND e.created_at>=@start AND e.created_at<@end GROUP BY 1
 )
 SELECT o.id operator_id,coalesce(o.parent_operator_id::text,'') parent_id,o.kind,o.name,
 (SELECT count(*) FROM organization_service_ownerships os WHERE os.operator_id=o.id AND os.ended_at IS NULL) customers,
 coalesce(b.balance-b.held,0) stock,coalesce(b.held,0) held,coalesce(s.sold,0) sold_atg,coalesce(s.commissions,0) commission_atg,coalesce(w.supplied,0) supplied_atg,
 coalesce(i.gifts,0) gift_atg,coalesce(i.allocations,0) external_atg, coalesce(c.requests,0) requests, coalesce(c.errors,0) errors,
 coalesce(c.estimated,0) estimated,coalesce(c.unmetered,0) unmetered,coalesce(c.charged,0) charged_atg
 FROM scope o LEFT JOIN ledger_accounts b ON b.operator_id=o.id AND b.owner_id=o.id AND b.unit='ATG' AND b.purpose='procurement:atg'
 LEFT JOIN sales s ON s.operator_id=o.id LEFT JOIN supplies w ON w.supplier_id=o.id LEFT JOIN calls c ON c.operator_id=o.id LEFT JOIN issued i ON i.operator_id=o.id
 ORDER BY o.kind DESC,o.name,o.id`, args).Scan(&rows).Error
	if err != nil {
		return r, err
	}
	// Assign an entire supplier bill to the period containing the last instant
	// of its service interval. Never prorate, estimate, or sum across currencies.
	var flows []CurrencyFlow
	err = t.Raw(scope+`, movements AS(
 SELECT operator_id,currency,amount income,0 purchases,0 payouts,0 cost,0 entries FROM atg_orders WHERE operator_id IN (SELECT id FROM scope) AND status='completed' AND completed_at>=@start AND completed_at<@end
 UNION ALL SELECT supplier_id,currency,amount,0,0,0,0 FROM atg_supplies WHERE supplier_id IN (SELECT id FROM scope) AND reversed_at IS NULL AND received_at>=@start AND received_at<@end
 UNION ALL SELECT buyer_id,currency,0,amount,0,0,0 FROM atg_supplies WHERE buyer_id IN (SELECT id FROM scope) AND reversed_at IS NULL AND received_at>=@start AND received_at<@end
 UNION ALL SELECT operator_id,currency,0,0,amount,0,0 FROM atg_payouts WHERE operator_id IN (SELECT id FROM scope) AND status='paid' AND completed_at>=@start AND completed_at<@end
 UNION ALL SELECT s.id,b.currency,0,0,0,b.amount,1 FROM scope s CROSS JOIN model_actual_costs b WHERE s.kind='platform' AND b.ends_at>@start AND b.ends_at<=@end
 ) SELECT operator_id,currency,sum(income) income,sum(purchases) purchases,sum(payouts) payouts,sum(cost) cost,sum(entries) entries FROM movements GROUP BY 1,2 ORDER BY 1,2`, args).Scan(&flows).Error
	if err != nil {
		return r, err
	}
	byOp := make(map[string][]CurrencyFlow)
	for _, v := range flows {
		byOp[v.OperatorID] = append(byOp[v.OperatorID], v)
	}
	for _, v := range rows {
		v.Money = append([]CurrencyFlow{}, byOp[v.OperatorID]...)
		if v.OperatorID == op {
			r.Self = v
		} else {
			r.Operators = append(r.Operators, v)
		}
	}
	if r.Self.OperatorID == "" {
		return r, ErrForbidden
	}
	return r, nil
}
