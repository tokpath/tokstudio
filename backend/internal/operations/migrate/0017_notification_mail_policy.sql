ALTER TABLE operations_notifications ADD COLUMN email_key TEXT NOT NULL DEFAULT '';

-- The immutable commerce event identifies legacy mail for actual funding failures.
-- Keep one email per cycle and prefer an already accepted submission.
DO $$
BEGIN
 IF to_regclass('commerce_events') IS NOT NULL THEN
  WITH shortfalls AS (
   SELECT n.id,
    'renewal-funds:failed:' || e.aggregate_id::text || ':' ||
      (extract(epoch FROM (e.payload->>'cycle_due_at')::timestamptz) * 1000000)::bigint::text AS email_key,
    row_number() OVER (
     PARTITION BY n.recipient_id,e.aggregate_id,(e.payload->>'cycle_due_at')::timestamptz
     ORDER BY (d.state='accepted') DESC,n.created_at DESC,n.id DESC
    ) AS position
   FROM commerce_events e
   JOIN commerce_subscriptions s ON s.id=e.aggregate_id
   JOIN operations_notifications n ON n.business_key='commerce:' || e.id::text
    AND n.recipient_id=s.customer_id AND n.reference='subscription:' || s.id::text
   JOIN operations_deliveries d ON d.notification_id=n.id
   WHERE e.kind='renewal.insufficient_funds' AND e.payload->>'cycle_due_at' IS NOT NULL
  )
  UPDATE operations_notifications n SET email_key=shortfalls.email_key
  FROM shortfalls WHERE n.id=shortfalls.id AND shortfalls.position=1;
 END IF;
END $$;

CREATE UNIQUE INDEX operations_notification_email_cycle
 ON operations_notifications(recipient_id,email_key) WHERE email_key<>'';

UPDATE operations_deliveries d
SET state='suppressed',error_code='in_app_only',lease_until=NULL,message_ciphertext=''
FROM operations_notifications n
WHERE n.id=d.notification_id AND n.email_key='' AND d.state<>'accepted';
