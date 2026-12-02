package usage

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/platform/pagecursor"
	"gorm.io/gorm"
)

// ReviewWindowStart subtracts a UTC calendar month, clamping dates such as
// March 31 to the last day of February.
func ReviewWindowStart(end time.Time) time.Time {
	end = end.UTC()
	last := time.Date(end.Year(), end.Month(), 0, end.Hour(), end.Minute(), end.Second(), end.Nanosecond(), time.UTC)
	return time.Date(last.Year(), last.Month(), min(last.Day(), end.Day()), end.Hour(), end.Minute(), end.Second(), end.Nanosecond(), time.UTC)
}

// A reference calculation and a supplier report can coexist. A dispatch
// intent without an outcome outlives the request if the worker was interrupted.
const supplierEvidenceState = `CASE
 WHEN a.state='not_dispatched' THEN 'not_dispatched'
 WHEN a.cost_status='subscription' THEN 'subscription'
 WHEN a.reported_cost_amount IS NOT NULL THEN 'reported'
 WHEN a.reference_cost_amount IS NOT NULL THEN 'reference_only'
 WHEN a.state IN ('dispatching','submitted') AND r.status IN ('accepted','executing','submitted','awaiting_usage') THEN 'awaiting_evidence'
 ELSE 'missing_evidence' END`

const referenceRecordedAt = `COALESCE(a.reference_cost_recorded_at,a.cost_recorded_at)`
const reportedRecordedAt = `COALESCE(a.reported_cost_recorded_at,a.cost_recorded_at)`

type SupplierEvidenceFilter struct {
	Status, Supplier, Currency, Lookup string
	Recorded                           bool
	AcceptedMonth                      time.Time
}

type SupplierEvidence struct {
	ID                  string     `json:"id"`
	RequestID           string     `json:"original_request_id"`
	ProviderName        string     `json:"provider_name"`
	SupplierModel       string     `json:"supplier_model"`
	Status              string     `json:"cost_evidence_status"`
	RequestStatus       string     `json:"request_status"`
	ReferenceCurrency   string     `json:"reference_currency,omitempty"`
	ReferenceAmount     *string    `json:"reference_amount,omitempty"`
	ReportedCurrency    string     `json:"reported_currency,omitempty"`
	ReportedAmount      *string    `json:"reported_amount,omitempty"`
	AcceptedAt          time.Time  `json:"accepted_at"`
	StartedAt           time.Time  `json:"started_at"`
	ReferenceRecordedAt *time.Time `json:"reference_recorded_at,omitempty"`
	ReportedRecordedAt  *time.Time `json:"reported_recorded_at,omitempty"`
	OrderAt             time.Time  `json:"-"`
}

func supplierAttempts(t *gorm.DB) *gorm.DB {
	return t.Table("usage_attempts a").Joins("JOIN usage_requests r ON r.id=a.request_id AND r.accepted_at=a.request_accepted_at")
}

func (s *Service) SupplierEvidencePage(ctx context.Context, operator string, from, to time.Time, limit int, filter SupplierEvidenceFilter, before *pagecursor.Position) ([]SupplierEvidence, error) {
	if operator != s.Catalog.PlatformOperatorID || limit < 1 || limit > 51 || !from.Before(to) || from.Before(ReviewWindowStart(to)) {
		return nil, ErrConflict
	}
	axis := "a.request_accepted_at"
	if filter.Recorded {
		if filter.AcceptedMonth.IsZero() {
			return nil, ErrConflict
		}
		switch filter.Status {
		case "has_reference":
			axis = referenceRecordedAt
		case "reported":
			axis = reportedRecordedAt
		default:
			return nil, ErrConflict
		}
	}
	rows := []SupplierEvidence{}
	q := supplierAttempts(s.DB.WithContext(ctx))
	if filter.Lookup == "" {
		q = q.Where(axis+">=? AND "+axis+"<?", from, to)
		if filter.Recorded {
			q = q.Where("a.request_accepted_at>=? AND a.request_accepted_at<?", filter.AcceptedMonth, filter.AcceptedMonth.AddDate(0, 1, 0))
		}
	} else {
		lookup, err := uuid.Parse(filter.Lookup)
		if err != nil {
			return rows, nil
		}
		// Resolve the immutable partition keys before querying an old record.
		var accepted []time.Time
		err = s.DB.WithContext(ctx).Raw(`SELECT accepted_at FROM usage_request_identities WHERE id=?
 UNION SELECT request_accepted_at FROM usage_attempt_identities WHERE id=?`, lookup, lookup).Scan(&accepted).Error
		if err != nil || len(accepted) == 0 {
			return rows, err
		}
		q = q.Where("a.request_accepted_at IN ? AND (a.request_id=? OR a.id=?)", accepted, lookup, lookup)
		axis = "a.request_accepted_at"
	}
	if filter.Supplier != "" {
		q = q.Where("a.provider_id=?", filter.Supplier)
	}
	switch filter.Status {
	case "":
	case "has_reference":
		q = q.Where("a.reference_cost_amount IS NOT NULL")
	case "reported":
		q = q.Where("a.reported_cost_amount IS NOT NULL")
	case "reference_only", "awaiting_evidence", "missing_evidence", "not_dispatched", "subscription":
		q = q.Where("("+supplierEvidenceState+")=?", filter.Status)
	default:
		return nil, ErrConflict
	}
	if filter.Currency != "" {
		switch filter.Status {
		case "has_reference", "reference_only":
			q = q.Where("a.reference_cost_currency=?", filter.Currency)
		case "reported":
			q = q.Where("a.reported_cost_currency=?", filter.Currency)
		default:
			return nil, ErrConflict
		}
	}
	if before != nil {
		q = q.Where("("+axis+",a.id)<(?,?)", before.At, before.ID)
	}
	err := q.Select(`a.id,a.request_id,COALESCE((SELECT min(name) FROM tokenhub_provider_credentials WHERE provider_id=a.provider_id),NULLIF(a.definition->>'provider',''),a.provider_id) AS provider_name,
 COALESCE(a.definition->>'upstream_model','') AS supplier_model,(` + supplierEvidenceState + `) AS status,r.status AS request_status,
 a.reference_cost_currency AS reference_currency,a.reference_cost_amount::text AS reference_amount,
 a.reported_cost_currency AS reported_currency,a.reported_cost_amount::text AS reported_amount,
 a.request_accepted_at AS accepted_at,a.started_at,
 CASE WHEN a.reference_cost_amount IS NOT NULL THEN ` + referenceRecordedAt + ` END AS reference_recorded_at,
 CASE WHEN a.reported_cost_amount IS NOT NULL THEN ` + reportedRecordedAt + ` END AS reported_recorded_at,` + axis + ` AS order_at`).
		Order(axis + " DESC,a.id DESC").Limit(limit).Scan(&rows).Error
	return rows, err
}

