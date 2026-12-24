package operations

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

// The filters are independent: a model narrows calls, not cash receipts;
// currency narrows cash movements, not token usage.
type ReportFilter struct {
	SubjectID string `json:"subject_id,omitempty"`
	PoolID    string `json:"pool_id,omitempty"`
	ModelID   string `json:"model_id,omitempty"`
	Currency  string `json:"currency,omitempty"`
	Provider  string `json:"provider,omitempty"`
}

func (f ReportFilter) valid() bool {
	if f.SubjectID != "" && !validID(f.SubjectID) || len(f.ModelID) > 240 || len(f.PoolID) > 200 || len(f.Provider) > 200 {
		return false
	}
	if f.Currency != "" {
		if len(f.Currency) < 3 || len(f.Currency) > 8 {
			return false
		}
		for _, c := range f.Currency {
			if c < 'A' || c > 'Z' {
				return false
			}
		}
	}
	for _, s := range []string{f.PoolID, f.ModelID, f.Provider} {
		if strings.ContainsAny(s, "\n\r\x00") {
			return false
		}
	}
	return true
}

type ReportSubject struct {
	OperatorID string `json:"operator_id"`
	ParentID   string `json:"parent_id"`
	Kind       string `json:"kind"`
	Name       string `json:"name"`
}

type CallMetrics struct {
	Requests            int64          `json:"requests"`
	Successful          int64          `json:"successful"`
	Errors              int64          `json:"errors"`
	InFlight            int64          `json:"in_flight"`
	Unknown             int64          `json:"unknown"`
	BilledFailures      int64          `json:"billed_failures"`
	Estimated           int64          `json:"estimated"`
	Unmetered           int64          `json:"unmetered"`
	Partial             int64          `json:"partial"`
	ActiveCustomers     int64          `json:"active_customers"`
	SuccessfulCustomers int64          `json:"successful_customers"`
	ChargedATG          ledger.Decimal `json:"charged_atg" gorm:"column:charged_atg"`
	ShortfallATG        ledger.Decimal `json:"shortfall_atg" gorm:"column:shortfall_atg"`
	SuccessRate         *float64       `json:"success_rate" gorm:"-"`
}
type ModelPerformance struct {
	OperatorID  string            `json:"operator_id"`
	PoolID      string            `json:"pool_id"`
	PoolName    string            `json:"pool_name"`
	PoolNames   map[string]string `gorm:"serializer:json" json:"pool_names,omitempty"`
	ModelID     string            `json:"model_id"`
	ModelName   string            `json:"model_name"`
	Total       bool              `json:"-"`
	CallMetrics `gorm:"embedded"`
}
type Performance struct {
	ReportSubject   `gorm:"embedded"`
	CallMetrics     `gorm:"embedded"`
	Customers       int64          `json:"customers"`
	Balance         ledger.Decimal `json:"balance"`
	Stock           ledger.Decimal `json:"stock"`
	Held            ledger.Decimal `json:"held"`
	SoldATG         ledger.Decimal `json:"sold_atg" gorm:"column:sold_atg"`
	SuppliedATG     ledger.Decimal `json:"supplied_atg" gorm:"column:supplied_atg"`
	PurchasedATG    ledger.Decimal `json:"purchased_atg" gorm:"column:purchased_atg"`
	CommissionATG   ledger.Decimal `json:"commission_atg" gorm:"column:commission_atg"`
	GiftATG         ledger.Decimal `json:"gift_atg" gorm:"column:gift_atg"`
	CompensationATG ledger.Decimal `json:"compensation_atg" gorm:"column:compensation_atg"`
	ExternalATG     ledger.Decimal `json:"external_atg" gorm:"column:external_atg"`
	Money           []CurrencyFlow `json:"money" gorm:"-"`
}

type FinancialReport struct {
	From      time.Time          `json:"from"`
	To        time.Time          `json:"to"`
	AsOf      time.Time          `json:"as_of"`
	Subjects  []ReportSubject    `json:"subjects"`
	Self      Performance        `json:"self"`
	Operators []Performance      `json:"operators"`
	Models    []ModelPerformance `json:"models"`
	Movements []CashMovement     `json:"movements"`
	HasMore   bool               `json:"has_more"`
}

const reportScope = `WITH permitted AS (
 SELECT o.id,o.name,o.kind,o.parent_operator_id
 FROM organization_operators parent JOIN organization_operators o ON parent.kind='platform' OR o.id=parent.id
    OR (parent.kind='oem' AND o.kind='channel' AND o.parent_operator_id=parent.id)
 WHERE parent.id=@operator
), scope AS (SELECT * FROM permitted WHERE @subject = '' OR id=nullif(@subject,'')::uuid) `

