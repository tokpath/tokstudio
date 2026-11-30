CREATE TABLE portal_email_verifications (
 id uuid PRIMARY KEY,
 brand_id uuid NOT NULL REFERENCES organization_brands(id),
 kind text NOT NULL CHECK(kind IN ('registration','password_reset')),
 email text NOT NULL,
 display_name text NOT NULL DEFAULT '',
 generation integer NOT NULL CHECK(generation>0),
 failed_attempts integer NOT NULL DEFAULT 0 CHECK(failed_attempts BETWEEN 0 AND 5),
 expires_at timestamptz NOT NULL,
 completed_at timestamptz,
 created_at timestamptz NOT NULL
);

CREATE TABLE portal_email_verification_codes (
 id uuid PRIMARY KEY,
 verification_id uuid NOT NULL REFERENCES portal_email_verifications(id) ON DELETE CASCADE,
 generation integer NOT NULL CHECK(generation>0),
 kind text NOT NULL CHECK(kind IN ('registration','password_reset','staff_password_reset')),
 intent_id uuid NOT NULL,
 code_hash text NOT NULL,
 proof_cipher text NOT NULL DEFAULT '',
 credential_version bigint NOT NULL DEFAULT 0,
 used_at timestamptz,
 UNIQUE(verification_id,generation,kind),
 UNIQUE(verification_id,code_hash)
);

CREATE INDEX portal_messages_pending_subject ON portal_messages(subject_id) WHERE status='pending';
CREATE INDEX portal_email_verifications_recipient ON portal_email_verifications(brand_id,kind,email,expires_at DESC,id DESC);