type SupplierEvidencePeriod struct {
	Month            time.Time `json:"month"`
	Supplier         string    `json:"supplier"`
	SupplierName     string    `json:"supplier_name"`
	MissingEvidence  int64     `json:"missing_evidence"`
	ReferenceOnly    int64     `json:"reference_only"`
	Reported         int64     `json:"reported"`
	AwaitingEvidence int64     `json:"awaiting_evidence"`
	MissingDays      int64     `json:"missing_days"`
}

func (s *Service) SupplierEvidencePeriods(ctx context.Context, tx *gorm.DB, operator string, from, to time.Time) ([]SupplierEvidencePeriod, error) {
	rows := []SupplierEvidencePeriod{}
	if operator != s.Catalog.PlatformOperatorID {
		return rows, nil
	}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		attempts := supplierAttempts(t).Select("a.request_accepted_at,a.provider_id,("+supplierEvidenceState+") AS evidence").
			Where("a.request_accepted_at>=? AND a.request_accepted_at<? AND a.state<>'not_dispatched' AND a.cost_status<>'subscription'", from, to)
		return t.Table("(?) classified", attempts).Select(`date_trunc('month',request_accepted_at,'UTC') AS month,provider_id AS supplier,provider_id AS supplier_name,
 count(*) FILTER (WHERE evidence='missing_evidence') AS missing_evidence,
 count(*) FILTER (WHERE evidence='reference_only') AS reference_only,
 count(*) FILTER (WHERE evidence='reported') AS reported,
 count(*) FILTER (WHERE evidence='awaiting_evidence') AS awaiting_evidence,
 count(DISTINCT date_trunc('day',request_accepted_at,'UTC')) FILTER (WHERE evidence='missing_evidence') AS missing_days`).
			Group("month,provider_id").Order("month DESC,supplier_name,provider_id").Scan(&rows).Error
	})
	return rows, err
}

type SupplierStatementEvidence struct {
	ReferenceAmount *string
	ReportedCosts   []modelruntime.Money
	MissingEvidence int64
}

// The bill's service period is distinct from its registration date. This
// comparison only shows the observations and leaves invoice coverage explicit.
func (s *Service) SupplierStatementEvidence(ctx context.Context, operator, supplier, model string, from, to time.Time) (SupplierStatementEvidence, error) {
	var out SupplierStatementEvidence
	if operator != s.Catalog.PlatformOperatorID {
		return out, ErrConflict
	}
	q := supplierAttempts(s.DB.WithContext(ctx)).Where("a.provider_id=? AND a.started_at>=? AND a.started_at<? AND a.request_accepted_at<?", supplier, from, to, to)
	if model != "" {
		q = q.Where("a.supplier_model_id=?", model)
	}
	var rows []struct {
		Currency        *string
		ReferenceAmount *string
		ReportedAmount  *string
		MissingEvidence int64
	}
	err := q.Select(`a.reported_cost_currency AS currency,ROUND(sum(a.reference_cost_amount) FILTER(WHERE a.reference_cost_currency='USD'),18)::text AS reference_amount,
	 CASE WHEN GROUPING(a.reported_cost_currency)=0 THEN ROUND(sum(a.reported_cost_amount),18)::text END AS reported_amount,
 count(*) FILTER(WHERE (` + supplierEvidenceState + `)='missing_evidence') AS missing_evidence`).
		Group("GROUPING SETS ((),(a.reported_cost_currency))").Order("currency").Scan(&rows).Error
	if err != nil {
		return out, err
	}
	for _, row := range rows {
		if row.Currency == nil {
			out.ReferenceAmount, out.MissingEvidence = row.ReferenceAmount, row.MissingEvidence
		} else if row.ReportedAmount != nil {
			out.ReportedCosts = append(out.ReportedCosts, modelruntime.Money{Currency: *row.Currency, Amount: *row.ReportedAmount})
		}
	}
	return out, nil
}
