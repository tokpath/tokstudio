package incentives

import (
	"context"
	"sort"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

type NotificationAudience struct {
	OperatorID  string    `json:"operator_id"`
	RecipientID string    `json:"recipient_id"`
	Reference   string    `json:"reference"`
	Kind        string    `json:"kind"`
	OccurredAt  time.Time `json:"occurred_at"`
}

// NotificationEventAudience is a trusted same-transaction outbox projection,
// never an HTTP directory. It reloads the persisted event and returns no raw
// event payload, email addresses, bank details, proofs or credentials.
func (s *Service) NotificationEventAudience(ctx context.Context, tx *gorm.DB, input Event) ([]NotificationAudience, error) {
	if tx == nil || !validID(input.ID) {
		return nil, ErrInvalidInput
	}
	var event Event
	if e := s.dbFor(ctx, tx).First(&event, "id=?", input.ID).Error; e != nil {
		return nil, e
	}
	if event.OperatorID != input.OperatorID || event.Kind != input.Kind || event.AggregateID != input.AggregateID {
		return nil, ErrConflict
	}
	// true identifies a customer; staff remain scoped to the event's operator.
	ids := map[string]bool{}
	addStaff := func() error {
		staff, e := s.org.OperatorNotificationStaff(ctx, tx, event.OperatorID)
		if e != nil {
			return e
		}
		for _, id := range staff {
			if _, exists := ids[id]; !exists {
				ids[id] = false
			}
		}
		return nil
	}
	switch {
	case event.Kind == "policy.changed":
		if e := addStaff(); e != nil {
			return nil, e
		}
	case event.Kind == "qualification.acquired" || event.Kind == manualQualificationEvent || event.Kind == "commission.function_changed":
		ids[event.AggregateID] = true
	case event.Kind == "registration.rewards_delivered":
		var recipients []string
		if e := tx.Table("incentives_registration_deliveries AS d").
			Joins("JOIN incentives_registration_promises p ON p.intent_id=d.intent_id").
			Where("d.intent_id=? AND p.operator_id=?", event.AggregateID, event.OperatorID).
			Pluck("d.customer_id", &recipients).Error; e != nil {
			return nil, e
		}
		for _, id := range recipients {
			ids[id] = true
		}
	case event.Kind == "registration.reward_delivery_pending":
		var promise promiseRow
		if e := tx.First(&promise, "intent_id=?", event.AggregateID).Error; e != nil {
			return nil, e
		}
		if promise.CustomerID != nil {
			ids[*promise.CustomerID] = true
		}
	default:
		return []NotificationAudience{}, nil
	}
	ordered := make([]string, 0, len(ids))
	for id := range ids {
		if validID(id) {
			ordered = append(ordered, id)
		}
	}
	sort.Strings(ordered)
	original, err := s.org.GetOperator(ctx, tx, event.OperatorID)
	if err != nil {
		return nil, err
	}
	out := make([]NotificationAudience, 0, len(ordered))
	for _, id := range ordered {
		operator := event.OperatorID
		if ids[id] {
			own, err := s.org.CurrentOwnership(ctx, tx, id)
			if err != nil {
				return nil, err
			}
			if own.BrandID != original.BrandID {
				return nil, organization.ErrForbidden
			}
			// Keep the delivery scope stable until the event is acknowledged. If
			// takeover won the race, retry against its newly committed ownership.
			if _, err := s.org.LockOwnership(ctx, tx, id, own.OperatorID, own.Version); err != nil {
				return nil, err
			}
			operator = own.OperatorID
		}
		out = append(out, NotificationAudience{OperatorID: operator, RecipientID: id, Reference: event.ID, Kind: event.Kind, OccurredAt: event.CreatedAt})
	}
	return out, nil
}
