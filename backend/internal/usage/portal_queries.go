package usage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

// Use the same boundary for the authenticated customer workspace and API.
// A migration may change the current operator and brand; neither is rewritten
// on the original request. Cross-brand rows need the exact old ownership,
// the evidenced transfer and a Key which still belongs to this customer.
func customerHistory(brand, customer string) func(*gorm.DB) *gorm.DB {
	return func(q *gorm.DB) *gorm.DB {
		return q.Where("r.customer_id=?", customer).
			Where(`(r.brand_id=? OR EXISTS (
 SELECT 1 FROM organization_service_ownerships previous
 JOIN organization_service_ownerships moved
   ON moved.customer_id=previous.customer_id AND moved.version=previous.version+1
  AND moved.effective_at=previous.ended_at
 JOIN usage_keys transferred ON transferred.id=r.key_id AND transferred.customer_id=moved.customer_id
    AND transferred.brand_id=moved.brand_id
 WHERE previous.customer_id=r.customer_id AND previous.brand_id=r.brand_id
   AND previous.operator_id=r.operator_id AND previous.version=r.ownership_version
   AND r.accepted_at>=previous.effective_at AND r.accepted_at<=previous.ended_at
   AND moved.brand_id=? AND moved.evidence_reference='atg_retail_cutover'
 ))`, brand, brand)
	}
}

// KeyHistory always restricts the query to the caller's Key, including after
// an evidenced retail transfer. The usage_requests table must be aliased r.
func KeyHistory(brand, customer, key string) func(*gorm.DB) *gorm.DB {
	return func(q *gorm.DB) *gorm.DB {
		return customerHistory(brand, customer)(q).Where("r.key_id=?", key)
	}
}

func (s *Service) CustomerRequest(ctx context.Context, customer, brand, id string) (Request, error) {
	var r Request
	err := s.DB.WithContext(ctx).Table("usage_requests AS r").Omit("async_input").
		Scopes(customerHistory(brand, customer)).Where(requestByID, id).Take(&r).Error
	return r, err
}

type PortalCursor struct {
	At time.Time `json:"at"`
	ID string    `json:"id"`
}

func RequestCursor(r Request) string {
	b, _ := json.Marshal(PortalCursor{r.AcceptedAt, r.ID})
	return base64.RawURLEncoding.EncodeToString(b)
}

type RequestSummary struct {
	Request   `gorm:"embedded"`
	KeyName   *string
	PoolName  string
	PoolNames map[string]string `gorm:"serializer:json" json:"pool_names,omitempty"`
}

type StatementFilter struct {
	Customer, Brand, Cursor, Query, Status, Charge, Model, Key string
	From, Until                                                time.Time
	Overview                                                   bool
}

type StatementTotals struct {
	Requests int64          `json:"requests"`
	Failed   int64          `json:"failed"`
	Charged  ledger.Decimal `json:"charged_atg"`
}

// The overview shows recent calls even for an inactive account. Only its
// counters are limited to today. Statement totals ignore the pagination cursor.
func (s *Service) CustomerStatement(ctx context.Context, f StatementFilter) ([]RequestSummary, *StatementTotals, error) {
	if _, err := uuid.Parse(f.Customer); err != nil || f.Brand == "" || len(f.Query) > 200 || len(f.Model) > 200 {
		return nil, nil, ErrKey
	}
	q := s.DB.WithContext(ctx).Table("usage_requests AS r").Scopes(customerHistory(f.Brand, f.Customer))
	if f.Query != "" {
		pattern := "%" + f.Query + "%"
		q = q.Where("(r.id::text ILIKE ? OR COALESCE(NULLIF(r.model_call_name,''),r.model_id) ILIKE ? OR r.status ILIKE ?)", pattern, pattern, pattern)
	}
	if f.Key != "" {
		if _, err := uuid.Parse(f.Key); err != nil {
			return nil, nil, ErrKey
		}
		q = q.Where("r.key_id=?", f.Key)
	}
	if f.Model != "" {
		q = q.Where("COALESCE(NULLIF(r.model_call_name,''),r.model_id) ILIKE ?", "%"+f.Model+"%")
	}
	switch f.Status {
	case "completed", "failed":
		q = q.Where("r.status=?", f.Status)
	case "pending":
		q = q.Where("r.status IN ('accepted','executing','submitted','awaiting_usage')")
	case "":
	default:
		return nil, nil, ErrKey
	}
	switch f.Charge {
	case "charged":
		q = q.Where("r.charged_atg>r.corrected_charged_atg")
	case "uncharged":
		q = q.Where("r.charged_atg=r.corrected_charged_atg")
	case "corrected":
		q = q.Where("r.corrected_charged_atg>0")
	case "":
	default:
		return nil, nil, ErrKey
	}
	var totals *StatementTotals
	limit := 51
	if !f.From.IsZero() || !f.Until.IsZero() || f.Overview {
		if f.From.IsZero() || !f.From.Before(f.Until) || f.Until.Sub(f.From) > 32*24*time.Hour {
			return nil, nil, ErrKey
		}
		period := q.Session(&gorm.Session{}).Where("r.accepted_at>=? AND r.accepted_at<?", f.From.UTC(), f.Until.UTC())
		totals = &StatementTotals{}
		if err := period.Session(&gorm.Session{}).Select("count(*) AS requests,count(*) FILTER (WHERE r.status='failed') AS failed,coalesce(sum(r.charged_atg-r.corrected_charged_atg),0) AS charged").Scan(totals).Error; err != nil {
			return nil, nil, err
		}
		if f.Overview {
			limit = 6
		} else {
			q = period
		}
	}
	q = q.Select(`r.id,r.model_id,r.model_call_name,r.source,r.status,r.actual_atg,r.charged_atg,
 r.corrected_atg,r.corrected_charged_atg,r.estimate_atg,r.accepted_at,r.delivered_at,r.reason,k.name AS key_name,p.name AS pool_name,p.names AS pool_names`).
		Joins("LEFT JOIN usage_keys k ON k.id=r.key_id AND k.customer_id=r.customer_id AND k.kind='api'").
		Joins("LEFT JOIN tokenhub_model_pools p ON p.id=k.pool_id")
	if f.Cursor != "" {
		raw, e := base64.RawURLEncoding.DecodeString(f.Cursor)
		var c PortalCursor
		if e != nil || json.Unmarshal(raw, &c) != nil || c.At.IsZero() {
			return nil, nil, ErrKey
		}
		if _, e = uuid.Parse(c.ID); e != nil {
			return nil, nil, ErrKey
		}
		q = q.Where("(r.accepted_at,r.id)<(?,?)", c.At, c.ID)
	}
	rows := []RequestSummary{}
	err := q.Order("r.accepted_at DESC,r.id DESC").Limit(limit).Find(&rows).Error
	return rows, totals, err
}
