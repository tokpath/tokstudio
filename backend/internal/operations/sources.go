package operations

import (
	"context"
	"encoding/json"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
	"time"
)

type ExportQuery struct {
	// Set by the authenticated entry point. Clients may narrow a request
	// export with filter.subject_id, but cannot select a grant.
	Locale       string       `json:"-"`
	RequestScope string       `json:"-"`
	Filter       ReportFilter `json:"filter"`
	Kind         string       `json:"kind"`
	From         time.Time    `json:"from"`
	To           time.Time    `json:"to"`
}
type Source interface {
	Metrics(context.Context, *gorm.DB, string, time.Time) (map[string]ledger.Decimal, error)
	Export(context.Context, *gorm.DB, string, ExportQuery) ([]json.RawMessage, error)
}
type ResultRetention interface {
	PurgeExpiredResults(context.Context, time.Time, int) (int64, error)
}

type DomainSource struct {
	Ledger *ledger.Service
	Usage  *usage.Service
}

func (d DomainSource) ready() error {
	if d.Ledger == nil || d.Usage == nil {
		return ErrNotReady
	}
	return nil
}
func (d DomainSource) Metrics(ctx context.Context, tx *gorm.DB, operator string, at time.Time) (map[string]ledger.Decimal, error) {
	if e := d.ready(); e != nil {
		return nil, e
	}
	out, err := d.RiskMetrics(ctx, tx, operator, at)
	if err != nil {
		return nil, err
	}
	var stats struct {
		Requests, Anomalies, Pending, Failed int64
		Charged                              ledger.Decimal
	}
	from := time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)
	err = tx.WithContext(ctx).Raw(`SELECT count(*) requests, count(*) FILTER(WHERE `+usage.MeteringExceptionSQL+`) anomalies,
 count(*) FILTER(WHERE status='failed') failed,
 count(*) FILTER(WHERE status='awaiting_usage') pending,coalesce(sum(charged_atg-corrected_charged_atg),0) charged
 FROM usage_requests r WHERE (operator_id=? OR EXISTS(SELECT 1 FROM organization_operators WHERE id=? AND kind='platform')) AND accepted_at>=? AND accepted_at<?`, operator, operator, from, at).Scan(&stats).Error
	if err != nil {
		return nil, err
	}
	out["month_requests"] = ledger.FromInt64(stats.Requests)
	out["month_charged_atg"] = stats.Charged
	out["usage_estimates"] = ledger.FromInt64(stats.Anomalies)
	out["pending_usage"] = ledger.FromInt64(stats.Pending)
	out["failed_requests"] = ledger.FromInt64(stats.Failed)
	return out, nil
}

func (d DomainSource) RiskMetrics(ctx context.Context, tx *gorm.DB, operator string, at time.Time) (map[string]ledger.Decimal, error) {
	var stock struct{ Balance, Held ledger.Decimal }
	if err := tx.WithContext(ctx).Table("ledger_accounts").Select("balance,held").Where("operator_id=? AND owner_id=? AND purpose='procurement:atg' AND unit='ATG'", operator, operator).Limit(1).Find(&stock).Error; err != nil {
		return nil, err
	}
	return map[string]ledger.Decimal{"stock_atg": stock.Balance.Sub(stock.Held), "stock_held_atg": stock.Held}, nil
}

func jsonRows[T any](rows []T) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, 0, len(rows))
	for _, r := range rows {
		b, e := json.Marshal(r)
		if e != nil {
			return nil, e
		}
		out = append(out, b)
	}
	return out, nil
}
func (d DomainSource) Export(ctx context.Context, tx *gorm.DB, operator string, q ExportQuery) ([]json.RawMessage, error) {
	if e := d.ready(); e != nil {
		return nil, e
	}
	switch q.Kind {
	case "ledger":
		rows, e := d.Ledger.OperationalEntries(ctx, tx, operator, "", q.From, q.To, MaxExportRows+1)
		if e != nil {
			return nil, e
		}
		return jsonRows(rows)
	case "requests":
		rows, e := d.Usage.ExportRequests(ctx, tx, operator, q.requestOperator(operator), q.From, q.To, MaxExportRows+1)
		if e != nil {
			return nil, e
		}
		for i := range rows {
			rows[i].MerchantShortfall = rows[i].NetActualATG.Sub(rows[i].NetChargedATG)
		}
		return jsonRows(rows)
	case "financial":
		report, e := d.FinancialReport(ctx, tx, operator, q.From, q.To, q.Filter, 0, MaxExportRows)
		if e != nil {
			return nil, e
		}
		if report.HasMore {
			return nil, ErrTooLarge
		}
		return financialExportRows(report)
	case "orders", "payments", "procurement":
		return d.salesExport(ctx, tx, operator, q)
	default:
		return nil, ErrInvalid
	}
}
