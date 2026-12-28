package usage

import (
	"context"
	"time"
)

// TechnicalAttempt deliberately excludes credentials, endpoints, prompts and
// provider error bodies. Only project it into a single platform record.
type TechnicalAttempt struct {
	ID             string `json:"id"`
	RouteID        string `json:"route_id"`
	Wire           string `json:"wire"`
	Adapter        string `json:"adapter"`
	Model          string `json:"model"`
	Direct         bool   `json:"direct"`
	State          string `json:"state"`
	ElapsedMS      int64  `json:"elapsed_ms"`
	Source         string `json:"source"`
	Reason         string `json:"reason"`
	ErrorCode      string `json:"error_code"`
	ProviderStatus int    `json:"provider_status"`
	Reference      string `json:"reference"`
}

func (s *Service) TechnicalAttempts(ctx context.Context, id string, at time.Time) ([]TechnicalAttempt, error) {
	var rows []TechnicalAttempt
	err := s.DB.WithContext(ctx).Table("usage_attempts").Select(`id,upstream_id route_id, state,error_code,provider_status,provider_request_id reference,
 definition->>'client_wire' wire, definition->>'provider' adapter,definition->>'upstream_model' model,
 COALESCE((definition->>'direct')::boolean,false) AS direct,
 COALESCE((usage->>'upstream_elapsed_us')::bigint/1000, (extract(epoch from completed_at-started_at)*1000)::bigint,0) elapsed_ms,
 usage->>'source' source,usage->>'origin' reason`).
		Where("request_id=? AND request_accepted_at=?", id, at).Order("started_at,id").Scan(&rows).Error
	return rows, err
}
