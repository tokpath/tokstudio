package usage

import (
	"context"

	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

// DisableCustomerKeys is a trusted lifecycle hook. Existing accepted requests
// keep their price, holds and settlement; re-enabling an API key is explicit.
func (s *Service) DisableCustomerKeys(ctx context.Context, t *gorm.DB, customer, evidence string) error {
	if t == nil || evidence == "" {
		return ErrConflict
	}
	return t.WithContext(ctx).Model(&Key{}).Where("customer_id=? AND kind='api' AND status='active'", customer).Updates(map[string]any{"status": "disabled", "version": gorm.Expr("version+1"), "updated_at": gorm.Expr("clock_timestamp()")}).Error
}
func (s *Service) ClosureRequirements(ctx context.Context, t *gorm.DB, customer string) ([]organization.Requirement, error) {
	if t == nil {
		t = s.DB
	}
	var counts struct{ InFlight, Pending int64 }
	e := t.WithContext(ctx).Model(&Request{}).Select("count(*) FILTER(WHERE status IN ('accepted','executing','submitted')) AS in_flight,count(*) FILTER(WHERE status='awaiting_usage') AS pending").Where("customer_id=? AND status IN ('accepted','executing','submitted','awaiting_usage')", customer).Scan(&counts).Error
	return []organization.Requirement{{Code: "in_flight", Description: "accepted model requests must finish", Ready: counts.InFlight == 0}, {Code: "pending_usage", Description: "usage verification must settle or expire free", Ready: counts.Pending == 0}}, e
}
