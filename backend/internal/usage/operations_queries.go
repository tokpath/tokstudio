package usage

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/platform/pagecursor"
	"gorm.io/gorm"
)

type OperationalUsage struct {
	OperatorID string         `json:"operator_id"`
	ID         string         `json:"id"`
	CustomerID string         `json:"customer_id"`
	ModelID    string         `json:"model_id"`
	Operation  string         `json:"operation"`
	Source     RequestSource  `json:"source"`
	Status     string         `json:"status"`
	Reason     string         `json:"reason"`
	ActualATG  ledger.Decimal `json:"actual_atg"`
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

func (s *Service) OperationalRequests(ctx context.Context, tx *gorm.DB, operator, customer string, from, to time.Time, limit int) ([]OperationalUsage, error) {
	return s.operationalRequests(ctx, tx, operator, customer, from, to, limit, false, "", "", nil)
}

// OperationalRequestPage is the staff audit view. Exports keep their original
// chronological order and independently authorized reporting period.
func (s *Service) OperationalRequestPage(ctx context.Context, operator string, from, to time.Time, limit int, id, status string, before *pagecursor.Position) ([]OperationalUsage, error) {
	return s.operationalRequests(ctx, nil, operator, "", from, to, limit, true, id, status, before)
}

func (s *Service) operationalRequests(ctx context.Context, tx *gorm.DB, operator, customer string, from, to time.Time, limit int, newest bool, id, status string, before *pagecursor.Position) ([]OperationalUsage, error) {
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
			fields += `,CASE WHEN r.status IN ('accepted','executing','submitted','awaiting_usage') THEN r.usage_deadline END AS usage_deadline`
		}
		q := t.Table("usage_requests r").Where("r.accepted_at>=? AND r.accepted_at<?", from, to)
		// Only platform technical staff have a global request audit page. Customer and export queries always stay within the selected operator.
		if !newest || operator != s.Catalog.PlatformOperatorID {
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
		if status == "metering_exception" {
			q = q.Where("r.reason IN ('estimated_usage','usage_unavailable')")
		} else if status == "estimated_usage" || status == "usage_unavailable" {
			q = q.Where("r.reason=?", status)
		} else if status != "" {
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
