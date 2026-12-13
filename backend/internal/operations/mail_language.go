package operations

import (
	"context"
	"gorm.io/gorm"
)

// Language follows the recipient's existing UI selector. It never changes
// subscription consent or the language of operator-authored announcements.
func (s *Service) SetMailLanguage(ctx context.Context, actor, operator, language string) error {
	switch language {
	case "zh", "en", "ja", "ru", "hi", "ms", "th":
	default:
		return ErrInvalid
	}
	return s.within(ctx, nil, func(tx *gorm.DB) error {
		if _, err := s.self(ctx, tx, actor, operator); err != nil {
			return err
		}
		return tx.Exec(`INSERT INTO operations_preferences(operator_id,recipient_id,marketing,usage_email,language,updated_at) VALUES(?,?,false,true,?,clock_timestamp()) ON CONFLICT(operator_id,recipient_id) DO UPDATE SET language=excluded.language,updated_at=excluded.updated_at WHERE operations_preferences.language<>excluded.language`, operator, actor, language).Error
	})
}
