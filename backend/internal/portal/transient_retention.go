package portal

import (
	"context"
	"errors"
	"time"
)

func (a *Application) purgeExpiredTransientPortalData(ctx context.Context, at time.Time, limit int) error {
	if limit < 1 || limit > 1000 {
		limit = 100
	}
	if now := time.Now(); at.IsZero() || at.After(now) {
		at = now
	}
	// Each batch can make progress if another table is blocked by an active command.
	db := a.DB.WithContext(ctx)
	return errors.Join(
		db.Exec(`DELETE FROM portal_email_verifications WHERE id IN (
			SELECT id FROM portal_email_verifications WHERE purge_after<=?
			ORDER BY purge_after,id LIMIT ? FOR UPDATE SKIP LOCKED)`, at, limit).Error,
		db.Exec(`UPDATE organization_registration_intents SET password_hash='' WHERE id IN (
			SELECT i.id FROM organization_registration_intents i
			WHERE i.purpose='registration' AND i.status='pending' AND i.password_hash<>'' AND i.expires_at<=?
			AND NOT EXISTS (SELECT 1 FROM incentives_registration_promises p WHERE p.intent_id=i.id AND p.status='reserved')
			ORDER BY i.expires_at,i.id LIMIT ? FOR UPDATE OF i SKIP LOCKED)`, at.Add(-verificationResendWindow), limit).Error,
		db.Exec(`DELETE FROM portal_commands WHERE (scope,business_key) IN (
			SELECT scope,business_key FROM portal_commands WHERE created_at<=?
			AND (scope LIKE 'registration-code:%' OR scope LIKE 'registration-resend:%'
			OR scope LIKE 'password-reset-code:%' OR scope LIKE 'password-reset-resend:%'
			OR scope LIKE 'mail-test:%')
			ORDER BY created_at,scope,business_key LIMIT ? FOR UPDATE SKIP LOCKED)`, at.Add(-verificationResendWindow-verificationCodeLifetime), limit).Error,
		db.Exec(`DELETE FROM portal_commands WHERE (scope,business_key) IN (
			SELECT scope,business_key FROM portal_commands WHERE scope LIKE 'subscription-oauth:%' AND created_at<=?
			ORDER BY created_at,scope,business_key LIMIT ? FOR UPDATE SKIP LOCKED)`, at.Add(-10*time.Minute), limit).Error,
		db.Exec(`UPDATE portal_commands SET response=(response-'access_url') || jsonb_build_object('message','此邀请链接已失效。若对方尚未加入，请重新邀请。')
			WHERE (scope,business_key) IN (SELECT scope,business_key FROM portal_commands
			WHERE (scope LIKE 'staff-invite:%' OR scope LIKE 'first-owner-invite:%')
			AND response->>'status'='invitation_created' AND jsonb_exists(response,'access_url') AND created_at<=?
			ORDER BY created_at,scope,business_key LIMIT ? FOR UPDATE SKIP LOCKED)`, at.Add(-72*time.Hour), limit).Error,
		db.Exec(`DELETE FROM portal_challenges WHERE id IN (
			SELECT id FROM portal_challenges WHERE expires_at<=? ORDER BY expires_at,id LIMIT ? FOR UPDATE SKIP LOCKED)`, at, limit).Error,
		db.Exec(`UPDATE portal_messages SET ciphertext='',status='expired' WHERE id IN (
			SELECT id FROM portal_messages WHERE expires_at<=? AND ciphertext<>''
			ORDER BY expires_at,id LIMIT ? FOR UPDATE SKIP LOCKED)`, at, limit).Error,
		db.Exec(`DELETE FROM durable_jobs WHERE id IN (SELECT id FROM durable_jobs
			WHERE queue='portal-mail' AND status IN ('completed','dead') AND jsonb_exists(payload,'verification_id')
			AND created_at<=? AND (payload->>'expires_at')::timestamptz<=?
			ORDER BY created_at,id LIMIT ? FOR UPDATE SKIP LOCKED)`, at.Add(-verificationCodeLifetime), at, limit).Error,
		db.Exec(`DELETE FROM durable_jobs WHERE id IN (
			SELECT j.id FROM portal_messages m JOIN durable_jobs j ON j.business_key=m.id::text
			WHERE m.expires_at<=? AND j.queue='portal-mail' AND j.status IN ('completed','dead')
			AND j.kind IN ('verification','staff_invitation','staff_password_reset')
			ORDER BY m.expires_at,j.id LIMIT ? FOR UPDATE OF j SKIP LOCKED)`, at, limit).Error,
		db.Exec(`DELETE FROM portal_messages WHERE id IN (
			SELECT m.id FROM portal_messages m WHERE m.expires_at<=?
			AND NOT EXISTS (SELECT 1 FROM durable_jobs j WHERE j.queue='portal-mail'
			AND j.kind IN ('verification','staff_invitation','staff_password_reset')
			AND j.business_key=m.id::text AND j.status<>'completed')
			ORDER BY m.expires_at,m.id LIMIT ? FOR UPDATE OF m SKIP LOCKED)`, at, limit).Error,
		db.Exec(`DELETE FROM portal_sessions WHERE token_hash IN (
			SELECT token_hash FROM portal_sessions WHERE expires_at<=? ORDER BY expires_at,token_hash LIMIT ? FOR UPDATE SKIP LOCKED)`, at, limit).Error,
		db.Exec(`DELETE FROM organization_access_tokens WHERE id IN (
			SELECT id FROM organization_access_tokens WHERE expires_at<=? ORDER BY expires_at,id LIMIT ? FOR UPDATE SKIP LOCKED)`, at, limit).Error,
		db.Exec(`DELETE FROM organization_google_states WHERE id IN (
			SELECT id FROM organization_google_states WHERE expires_at<=? ORDER BY expires_at,id LIMIT ? FOR UPDATE SKIP LOCKED)`, at, limit).Error,
		db.Exec(`DELETE FROM organization_google_tests WHERE id IN (
			SELECT id FROM organization_google_tests WHERE expires_at<=? ORDER BY expires_at,id LIMIT ? FOR UPDATE SKIP LOCKED)`, at, limit).Error,
		db.Exec(`DELETE FROM portal_subscription_oauth WHERE state_hash IN (
			SELECT state_hash FROM portal_subscription_oauth WHERE expires_at<=? ORDER BY expires_at,state_hash LIMIT ? FOR UPDATE SKIP LOCKED)`, at, limit).Error,
	)
}
