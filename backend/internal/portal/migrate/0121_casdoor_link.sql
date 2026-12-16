ALTER TABLE portal_email_verifications
    DROP CONSTRAINT portal_email_verifications_kind_check,
    ADD CONSTRAINT portal_email_verifications_kind_check
        CHECK (kind IN ('registration', 'password_reset', 'casdoor_link'));
