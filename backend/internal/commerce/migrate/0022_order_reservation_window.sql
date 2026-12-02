ALTER TABLE commerce_orders ADD COLUMN closed_for_reservation_expiry boolean NOT NULL DEFAULT false,
    ADD COLUMN closed_for_payment_terminal boolean NOT NULL DEFAULT false;

UPDATE commerce_orders SET expires_at=created_at+interval '20 minutes'
WHERE status='pending' AND expires_at>created_at+interval '20 minutes';

ALTER TABLE commerce_receipts ADD COLUMN first_verified_at timestamptz,
    ADD COLUMN verified_order_id uuid,
    ADD COLUMN allocation_ready_at timestamptz;
UPDATE commerce_receipts SET first_verified_at=created_at;
ALTER TABLE commerce_receipts ALTER COLUMN first_verified_at SET DEFAULT clock_timestamp(),
    ALTER COLUMN first_verified_at SET NOT NULL;

CREATE INDEX commerce_receipts_verified_order ON commerce_receipts (verified_order_id,operator_id)
    WHERE verified_order_id IS NOT NULL;
