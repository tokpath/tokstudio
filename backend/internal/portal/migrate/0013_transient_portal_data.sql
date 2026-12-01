-- These unconfirmed challenges and previews can be reissued after deployment.
DELETE FROM durable_jobs j USING portal_messages m, portal_email_verification_codes c
WHERE j.queue='portal-mail' AND j.payload->>'message_id'=m.id::text AND m.subject_id=c.id;
DELETE FROM portal_messages m USING portal_email_verification_codes c WHERE m.subject_id=c.id;
DROP TABLE portal_email_verification_codes;
DELETE FROM portal_email_verifications;
ALTER TABLE portal_email_verifications
 DROP COLUMN generation,
 DROP COLUMN failed_attempts,
 ADD COLUMN generation_id uuid NOT NULL,
 ADD COLUMN intent_id uuid,
 ADD COLUMN purge_after timestamptz NOT NULL;
CREATE INDEX portal_email_verifications_purge ON portal_email_verifications(purge_after,id);

DROP TABLE portal_order_quotes;
DROP TABLE portal_security_attempts;
DELETE FROM portal_commands WHERE scope LIKE 'quote:%'
 OR scope LIKE 'registration-code:%' OR scope LIKE 'registration-resend:%'
 OR scope LIKE 'password-reset-code:%' OR scope LIKE 'password-reset-resend:%'
 OR (response='null'::jsonb AND (scope LIKE 'verify:%' OR scope LIKE 'password-complete:%'));

CREATE INDEX portal_commands_transient_age ON portal_commands(created_at,scope,business_key)
 WHERE scope LIKE 'registration-code:%' OR scope LIKE 'registration-resend:%'
 OR scope LIKE 'password-reset-code:%' OR scope LIKE 'password-reset-resend:%'
 OR scope LIKE 'subscription-oauth:%' OR scope LIKE 'mail-test:%';
CREATE INDEX portal_commands_invite_link_age ON portal_commands(created_at,scope,business_key)
 WHERE (scope LIKE 'staff-invite:%' OR scope LIKE 'first-owner-invite:%')
 AND response->>'status'='invitation_created' AND jsonb_exists(response,'access_url');
CREATE INDEX portal_challenges_expiry ON portal_challenges(expires_at,id);
CREATE INDEX portal_messages_expiry ON portal_messages(expires_at,id);
CREATE INDEX portal_verification_jobs_expiry ON durable_jobs(created_at,id)
 WHERE queue='portal-mail' AND status IN ('completed','dead') AND jsonb_exists(payload,'verification_id');
CREATE INDEX organization_access_tokens_expiry ON organization_access_tokens(expires_at,id);
CREATE INDEX organization_google_states_expiry ON organization_google_states(expires_at,id);
CREATE INDEX organization_google_tests_expiry ON organization_google_tests(expires_at,id);
CREATE INDEX organization_registration_unused_password ON organization_registration_intents(expires_at,id)
 WHERE purpose='registration' AND status='pending' AND password_hash<>'';
