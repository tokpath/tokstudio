-- One ordered method list per merchant. Existing bank instructions are a
-- single enabled offline method, never treated as an online confirmation.
ALTER TABLE atg_settings ADD COLUMN methods jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(methods)='array');
UPDATE atg_settings SET methods=jsonb_build_array(jsonb_build_object('id','bank','name','Bank transfer',
 'currencies',currencies,'enabled',true,'instructions',instructions,'provider','offline'))
WHERE btrim(instructions)<>'';
ALTER TABLE atg_settings DROP COLUMN instructions;

CREATE TABLE atg_receipts(
 id uuid PRIMARY KEY, operator_id uuid NOT NULL REFERENCES organization_operators(id),
 order_id uuid NOT NULL REFERENCES atg_orders(id), reference text NOT NULL, currency text NOT NULL,
 amount numeric(38,18) NOT NULL CHECK(amount>0), staff_id uuid, note text NOT NULL DEFAULT '',
 provider text NOT NULL, paid_at timestamptz, notified_at timestamptz, created_at timestamptz NOT NULL,
 exception_code text NOT NULL DEFAULT '', resolved_at timestamptz, resolved_by uuid,
 resolution text NOT NULL DEFAULT '', supplied boolean NOT NULL DEFAULT false,
 UNIQUE(operator_id,reference), UNIQUE(order_id,id),
 CHECK(NOT supplied OR (resolved_at IS NOT NULL AND resolved_by IS NOT NULL))
);
CREATE INDEX atg_receipts_unresolved ON atg_receipts(operator_id,created_at DESC,id DESC)
 WHERE resolved_at IS NULL AND exception_code<>'';
CREATE INDEX atg_receipts_by_operator ON atg_receipts(operator_id,paid_at,id);
ALTER TABLE atg_orders ADD COLUMN receipt_id uuid, ADD COLUMN next_check_at timestamptz,
 ADD COLUMN retry_at timestamptz, ADD COLUMN delivery_error text NOT NULL DEFAULT '',
 ADD COLUMN retry_count integer NOT NULL DEFAULT 0;
INSERT INTO atg_receipts(id,operator_id,order_id,reference,currency,amount,staff_id,note,provider,created_at,
 exception_code,resolved_at,resolved_by,resolution)
SELECT id,operator_id,order_id,reference,currency,amount,staff_id,note,'offline',created_at,'legacy',resolved_at,resolved_by,resolution
 FROM atg_payment_exceptions;
-- Historical offline orders lack a separate bank timestamp. Only the
-- recording time can be inferred from their atomic delivery.
INSERT INTO atg_receipts(id,operator_id,order_id,reference,currency,amount,staff_id,note,provider,created_at)
 SELECT gen_random_uuid(),operator_id,id,reference,currency,amount,staff_id,note,'offline',completed_at
 FROM atg_orders WHERE status='completed';
UPDATE atg_orders o SET receipt_id=r.id FROM atg_receipts r WHERE r.order_id=o.id AND r.exception_code='';
UPDATE atg_orders SET snapshot=jsonb_set(snapshot,'{quote}',(snapshot->'quote')||
 '{"method_id":"bank","method_name":"Bank transfer","provider":"offline"}'::jsonb);
ALTER TABLE atg_orders DROP CONSTRAINT atg_orders_check1, DROP COLUMN reference, DROP COLUMN staff_id, DROP COLUMN note,
 ADD CONSTRAINT atg_orders_linked_receipt FOREIGN KEY(id,receipt_id) REFERENCES atg_receipts(order_id,id),
 ADD CONSTRAINT atg_orders_delivery CHECK(
   (status<>'completed' OR credit_journal_id IS NOT NULL) AND
   (credit_journal_id IS NOT NULL)=(completed_at IS NOT NULL) AND
   (completed_at IS NULL OR (status<>'pending' AND receipt_id IS NOT NULL))
 );
DROP TABLE atg_payment_exceptions;
CREATE INDEX atg_orders_due_delivery ON atg_orders(retry_at) WHERE retry_at IS NOT NULL;
CREATE INDEX atg_orders_due_payment ON atg_orders(next_check_at) WHERE next_check_at IS NOT NULL;
DROP INDEX atg_order_campaign,atg_order_limit;
CREATE INDEX atg_order_campaign ON atg_orders(campaign_id,customer_id) WHERE campaign_id IS NOT NULL AND (completed_at IS NOT NULL OR status='pending');
CREATE INDEX atg_order_limit ON atg_orders(operator_id,promoter_id,customer_id) WHERE campaign_id IS NOT NULL AND (completed_at IS NOT NULL OR status='pending');
CREATE TRIGGER atg_order_retry AFTER UPDATE OF retry_at,next_check_at ON atg_orders
 FOR EACH ROW WHEN (NEW.retry_at IS NOT NULL OR NEW.next_check_at IS NOT NULL)
 EXECUTE FUNCTION atg_worker_wake('atg_orders');
DROP INDEX atg_sales_period;
CREATE INDEX atg_sales_period ON atg_orders(operator_id,completed_at) WHERE completed_at IS NOT NULL;
