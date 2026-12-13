package operations

import (
	"context"

	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"gorm.io/gorm"
)

type IncentiveAudience interface {
	NotificationEventAudience(context.Context, *gorm.DB, incentives.Event) ([]incentives.NotificationAudience, error)
}
type IncentiveNotifications struct {
	Operations *Service
	Audience   IncentiveAudience
}

var incentiveMessages = map[string][2]string{
	"qualification.acquired":         {"推广资格已取得", "累计有偿购买已达到本经营方推广门槛，请查看资格及推广规则。"},
	"qualification.manually_granted": {"推广资格已取得", "你的经营方已授予 KOL 资格，请查看资格及推广规则。"},
	"commission.function_changed":    {"推广功能状态已变更", "推广功能状态已记录变更。此前正确佣金继续按原规则结清。"},
	"registration.rewards_delivered": {"注册奖励已交付", "注册赠送的 ATG 已到账，永久有效。"},
}

func HasIncentiveNotification(kind string) bool {
	_, ok := incentiveMessages[kind]
	return ok
}

func (c IncentiveNotifications) EnqueueIncentiveEvent(ctx context.Context, tx *gorm.DB, event incentives.Event) error {
	if c.Operations == nil || c.Audience == nil {
		return ErrNotReady
	}
	message, ok := incentiveMessages[event.Kind]
	if !ok {
		return nil
	}
	audience, e := c.Audience.NotificationEventAudience(ctx, tx, event)
	if e != nil {
		return e
	}
	for _, recipient := range audience {
		if !validID(recipient.OperatorID) || recipient.Kind != event.Kind || !validID(recipient.RecipientID) {
			return ErrInvalid
		}
		title, body := message[0], message[1]
		if _, e = c.Operations.Emit(ctx, tx, Notification{OperatorID: recipient.OperatorID, RecipientID: recipient.RecipientID, BusinessKey: "incentive:" + event.ID, Category: "mandatory", Severity: "info", Title: title, Body: body, Reference: "incentive-event:" + recipient.Reference}); e != nil {
			return e
		}
	}
	return nil
}
