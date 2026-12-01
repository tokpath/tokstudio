package portal

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/platform/mail"
	"gorm.io/gorm"
)

type portalMailPayload struct {
	MessageID      string     `json:"message_id"`
	VerificationID string     `json:"verification_id,omitempty"`
	GenerationID   string     `json:"generation_id,omitempty"`
	CodeKind       string     `json:"code_kind,omitempty"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
}

func (a *Application) enqueueVerificationMail(ctx context.Context, tx *gorm.DB, v emailVerification, code emailVerificationCode, kind string, message mail.Message) error {
	encoded, err := json.Marshal(message)
	if err != nil {
		return err
	}
	if err = a.writeTemporarySecret(ctx, a.temporaryKey("otp-mail", message.ID), string(encoded), v.ExpiresAt); err != nil {
		return err
	}
	payload, _ := json.Marshal(portalMailPayload{MessageID: message.ID, VerificationID: v.ID, GenerationID: v.GenerationID, CodeKind: code.Kind, ExpiresAt: &v.ExpiresAt})
	_, err = a.Jobs.EnqueueTx(tx, jobs.Input{Queue: "portal-mail", Kind: kind, BusinessKey: message.ID, Payload: payload, MaxAttempts: 12})
	return err
}

func (a *Application) runVerificationMail(ctx context.Context, owner string, job jobs.Job, p portalMailPayload) error {
	err := a.sendVerificationMail(ctx, p)
	if err != nil && p.ExpiresAt != nil && p.ExpiresAt.After(time.Now()) {
		return a.Jobs.Fail(ctx, job.ID, owner, job.Fence, "mail delivery unavailable")
	}
	if err = a.Jobs.Complete(ctx, job.ID, owner, job.Fence); err != nil {
		return err
	}
	a.deleteTemporary(ctx, a.temporaryKey("otp-mail", p.MessageID))
	return nil
}

func (a *Application) sendVerificationMail(ctx context.Context, p portalMailPayload) error {
	if p.ExpiresAt == nil || !p.ExpiresAt.After(time.Now()) {
		return nil
	}
	var verification emailVerification
	err := a.DB.WithContext(ctx).Select("generation_id", "expires_at").Take(&verification,
		"id=? AND generation_id=? AND completed_at IS NULL AND expires_at>clock_timestamp()", p.VerificationID, p.GenerationID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if a.Redis == nil {
		return errTemporaryUnavailable
	}
	deadline := verification.ExpiresAt
	if p.ExpiresAt.Before(deadline) {
		deadline = *p.ExpiresAt
	}
	mailCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	lookup, cancelLookup := context.WithTimeout(mailCtx, 2*time.Second)
	active, err := a.Redis.HExists(lookup, a.verificationCacheKey(verification), p.CodeKind).Result()
	cancelLookup()
	if err != nil {
		return errTemporaryUnavailable
	}
	if !active {
		return nil
	}
	plain, found, err := a.readTemporarySecret(mailCtx, a.temporaryKey("otp-mail", p.MessageID))
	if err != nil {
		return err
	}
	if !found {
		return errTemporaryUnavailable
	}
	var message mail.Message
	if json.Unmarshal([]byte(plain), &message) != nil || message.ID != p.MessageID {
		return errTemporaryUnavailable
	}
	return a.Mail.Send(mailCtx, message)
}
