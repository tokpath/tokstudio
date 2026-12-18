-- One cursor per receiving wallet. There is no scheduled payment job per order.
-- A wallet stays assigned to its merchant while its old transfers are reconciled.
CREATE TABLE atg_usdt_wallets (
 provider text NOT NULL CHECK (provider IN ('usdt_trc20','usdt_bep20')),
 address text NOT NULL, operator_id uuid NOT NULL REFERENCES organization_operators(id),
 started_at timestamptz, through_at timestamptz, block_number bigint NOT NULL DEFAULT 0,
 next_at timestamptz, retired_at timestamptz, lease_until timestamptz,
 PRIMARY KEY(provider,address)
);
CREATE INDEX atg_usdt_due ON atg_usdt_wallets(provider,next_at) WHERE next_at IS NOT NULL;
CREATE INDEX atg_usdt_owner ON atg_usdt_wallets(operator_id) WHERE retired_at IS NULL;
CREATE TRIGGER atg_usdt_wake AFTER INSERT ON atg_orders
 FOR EACH ROW WHEN (NEW.snapshot->>'address' IS NOT NULL) EXECUTE FUNCTION atg_worker_wake('atg_usdt');
CREATE INDEX atg_usdt_amount ON atg_orders
 ((snapshot->'quote'->>'provider'), (snapshot->>'address'), amount, created_at DESC)
 WHERE snapshot->>'address' IS NOT NULL;
CREATE INDEX atg_usdt_waiting ON atg_orders
 ((snapshot->'quote'->>'provider'), (snapshot->>'address'), created_at DESC)
 WHERE snapshot->>'address' IS NOT NULL AND status IN ('pending','expired') AND receipt_id IS NULL;

-- A real deposit can have no matching order. Keep it visible to the recipient,
-- never guess an order or issue credit on an approximate match.
ALTER TABLE atg_receipts ALTER COLUMN order_id DROP NOT NULL,
 DROP CONSTRAINT atg_receipts_check,
 ADD CONSTRAINT atg_receipt_supplement CHECK (NOT supplied OR
   (resolved_at IS NOT NULL AND (resolved_by IS NOT NULL OR
     (provider IN ('usdt_trc20','usdt_bep20') AND exception_code='' AND staff_id IS NULL)))),
 ADD COLUMN receiving_address text NOT NULL DEFAULT '',
 ADD CONSTRAINT atg_receipt_has_order CHECK (order_id IS NOT NULL OR
   (provider IN ('usdt_trc20','usdt_bep20') AND exception_code='unmatched' AND NOT supplied));
CREATE UNIQUE INDEX atg_usdt_transfer_once ON atg_receipts(provider,reference)
 WHERE provider IN ('usdt_trc20','usdt_bep20');
CREATE INDEX atg_usdt_recorded ON atg_receipts(operator_id,provider,receiving_address,paid_at)
 WHERE receiving_address<>'';
