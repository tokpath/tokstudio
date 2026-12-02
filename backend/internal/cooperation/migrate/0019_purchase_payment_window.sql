ALTER TABLE cooperation_purchase_orders
 ADD COLUMN hold_expires_at timestamptz GENERATED ALWAYS AS
  (((created_at AT TIME ZONE 'UTC') + interval '1 hour') AT TIME ZONE 'UTC') STORED,
 ADD COLUMN closed_at timestamptz,
 ADD COLUMN closure_reason text NOT NULL DEFAULT '',
 ADD COLUMN closure_evidence text NOT NULL DEFAULT '';

-- Only still-unpaid commitments adopt the new operational deadline. Keep
-- deadlines on paid and historical orders as originally accepted.
UPDATE cooperation_purchase_orders SET expires_at=created_at+interval '20 minutes'
 WHERE status='awaiting_payment' AND expires_at>=TIMESTAMPTZ '9999-01-01 00:00:00+00';

CREATE INDEX cooperation_purchase_orders_unpaid_hold_due
 ON cooperation_purchase_orders(hold_expires_at,id)
 WHERE status='awaiting_payment' AND allocated_money=0;
