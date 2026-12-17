package usage

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/pagecursor"
	"gorm.io/gorm"
)

// MeteringExceptionSQL is shared by the workbench count and its filtered list.
// The request table must be aliased as r.
const (
	partialUsageSQL      = "coalesce(r.settlement->'usage'->'omitted','[]'::jsonb)<>'[]'::jsonb"
	missingUsageSQL      = "r.reason IN ('usage_unavailable','usage_unverified_before_deadline')"
	MeteringExceptionSQL = "(r.reason='estimated_usage' OR " + missingUsageSQL + " OR " + partialUsageSQL + ")"
)

type OperationalUsage struct {
	OperatorID   string         `json:"operator_id"`
	OperatorName string         `json:"operator_name,omitempty"`
	ID           string         `json:"id"`
	CustomerID   string         `json:"customer_id"`
	ModelID      string         `json:"model_id"`
	CallName     string         `json:"model_call_name,omitempty"`
	PoolName     string         `json:"pool_name,omitempty"`
	Metering     string         `json:"metering,omitempty"`
	Operation    string         `json:"operation"`
	Source       RequestSource  `json:"source"`
	Status       string         `json:"status"`
	Reason       string         `json:"reason"`
	ActualATG    ledger.Decimal `json:"actual_atg"`
	// EstimateATG is the pre-call customer reservation. Only the platform audit
	// export receives it; downstream operators do not use it to judge metering.
	EstimateATG         *ledger.Decimal `json:"estimate_atg,omitempty"`
	ChargedATG          ledger.Decimal  `json:"charged_atg"`
	CorrectedATG        ledger.Decimal  `json:"corrected_atg"`
	CorrectedChargedATG ledger.Decimal  `json:"corrected_charged_atg"`
	NetActualATG        ledger.Decimal  `json:"net_actual_atg"`
	NetChargedATG       ledger.Decimal  `json:"net_charged_atg"`
	MerchantShortfall   ledger.Decimal  `json:"merchant_shortfall"`
	AcceptedAt          time.Time       `json:"accepted_at"`
	UsageDeadline       *time.Time      `json:"usage_deadline,omitempty"`
}

type requestView int

const (
	localRequestView requestView = iota
	reviewRequestView
	singleExportView
	platformExportView
)

// ExportRequests reads the pre-authorized technical audit scope in chronological
// order. Only the installation operator can request all operators (subject="")
// or a different operator. The other export kinds remain local.
func (s *Service) ExportRequests(ctx context.Context, tx *gorm.DB, operator, subject string, from, to time.Time, limit int) ([]OperationalUsage, error) {
	if subject != operator && operator != s.Catalog.PlatformOperatorID {
		return nil, organization.ErrForbidden
	}
	if subject != "" {
		return s.operationalRequests(ctx, tx, subject, "", from, to, limit, singleExportView, "", "", "", nil)
	}
	return s.operationalRequests(ctx, tx, operator, "", from, to, limit, platformExportView, "", "", "", nil)
}

func (s *Service) OperationalRequests(ctx context.Context, tx *gorm.DB, operator, customer string, from, to time.Time, limit int) ([]OperationalUsage, error) {
	return s.operationalRequests(ctx, tx, operator, customer, from, to, limit, localRequestView, "", "", "", nil)
}

// ReviewRequests provides the same projection for one customer and one
// caller-controlled SQL snapshot. Scope remains enforced in operationalRequests.
func (s *Service) ReviewRequests(ctx context.Context, tx *gorm.DB, operator, customer string, from, to time.Time, limit int, id, status, model string, before *pagecursor.Position) ([]OperationalUsage, error) {
	return s.operationalRequests(ctx, tx, operator, customer, from, to, limit, reviewRequestView, id, status, model, before)
}

// OperationalRequestPage is the staff audit view. Exports keep their original
// chronological order and independently authorized reporting period.
func (s *Service) OperationalRequestPage(ctx context.Context, operator string, from, to time.Time, limit int, id, status, model string, before *pagecursor.Position) ([]OperationalUsage, error) {
	return s.operationalRequests(ctx, nil, operator, "", from, to, limit, reviewRequestView, id, status, model, before)
}

