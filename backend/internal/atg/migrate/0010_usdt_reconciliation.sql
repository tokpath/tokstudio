-- Per-wallet review, separate from the live cursor. Only TRON uses a
-- secondary account index. Never wake an address that has had no orders.
ALTER TABLE atg_usdt_wallets
 ADD COLUMN review_at timestamptz,
 ADD COLUMN review_until timestamptz,
 ADD COLUMN failures integer NOT NULL DEFAULT 0,
 ADD COLUMN review_failures integer NOT NULL DEFAULT 0;
UPDATE atg_usdt_wallets SET review_at=statement_timestamp()
 WHERE provider='usdt_trc20' AND started_at IS NOT NULL AND next_at IS NOT NULL;

-- Only unresolved proof failures live here. They are consumed by the same
-- chain reader, including after a restart. Never enqueue an order or a payment.
CREATE TABLE atg_usdt_retries (
 provider text NOT NULL, address text NOT NULL, reference text NOT NULL,
 block_number bigint NOT NULL CHECK (block_number>=0),
 attempts integer NOT NULL DEFAULT 1 CHECK (attempts>0),
 next_at timestamptz NOT NULL,
 PRIMARY KEY(provider,address,reference),
 FOREIGN KEY(provider,address) REFERENCES atg_usdt_wallets(provider,address)
);
CREATE INDEX atg_usdt_retries_due ON atg_usdt_retries(provider,address,next_at);
CREATE INDEX atg_usdt_recent_orders ON atg_orders
 ((snapshot->'quote'->>'provider'), (snapshot->>'address'), created_at DESC)
 INCLUDE (amount,expires_at) WHERE snapshot->>'address' IS NOT NULL;
