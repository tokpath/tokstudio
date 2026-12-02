CREATE TABLE payments_kvoucher_review_resolutions (
 merchant_id text NOT NULL,
 order_id text NOT NULL,
 operator_id text NOT NULL,
 terminal_status text NOT NULL CHECK (terminal_status IN ('expired','rejected','refunded')),
 outcome text NOT NULL CHECK (outcome IN ('unpaid','refunded')),
 receipt_id text,
 reference text NOT NULL,
 verification jsonb NOT NULL,
 actor_id text NOT NULL,
 reviewed_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (merchant_id,order_id,terminal_status),
 FOREIGN KEY (merchant_id,order_id) REFERENCES payments_intents(merchant_id,order_id)
);
CREATE UNIQUE INDEX payments_kvoucher_refund_reference
 ON payments_kvoucher_review_resolutions(merchant_id,reference) WHERE outcome='refunded';
CREATE INDEX payments_receipt_facts_by_receipt
 ON payments_verified_facts(operator_id,receipt_id) WHERE kind='receipt' AND COALESCE(receipt_id,'')<>'';