func (s *Service) operationalRequests(ctx context.Context, tx *gorm.DB, operator, customer string, from, to time.Time, limit int, view requestView, id, status, model string, before *pagecursor.Position) ([]OperationalUsage, error) {
	if _, e := uuid.Parse(operator); e != nil {
		return nil, e
	}
	if customer != "" {
		if _, e := uuid.Parse(customer); e != nil {
			return nil, e
		}
	}
	if !to.After(from) || to.Sub(from) > 366*24*time.Hour || limit < 1 || limit > 100001 {
		return nil, ErrConflict
	}
	newest := view == reviewRequestView
	out := []OperationalUsage{}
	e := s.within(ctx, tx, func(t *gorm.DB) error {
		if id != "" {
			parsed, err := uuid.Parse(id)
			if err != nil {
				return nil
			}
			var accepted time.Time
			row := t.Table("usage_request_identities").Select("accepted_at").Where("id=?", parsed).Limit(1).Scan(&accepted)
			if row.Error != nil || row.RowsAffected == 0 {
				return row.Error
			}
			from, to = accepted, accepted.Add(time.Microsecond)
		}
		fields := `r.id,r.operator_id,r.customer_id,r.model_id,r.operation,r.source,r.status,r.reason,r.actual_atg::text,r.charged_atg::text,r.corrected_atg::text,r.corrected_charged_atg::text,(r.actual_atg-r.corrected_atg)::text AS net_actual_atg,(r.charged_atg-r.corrected_charged_atg)::text AS net_charged_atg,r.merchant_shortfall::text,r.accepted_at`
		if newest {
			fields += ",coalesce(nullif(r.model_call_name,''),r.model_id) AS call_name,p.name AS pool_name,CASE WHEN r.reason='estimated_usage' THEN 'estimated_usage' WHEN " + missingUsageSQL + " THEN 'usage_unavailable' WHEN " + partialUsageSQL + " THEN 'partial_usage' ELSE '' END AS metering"
			fields += `,CASE WHEN r.status IN ('accepted','executing','submitted','awaiting_usage') THEN r.usage_deadline END AS usage_deadline`
		}
		q := t.Table("usage_requests r").Where("r.accepted_at>=? AND r.accepted_at<?", from, to)
		if newest {
			q = q.Joins("LEFT JOIN usage_keys k ON k.id=r.key_id AND k.customer_id=r.customer_id").Joins("LEFT JOIN tokenhub_model_pools p ON p.id=k.pool_id")
			if model != "" {
				q = q.Where("(r.model_id=? OR strpos(lower(coalesce(nullif(r.model_call_name,''),r.model_id)),lower(?))>0)", model, model)
			}
		}
		if view == platformExportView || view == singleExportView {
			fields += ",o.name AS operator_name,coalesce(nullif(r.model_call_name,''),r.model_id) AS call_name"
			q = q.Joins("LEFT JOIN organization_operators o ON o.id=r.operator_id")
		}
		if (view != reviewRequestView && view != platformExportView) || operator != s.Catalog.PlatformOperatorID {
			q = q.Where("r.operator_id=?", operator)
		}
		fields += ",r.estimate_atg::text"
		q = q.Select(fields)
		if customer != "" {
			q = q.Where("r.customer_id=?", customer)
		}
		if id != "" {
			q = q.Where("r.id=?", id)
		}
		switch status {
		case "metering_exception":
			q = q.Where(MeteringExceptionSQL)
		case "partial_usage":
			q = q.Where(partialUsageSQL)
		case "usage_unavailable":
			q = q.Where(missingUsageSQL)
		case "estimated_usage":
			q = q.Where("r.reason=?", status)
		case "billed_failure":
			q = q.Where("r.status='failed' AND r.charged_atg>r.corrected_charged_atg")
		case "":
		default:
			q = q.Where("r.status=?", status)
		}
		if before != nil {
			q = q.Where("(r.accepted_at,r.id) < (?,?)", before.At, before.ID)
		}
		order := "r.accepted_at,r.id"
		if newest {
			order = "r.accepted_at DESC,r.id DESC"
		}
		if err := q.Order(order).Limit(limit).Scan(&out).Error; err != nil {
			return err
		}
		return nil
	})
	return out, e
}
func (s *Service) PendingUsageCount(ctx context.Context, tx *gorm.DB, operator string, from, to time.Time) (int64, error) {
	if _, e := uuid.Parse(operator); e != nil {
		return 0, e
	}
	var count int64
	e := s.within(ctx, tx, func(t *gorm.DB) error {
		return t.Model(&Request{}).Where("operator_id=? AND accepted_at>=? AND accepted_at<? AND status='awaiting_usage'", operator, from, to).Count(&count).Error
	})
	return count, e
}

// PurgeExpiredResults deletes only temporary encrypted output, never metering or
// financial facts. A terminal result remains addressable as expired metadata.
func (s *Service) PurgeExpiredResults(ctx context.Context, at time.Time, limit int) (int64, error) {
	if limit < 1 || limit > 1000 {
		limit = 100
	}
	// Administrative retention must use the same object-first deletion as the
	// normal sweeper; deleting only metadata would leave private content behind.
	if at.After(s.wallNow()) {
		at = s.wallNow()
	}
	return s.purgeExpiredResults(ctx, at, limit)
}
