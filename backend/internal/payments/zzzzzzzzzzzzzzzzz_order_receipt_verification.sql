ALTER TABLE payments_verified_facts ADD COLUMN first_verified_at timestamptz,
    ADD COLUMN allocation_ready_at timestamptz;

-- Earlier provider observations can be backdated. Use the application's
-- existing database timestamps as the conservative bound for older facts.
UPDATE payments_verified_facts f SET first_verified_at=LEAST(f.fact_recovery_after,
    (SELECT v.created_at FROM payments_receipt_valuations v WHERE v.fact_id=f.id AND v.version=1));

UPDATE payments_verified_facts f SET allocation_ready_at=GREATEST(f.first_verified_at,v.created_at)
FROM payments_receipt_valuations v
WHERE f.kind='receipt' AND v.fact_id=f.id AND v.version=f.valuation_version AND v.paid_at IS NOT NULL;

ALTER TABLE payments_verified_facts ALTER COLUMN first_verified_at SET DEFAULT clock_timestamp(),
    ALTER COLUMN first_verified_at SET NOT NULL;

ALTER TABLE payments_intents ADD COLUMN kvoucher_payment_observed boolean NOT NULL DEFAULT false;

CREATE INDEX payments_inbox_receipt_by_order ON payments_webhook_inbox ((hint->>'order_id'),merchant_id)
    WHERE hint->>'kind'='receipt' OR hint->>'payment_observed'='true';