func (s *Service) FinancialReport(ctx context.Context, actor, operator string, from, to time.Time, filter ReportFilter, offset int) (FinancialReport, error) {
	var out FinancialReport
	if !validID(operator) || from.IsZero() || !to.After(from) || to.Sub(from) > 366*24*time.Hour || !filter.valid() || offset < 0 || offset > 1000000 {
		return out, ErrInvalid
	}
	source, ok := s.Source.(interface {
		FinancialReport(context.Context, *gorm.DB, string, time.Time, time.Time, ReportFilter, int, int) (FinancialReport, error)
	})
	if !ok {
		return out, ErrNotReady
	}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.require(ctx, tx, actor, operator, "reports.view"); err != nil {
			return err
		}
		var err error
		out, err = source.FinancialReport(ctx, tx, operator, from.UTC(), to.UTC(), filter, offset, 30)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return out, err
}

func (d DomainSource) FinancialReport(ctx context.Context, t *gorm.DB, op string, from, to time.Time, filter ReportFilter, offset, limit int) (FinancialReport, error) {
	return d.FinancialPage(ctx, t, op, from, to, filter, offset, limit, nil)
}
func (d DomainSource) FinancialPage(ctx context.Context, t *gorm.DB, op string, from, to time.Time, filter ReportFilter, offset, limit int, before *CashMovement) (FinancialReport, error) {
	r := FinancialReport{From: from, To: to, Operators: []Performance{}, Models: []ModelPerformance{}, Movements: []CashMovement{}}
	if t == nil || !validID(op) || !to.After(from) || !filter.valid() || offset < 0 || limit < 1 || limit > 100000 {
		return r, ErrInvalid
	}
	t = t.WithContext(ctx)
	args := map[string]any{"operator": op, "subject": filter.SubjectID, "currency": filter.Currency, "provider": filter.Provider, "pool": filter.PoolID, "model": filter.ModelID, "start": from, "end": to, "limit": limit + 1, "offset": offset}
	if err := t.Raw("SELECT transaction_timestamp()").Row().Scan(&r.AsOf); err != nil {
		return r, err
	}
	if err := t.Raw(reportScope+` SELECT id operator_id,coalesce(parent_operator_id::text,'') parent_id,kind,name FROM permitted ORDER BY name,id`, args).Scan(&r.Subjects).Error; err != nil {
		return r, err
	}
	target := op
	if filter.SubjectID != "" {
		target = filter.SubjectID
	}
	found := false
	for _, s := range r.Subjects {
		if s.OperatorID == target {
			found = true
			if filter.Provider != "" && s.Kind != "platform" {
				return r, ErrForbidden
			}
		}
	}
	if !found {
		return r, ErrForbidden
	}
	var rows []Performance
	if err := t.Raw(reportScope+tokenReport, args).Scan(&rows).Error; err != nil {
		return r, err
	}
	byID := map[string]*Performance{}
	for i := range rows {
		rows[i].Money = []CurrencyFlow{}
		byID[rows[i].OperatorID] = &rows[i]
	}
	var calls []ModelPerformance
	if err := t.Raw(reportScope+callReport, args).Scan(&calls).Error; err != nil {
		return r, err
	}
	for _, v := range calls {
		if n := v.Errors + v.Successful; n != 0 {
			rate := float64(v.Successful) / float64(n)
			v.SuccessRate = &rate
		}
		if v.Total {
			byID[v.OperatorID].CallMetrics = v.CallMetrics
		} else {
			r.Models = append(r.Models, v)
		}
	}
	var money []CurrencyFlow
	if err := t.Raw(reportScope+movements+currencyReport, args).Scan(&money).Error; err != nil {
		return r, err
	}
	for _, v := range money {
		p := byID[v.OperatorID]
		p.Money = append(p.Money, v)
	}
	seek := ""
	if before != nil {
		args["at"], args["party"], args["kind"], args["id"] = before.AppliedAt, before.OperatorID, before.Kind, before.ID
		seek = " WHERE applied_at<@at OR (applied_at=@at AND (operator_id,kind,id)>(@party,@kind,@id)) "
	}
	if err := t.Raw(reportScope+movements+"SELECT * FROM movements "+seek+` ORDER BY applied_at DESC,operator_id,kind,id LIMIT @limit OFFSET @offset`, args).Scan(&r.Movements).Error; err != nil {
		return r, err
	}
	if len(r.Movements) > limit {
		r.HasMore = true
		r.Movements = r.Movements[:limit]
	}
	for _, p := range rows {
		if p.OperatorID == target {
			r.Self = p
		} else {
			r.Operators = append(r.Operators, p)
		}
	}
	if r.Self.OperatorID == "" {
		return r, ErrForbidden
	}
	return r, nil
}

