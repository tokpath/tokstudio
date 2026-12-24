-- A non-final transfer hides payment actions but never constitutes a receipt.
-- Keep at most one observation per order, not a new row per block or scan.
ALTER TABLE atg_orders
 ADD COLUMN chain_seen_at timestamptz,
 ADD COLUMN chain_reference text NOT NULL DEFAULT '',
 ADD CONSTRAINT atg_chain_observation CHECK ((chain_seen_at IS NULL)=(chain_reference=''));
CREATE INDEX atg_usdt_observed ON atg_orders
 ((snapshot->'quote'->>'provider'),(snapshot->>'address'),chain_seen_at)
 WHERE chain_seen_at IS NOT NULL AND receipt_id IS NULL;
CREATE INDEX atg_unpaid_buyer ON atg_orders(customer_id,operator_id,expires_at)
 WHERE status='pending' AND receipt_id IS NULL;

-- A cursor may advance past an incomplete proof. Protect its original time
-- range until the existing proof retry succeeds, including after a restart.
ALTER TABLE atg_usdt_retries ADD COLUMN protect_from timestamptz,
 ADD COLUMN protect_until timestamptz, ADD COLUMN amount numeric(38,18);
UPDATE atg_usdt_retries r SET protect_from=w.started_at,protect_until=statement_timestamp()
 FROM atg_usdt_wallets w WHERE w.provider=r.provider AND w.address=r.address;
