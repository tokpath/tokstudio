package portal

import (
	"errors"
	"strconv"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (a *Application) completeStaffPasswordReset(tx *gorm.DB, ch challenge, password string) error {
	var locked challenge
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&locked, "id=?", ch.ID).Error; err != nil {
		return err
	}
	if locked.CompletedAt != nil || !locked.ExpiresAt.After(time.Now()) {
		return organization.ErrInvalidVerification
	}
	version, err := strconv.ParseInt(locked.DisplayName, 10, 64)
	if err != nil {
		return organization.ErrInvalidVerification
	}
	if err = a.resetStaffPassword(tx, locked.IntentID, version, password); err != nil {
		return err
	}
	return tx.Model(&locked).Update("completed_at", time.Now().UTC()).Error
}

func (a *Application) resetStaffPassword(tx *gorm.DB, id string, version int64, password string) error {
	var staff Staff
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&staff, "id=? AND status='active'", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return organization.ErrInvalidVerification
	}
	if err != nil {
		return err
	}
	if staff.Version != version {
		return organization.ErrInvalidVerification
	}
	hash, err := organization.HashPassword(password)
	if err != nil {
		return err
	}
	if err = tx.Model(&staff).Updates(map[string]any{"password_hash": hash, "version": staff.Version + 1, "must_change_password": false, "email_verified": true}).Error; err != nil {
		return err
	}
	return tx.Where("kind='staff' AND subject_id=?", staff.ID).Delete(&browserSession{}).Error
}