// CallSummary returns no financial movements, customer identifiers or
// subsidiary data even when the same person has additional responsibilities.
func CallSummary(ctx context.Context, t *gorm.DB, op string, from, to time.Time, filter ReportFilter) (CallMetrics, error) {
	if !filter.valid() || !validID(op) || from.IsZero() || !to.After(from) || to.Sub(from) > 366*24*time.Hour {
		return CallMetrics{}, ErrInvalid
	}
	var rows []ModelPerformance
	args := map[string]any{"operator": op, "start": from, "end": to, "pool": filter.PoolID, "model": filter.ModelID}
	err := t.WithContext(ctx).Raw("WITH scope AS (SELECT id FROM organization_operators WHERE id=@operator) "+callReport, args).Scan(&rows).Error
	for _, row := range rows {
		if row.Total {
			return row.CallMetrics, err
		}
	}
	return CallMetrics{}, err
}

const netSupplies = ` SELECT supplier_id,buyer_id,quantity FROM atg_supplies WHERE received_at>=@start AND received_at<@end
 UNION ALL SELECT supplier_id,buyer_id,-quantity FROM atg_supplies WHERE reversed_at>=@start AND reversed_at<@end`

// Business transfers have two parties and are never counted as retail sales.
// Reversals enter the period in which they were actually recorded.
const tokenReport = `,sales AS(
 SELECT operator_id,sum(quantity) sold,sum(commission_atg) commission FROM atg_orders
 WHERE operator_id IN(SELECT id FROM scope) AND completed_at>=@start AND completed_at<@end GROUP BY 1
), stock_changes AS (
` + netSupplies + `
), issued AS(
 SELECT a.operator_id,-sum(e.amount) FILTER(WHERE j.kind IN ('stock_gift','stock_registration')) gift,
 -sum(e.amount) FILTER(WHERE j.kind='stock_compensation') compensation,
 -sum(e.amount) FILTER(WHERE j.kind IN('external_wallet_credit','external_wallet_debit')) external
 FROM ledger_accounts a JOIN ledger_entries e ON e.account_id=a.id JOIN ledger_journal_identities k ON k.id=e.journal_id
 JOIN ledger_journals j ON j.id=k.id AND j.created_at=k.created_at
 WHERE a.operator_id IN (SELECT id FROM scope) AND a.purpose='procurement:atg' AND a.operator_id=a.owner_id
 AND e.created_at>=@start AND e.created_at<@end GROUP BY 1
)
SELECT o.id operator_id,coalesce(o.parent_operator_id::text,'') parent_id,o.kind,o.name,
 (SELECT count(*) FROM organization_service_ownerships os WHERE os.operator_id=o.id AND os.ended_at IS NULL) customers,
 coalesce(b.balance,0) balance,coalesce(b.balance-b.held,0) stock,coalesce(b.held,0) held,
 coalesce(s.sold,0) sold_atg,coalesce(s.commission,0) commission_atg,
 coalesce((SELECT sum(quantity) FROM stock_changes WHERE supplier_id=o.id),0) supplied_atg,
 coalesce((SELECT sum(quantity) FROM stock_changes WHERE buyer_id=o.id),0) purchased_atg,
 coalesce(i.gift,0) gift_atg,coalesce(i.compensation,0) compensation_atg,coalesce(i.external,0) external_atg
 FROM scope o LEFT JOIN ledger_accounts b ON b.operator_id=o.id AND b.owner_id=o.id AND b.unit='ATG' AND b.purpose='procurement:atg'
 LEFT JOIN sales s ON s.operator_id=o.id LEFT JOIN issued i ON i.operator_id=o.id ORDER BY o.kind DESC,o.name,o.id`

