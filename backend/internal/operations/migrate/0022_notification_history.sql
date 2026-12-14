-- In-app notices are the only active delivery channel. Keep the outcome
-- of an older SMTP submission without restoring its queue or message body.
ALTER TABLE operations_notifications
 ADD COLUMN mail_state text,
 ADD COLUMN mail_attempts integer,
 ADD COLUMN mail_error_code text,
 ADD COLUMN mail_accepted_at timestamptz;
UPDATE operations_notifications n SET mail_state=d.state,mail_attempts=d.attempts,
 mail_error_code=d.error_code,mail_accepted_at=d.accepted_at
 FROM operations_deliveries d WHERE d.notification_id=n.id;
