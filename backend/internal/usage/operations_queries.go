package usage

import (
	"context"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/platform/pagecursor"
	"gorm.io/gorm"
)

type OperationalUsage struct {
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
	EstimateATG            *ledger.Decimal      `json:"estimate_atg,omitempty"`
	ChargedATG             ledger.Decimal       `json:"charged_atg"`
	CorrectedATG           ledger.Decimal       `json:"corrected_atg"`
	CorrectedChargedATG    ledger.Decimal       `json:"corrected_charged_atg"`
	NetActualATG           ledger.Decimal       `json:"net_actual_atg"`
	NetChargedATG          ledger.Decimal       `json:"net_charged_atg"`
	MerchantShortfall      ledger.Decimal       `json:"merchant_shortfall"`
	FulfillmentCostMoney   ledger.Decimal       `json:"fulfillment_cost_money"`
	SupplierReferenceCosts []modelruntime.Money `json:"supplier_reference_costs,omitempty" gorm:"-"`
	SupplierReportedCosts  []modelruntime.Money `json:"supplier_reported_costs,omitempty" gorm:"-"`
	UnverifiedAttempts     *int64               `json:"unverified_attempts,omitempty"`
	SubscriptionAccounts   string               `json:"subscription_accounts,omitempty"`
	AcceptedAt             time.Time            `json:"accepted_at"`
	UsageDeadline          *time.Time           `json:"usage_deadline,omitempty"`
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
		fields := `r.id,r.customer_id,r.model_id,r.operation,r.source,r.status,r.reason,r.actual_atg::text,r.charged_atg::text,r.corrected_atg::text,r.corrected_charged_atg::text,(r.actual_atg-r.corrected_atg)::text AS net_actual_atg,(r.charged_atg-r.corrected_charged_atg)::text AS net_charged_atg,r.merchant_shortfall::text,r.accepted_at`
		if newest {
			fields += `,CASE WHEN r.status IN ('accepted','executing','submitted','awaiting_usage') THEN r.usage_deadline END AS usage_deadline`
		}
		q := t.Table("usage_requests r").Where("r.operator_id=? AND r.accepted_at>=? AND r.accepted_at<?", operator, from, to)
		if operator == s.Catalog.PlatformOperatorID {
			fields += `,r.estimate_atg::text,0::text AS fulfillment_cost_money,COALESCE(a.pending,0) AS unverified_attempts,
			 COALESCE((SELECT string_agg(DISTINCT p.name||' · '||a.name, '、')
			 FROM usage_attempts u JOIN tokenhub_subscription_accounts a ON a.id=u.definition->>'subscription_account_id'
			 JOIN tokenhub_provider_credentials p ON p.id=a.pool_id WHERE u.request_id=r.id AND u.request_accepted_at=r.accepted_at AND u.cost_status='subscription'),'') AS subscription_accounts`
			q = q.Joins(`LEFT JOIN LATERAL (SELECT count(*) FILTER(WHERE (` + supplierEvidenceState + `)='missing_evidence')pending FROM usage_attempts a WHERE a.request_id=r.id AND a.request_accepted_at=r.accepted_at)a ON true`)
		} else {
			// A downstream merchant can export its own historical procurement
			// cost, never the platform's provider cost or another supply edge.
			// The accepted settlement belongs to this domain and is immutable.
			fields += `,COALESCE((SELECT sum((p->>'cost_money')::numeric) FROM jsonb_array_elements(r.settlement->'procurement')p WHERE p->>'buyer_id'=r.operator_id::text),0)::text AS fulfillment_cost_money`
		}
		q = q.Select(fields)
		if customer != "" {
			q = q.Where("r.customer_id=?", customer)
		}
		if id != "" {
			q = q.Where("r.id=?", id)
		}
		if status != "" {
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
		if operator != s.Catalog.PlatformOperatorID || len(out) == 0 {
			return nil
		}
		ids := make([]string, len(out))
		byID := map[string]*OperationalUsage{}
		for i := range out {
			ids[i] = out[i].ID
			byID[out[i].ID] = &out[i]
		}
		var costs []struct{ RequestID, Currency, Amount, Kind string }
		// IDs come from the database's UUID column. Bind the whole array as one
		// parameter so an export can use its full row limit with pgx's default protocol.
		if err := t.Raw(`SELECT a.request_id,c.currency,sum(c.amount)::text AS amount,c.kind
 FROM usage_attempts a CROSS JOIN LATERAL (VALUES
  (a.reference_cost_currency,a.reference_cost_amount,'reference'),
  (a.reported_cost_currency,a.reported_cost_amount,'reported')
 ) c(currency,amount,kind)
 WHERE a.request_accepted_at>=? AND a.request_accepted_at<? AND a.request_id=ANY(?::uuid[]) AND c.amount IS NOT NULL
 GROUP BY a.request_id,c.currency,c.kind ORDER BY a.request_id,c.currency,c.kind`, from, to, "{"+strings.Join(ids, ",")+"}").Scan(&costs).Error; err != nil {
			return err
		}
		for _, c := range costs {
			row := byID[c.RequestID]
			money := modelruntime.Money{Currency: c.Currency, Amount: c.Amount}
			if c.Kind == "reference" {
				row.SupplierReferenceCosts = append(row.SupplierReferenceCosts, money)
			} else {
				row.SupplierReportedCosts = append(row.SupplierReportedCosts, money)
			}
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