// Group the customer request once, irrespective of the number of route
// attempts. Pool binding is immutable on a Key, even after it is disabled.
const callReport = `, calls AS(
 SELECT r.operator_id,r.model_id,coalesce(nullif(k.pool_id,''),m.pool_id,'') pool_id,
 coalesce(nullif(r.model_call_name,''),m.call_name,r.model_id) model_name,
 r.customer_id,r.status,r.reason,r.charged_atg-r.corrected_charged_atg charged,r.merchant_shortfall,
 coalesce(r.settlement->'usage'->'omitted','[]'::jsonb)<>'[]'::jsonb partial
 FROM usage_requests r LEFT JOIN usage_keys k ON k.id=r.key_id AND k.customer_id=r.customer_id
 LEFT JOIN tokenhub_public_models m ON m.id=r.model_id
 WHERE r.operator_id IN(SELECT id FROM scope) AND r.accepted_at>=@start AND r.accepted_at<@end
 AND (@model = '' OR r.model_id=@model) AND (@pool = '' OR coalesce(nullif(k.pool_id,''),m.pool_id)=@pool)
), metrics AS (
 SELECT c.operator_id,c.pool_id,c.model_id,min(c.model_name) model_name,
 GROUPING(c.model_id)=1 total,count(*) requests,
 count(*) FILTER(WHERE status='completed') successful,count(*) FILTER(WHERE status='failed') errors,
 count(*) FILTER(WHERE status='failed' AND charged>0) billed_failures,
 count(*) FILTER(WHERE status IN('accepted','executing','awaiting_usage','submitted')) in_flight,
 count(*) FILTER(WHERE status IN ('cancelled','free')) unknown,
 count(*) FILTER(WHERE reason='estimated_usage') estimated,
 count(*) FILTER(WHERE reason IN('usage_unavailable','usage_unverified_before_deadline')) unmetered,
 count(*) FILTER(WHERE partial) partial,count(DISTINCT c.customer_id) active_customers,
 count(DISTINCT c.customer_id) FILTER(WHERE status='completed') successful_customers,
 coalesce(sum(charged),0) charged_atg,coalesce(sum(merchant_shortfall),0) shortfall_atg
 FROM calls c GROUP BY GROUPING SETS ((c.operator_id),(c.operator_id,c.pool_id,c.model_id))
)
 SELECT m.*,p.name AS pool_name,p.names AS pool_names FROM metrics m
 LEFT JOIN tokenhub_model_pools p ON p.id=m.pool_id ORDER BY m.requests DESC,1,2,3`

// Provider narrows only money movements, not the customer, stock and usage
// sections in the same export. Recheck the entire set of exported operators.
const reportScopeHash = `coalesce(encode(sha256(convert_to(string_agg(id::text,',' ORDER BY id),'UTF8')),'hex'),'')`

func reportAccess(tx *gorm.DB, op string, filter ReportFilter) (string, error) {
	var scope string
	if !filter.valid() {
		return "", ErrInvalid
	}
	if err := tx.Raw(reportScope+` SELECT `+reportScopeHash+`
 FROM scope WHERE @provider = '' OR EXISTS (SELECT 1 FROM scope WHERE kind='platform')`, map[string]any{"operator": op, "subject": filter.SubjectID, "provider": filter.Provider}).Row().Scan(&scope); err != nil {
		return "", err
	}
	if scope == "" {
		return "", ErrForbidden
	}
	return scope, nil
}

type StockSummary struct {
	OperatorID string         `json:"operator_id"`
	Kind       string         `json:"kind"`
	Name       string         `json:"name"`
	Stock      ledger.Decimal `json:"stock"`
	Held       ledger.Decimal `json:"held"`
	Purchased  ledger.Decimal `json:"purchased_atg"`
	Active     bool           `json:"active"`
}

// DirectInventory is deliberately limited to one relationship level. A platform
// can drill into indirect channels through reports, but never supplies them here.
func DirectInventory(tx *gorm.DB, operator string, from, to time.Time) ([]StockSummary, error) {
	rows := []StockSummary{}
	err := tx.Raw(`WITH changes AS (`+netSupplies+`), net AS (
        SELECT buyer_id,sum(quantity) purchased FROM changes WHERE supplier_id=@operator GROUP BY 1
    )
    SELECT o.id AS operator_id,o.kind,o.name,coalesce(a.balance-a.held,0) stock,coalesce(a.held,0) held,
        coalesce(n.purchased,0) purchased,o.lifecycle='active' AS active
    FROM organization_operators o
    LEFT JOIN ledger_accounts a ON a.operator_id=o.id AND a.owner_id=o.id AND a.purpose='procurement:atg' AND a.unit='ATG'
    LEFT JOIN net n ON n.buyer_id=o.id
    WHERE o.parent_operator_id=@operator AND (o.lifecycle='active' OR n.buyer_id IS NOT NULL)
    ORDER BY stock,o.name,o.id`, map[string]any{"operator": operator, "start": from, "end": to}).Scan(&rows).Error
	return rows, err
}
