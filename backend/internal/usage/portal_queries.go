package usage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

type PortalCursor struct {
	At time.Time `json:"at"`
	ID string    `json:"id"`
}

func RequestCursor(r Request) string {
	b, _ := json.Marshal(PortalCursor{r.AcceptedAt, r.ID})
	return base64.RawURLEncoding.EncodeToString(b)
}

type RequestSummary struct {
	Request `gorm:"embedded"`
	KeyName *string
}

// ListRequestsPage returns the customer's billable facts shown in the list.
// Settlement details and temporary results are fetched on opening a request.
func (s *Service) ListRequestsPage(ctx context.Context, customer, cursor, query string, limit int) ([]RequestSummary, error) {
	if _, e := uuid.Parse(customer); e != nil || limit < 1 || limit > 100 {
		return nil, ErrKey
	}
	q := s.DB.WithContext(ctx).Table("usage_requests AS r").
		Select(`r.id, r.model_id, r.model_call_name, r.source, r.status, r.actual_atg, r.charged_atg,
			r.corrected_atg, r.corrected_charged_atg, r.estimate_atg, r.accepted_at,
			r.delivered_at, r.reason, k.name AS key_name`).
		Joins("LEFT JOIN usage_keys k ON k.id=r.key_id AND k.customer_id=r.customer_id AND k.kind='api'").
		Where("r.customer_id=?", customer)
	if cursor != "" {
		raw, e := base64.RawURLEncoding.DecodeString(cursor)
		if e != nil {
			return nil, ErrKey
		}
		var c PortalCursor
		if json.Unmarshal(raw, &c) != nil || c.At.IsZero() {
			return nil, ErrKey
		}
		if _, e = uuid.Parse(c.ID); e != nil {
			return nil, ErrKey
		}
		q = q.Where("(r.accepted_at,r.id)<(?,?)", c.At, c.ID)
	}
	if query != "" {
		if len(query) > 200 {
			return nil, ErrKey
		}
		pattern := "%" + query + "%"
		q = q.Where("(r.id::text ILIKE ? OR COALESCE(NULLIF(r.model_call_name,''), r.model_id) ILIKE ? OR r.status ILIKE ?)", pattern, pattern, pattern)
	}
	rows := []RequestSummary{}
	e := q.Order("r.accepted_at DESC,r.id DESC").Limit(limit).Find(&rows).Error
	return rows, e
}
