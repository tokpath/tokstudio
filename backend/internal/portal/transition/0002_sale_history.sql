-- This module runs in the same PostgreSQL transaction as the balance cutover.
-- History has no payment, fulfilment, invoice or notification writers.
-- Do not release or convert outstanding money on a schema change.
DO $$
BEGIN
 IF EXISTS (SELECT 1 FROM ledger_accounts WHERE unit='MONEY' AND
   (held<>0 OR (purpose IN ('customer:money','commission:available','commission:frozen',
    'receipt:unallocated','order:funds') AND balance<>0)))
 OR EXISTS(SELECT 1 FROM commerce_orders WHERE status IN ('pending','partial','paid'))
 OR EXISTS(SELECT 1 FROM cooperation_purchase_orders WHERE status IN ('awaiting_payment','paid'))
 OR EXISTS(SELECT 1 FROM incentives_withdrawals WHERE status IN ('requested','approved'))
 OR EXISTS(SELECT 1 FROM remediation_refund_legs WHERE state IN ('reserved','approved','executing','unknown'))
 OR EXISTS(SELECT 1 FROM cooperation_sales_commitments WHERE status='active')
 OR EXISTS(SELECT 1 FROM payments_verified_facts f WHERE f.kind='receipt' AND NOT EXISTS(
     SELECT FROM commerce_receipts r WHERE r.id::text=f.receipt_id AND r.operator_id::text=f.operator_id))
 OR EXISTS(SELECT 1 FROM payments_webhook_inbox WHERE processed_at IS NULL AND exhausted_at IS NULL)
 OR EXISTS(SELECT 1 FROM commerce_wallet_funding_lots WHERE reserved_money<>0)
 OR EXISTS(SELECT 1 FROM incentives_commission_funding_lots WHERE reserved_money<>0)
 THEN RAISE EXCEPTION 'Unsettled historical funds or payments require reconciliation before retirement'; END IF;
END $$;

-- A quote belongs to the document which accepted it. Unaccepted previews,
-- cart reset links, credentials and rendered checkout payloads are not facts.
CREATE TABLE history_orders(
 id uuid PRIMARY KEY,operator_id uuid NOT NULL REFERENCES organization_operators(id),
 responsible_id uuid NOT NULL,customer_id uuid,buyer_id uuid,brand_id uuid,
 kind text NOT NULL,name text,status text NOT NULL,quote_id uuid,product_id uuid,
 version bigint,contract_id text,terms text,terms_ref text,
 currency text,amount numeric NOT NULL,allocated numeric NOT NULL,
 paid_atg numeric NOT NULL,bonus_atg numeric NOT NULL,
 created_at timestamptz NOT NULL,expires_at timestamptz,closed_at timestamptz,
 completed_at timestamptz,reason text,conditions jsonb NOT NULL,
 CHECK((customer_id IS NULL)<>(buyer_id IS NULL))
);
CREATE INDEX history_orders_customer ON history_orders(customer_id,created_at DESC,id);
CREATE INDEX history_orders_operator ON history_orders(operator_id,created_at DESC,id);
CREATE INDEX history_orders_buyer ON history_orders(buyer_id,created_at DESC,id) WHERE buyer_id IS NOT NULL;
INSERT INTO history_orders
 SELECT o.id,o.original_operator_id,o.operator_id,o.customer_id,NULL,o.brand_id,o.kind,p.name,o.status,
 o.quote_id,q.package_id,q.version,NULL,q.terms_summary,q.terms_reference,
 nullif(o.monetary_snapshot->>'currency',''),o.due_money,o.external_allocated_money,o.paid_atg,
 o.package_gift_atg+o.merchant_gift_atg+o.kol_gift_atg,o.created_at,o.expires_at,o.closed_at,
 o.completed_at,nullif(o.exception_reason,''),
 jsonb_strip_nulls(jsonb_build_object('ownership_version',o.original_ownership_version,'period',o.period,'timezone',o.timezone,
 'subscription_id',o.subscription_id,'cycle_due_at',o.cycle_due_at,'amount_from_balance',o.internal_money,
 'amount_from_commission',o.commission_money,'package_bonus',o.package_gift_atg,'merchant_bonus',o.merchant_gift_atg,
 'kol_bonus',o.kol_gift_atg,'base_rate',o.monetary_snapshot->'atg_per_unit','offer_price',q.price_money,
 'payment_method',x.fee_quote->'method_name','payment_currency',x.fee_quote->'currency',
 'payer_fee',x.fee_quote->'fee_money','payer_total',x.fee_quote->'total_money','merchant_id',x.merchant_id,
 'payment_expiry',o.closed_for_payment_expiry,'payment_terminal',o.closed_for_payment_terminal,
 'reservation_expiry',o.closed_for_reservation_expiry,'delivery_id',d.id,'grant_id',d.grant_id,
 'delivered_at',d.delivered_at,'effective_at',d.effective_at,'benefit_expiry',d.expires_at))
 FROM commerce_orders o LEFT JOIN commerce_package_quotes q ON q.id=o.quote_id
 LEFT JOIN commerce_packages p ON p.id=q.package_id LEFT JOIN portal_order_checkout x ON x.order_id=o.id
 LEFT JOIN commerce_deliveries d ON d.order_id=o.id;
INSERT INTO history_orders
 SELECT o.id,o.supplier_id,o.supplier_id,NULL,o.buyer_id,NULL,'procurement',o.name,o.status,
 o.quote_id,NULL,o.quote_version,o.contract_attachment_id,o.terms_summary,o.terms_reference,
 nullif(o.monetary_snapshot->>'currency',''),o.due_money,o.allocated_money,o.paid_atg,o.gift_atg,
 o.created_at,o.expires_at,o.closed_at,o.completed_at,nullif(o.closure_reason,''),
 jsonb_strip_nulls(jsonb_build_object('exit_terms',o.exit_terms,'price',o.pricing_snapshot,
 'base_rate',o.monetary_snapshot->'atg_per_unit','closure_evidence',o.closure_evidence,
 'merchant_id',x.merchant_id,'staff_id',x.actor_id))
 FROM cooperation_purchase_orders o LEFT JOIN portal_procurement_checkouts x ON x.order_id=o.id;

-- One real transaction can cover several documents. Cash is counted only
-- once on the receipt. Applied amounts refer to the historical book unit.
CREATE TABLE history_receipts(
 id uuid PRIMARY KEY,operator_id uuid NOT NULL REFERENCES organization_operators(id),
 provider text NOT NULL,reference text NOT NULL,currency text NOT NULL,
 amount numeric NOT NULL,gross_book numeric NOT NULL,allocated_book numeric NOT NULL,
 payer_fee_book numeric,recipient_fee_book numeric,recipient_fee numeric,fee_status text NOT NULL,
 net_amount numeric,settlement_currency text,settlement_net numeric,
 paid_at timestamptz,observed_at timestamptz,registered_at timestamptz NOT NULL,
 verified_at timestamptz,settled_at timestamptz,verified_by text,verified_order_id uuid,
 network text,valuation_ref text,proof_ref text
);
CREATE INDEX history_receipts_operator ON history_receipts(operator_id,paid_at,id);
CREATE INDEX history_receipts_reference ON history_receipts(operator_id,reference);
INSERT INTO history_receipts
 SELECT id,operator_id,provider,provider_receipt_id,currency,original_amount::numeric,gross_money,
 allocated_money,payment_fee_money,fee_money,original_fee_amount,fee_status,original_net_amount,
 settlement_currency,settlement_net_amount,paid_at,observed_at,created_at,first_verified_at,settled_at,
 verified_by,verified_order_id,network,valuation_evidence,verification_evidence FROM commerce_receipts;
CREATE TABLE history_allocations(
 id uuid PRIMARY KEY,receipt_id uuid NOT NULL REFERENCES history_receipts(id),
 order_id uuid NOT NULL REFERENCES history_orders(id),amount numeric NOT NULL,created_at timestamptz NOT NULL,
 timing_proof text,source_id uuid
);
INSERT INTO history_allocations
 SELECT id,receipt_id,order_id,amount_money,created_at,timing_proof,NULL FROM commerce_receipt_allocations
 UNION ALL SELECT a.id,a.receipt_id,a.order_id,a.amount_money,a.created_at,r.timing_proof,a.receipt_reservation_id
 FROM cooperation_purchase_allocations a JOIN commerce_receipt_funds_reservations r
 ON r.id=a.receipt_reservation_id AND r.receipt_id=a.receipt_id;
CREATE INDEX history_allocation_order ON history_allocations(order_id);
CREATE INDEX history_allocation_receipt ON history_allocations(receipt_id);

-- The channel result is evidence, not a second payment. No request body,
-- reusable URL, signature secret or bank account is copied to this timeline.
CREATE TABLE history_channels(
 operator_ref text NOT NULL,merchant_ref text NOT NULL,order_ref text NOT NULL,
 kind text NOT NULL,source_ref text NOT NULL,channel_ref text,receipt_ref text,
 status text NOT NULL,terminal_status text,observed_at timestamptz,recorded_at timestamptz NOT NULL,
 review_ref text,reviewer text,PRIMARY KEY(kind,merchant_ref,source_ref)
);
CREATE INDEX history_channel_order ON history_channels(order_ref);
INSERT INTO history_channels
 SELECT operator_id,merchant_id,order_id,'payment',order_id,coalesce(nullif(kvoucher_order_no,''),provider_id),
 NULL,state,kvoucher_terminal_status,kvoucher_terminal_checked_at,created_at,NULL,NULL FROM payments_intents
 UNION ALL SELECT operator_id,merchant_id,order_id,'review',order_id,NULL,receipt_id,outcome,terminal_status,
 reviewed_at,reviewed_at,reference,actor_id FROM payments_kvoucher_review_resolutions
 UNION ALL SELECT operator_id,merchant_id,order_id,'refund',refund_id,provider_id,NULL,state,NULL,updated_at,
 created_at,business_refund_id,NULL FROM payments_refund_intents
 UNION ALL SELECT operator_id,merchant_id,order_id,'verified_'||kind,id,coalesce(fact->>'reference',fact->>'provider_receipt_id'),
 receipt_id,state,NULL,observed_at,coalesce(first_verified_at,observed_at),valuation_reason,NULL FROM payments_verified_facts
 UNION ALL SELECT c.operator_id,c.merchant_id,r.order_id,'refund_closure',c.execution_id,c.closure_id,NULL,
 'closed',NULL,c.closed_at,c.closed_at,c.business_refund_id,NULL
 FROM payments_refund_execution_closures c JOIN payments_refund_intents r
 ON (r.merchant_id,r.refund_id,r.operator_id)=(c.merchant_id,c.execution_id,c.operator_id)
 UNION ALL SELECT b.operator_id,b.merchant_id,f.order_id,'refund_link',b.fact_id,b.business_refund_id,f.receipt_id,
 'confirmed',NULL,b.created_at,b.created_at,NULL,NULL
 FROM payments_refund_fact_bindings b JOIN payments_verified_facts f
 ON (f.id,f.operator_id,f.merchant_id)=(b.fact_id,b.operator_id,b.merchant_id);

DO $$
BEGIN
 IF (SELECT count(*) FROM history_orders)<>(SELECT count(*) FROM commerce_orders)+(SELECT count(*) FROM cooperation_purchase_orders)
 OR EXISTS (SELECT 1 FROM history_orders WHERE quote_id IS NOT NULL AND kind<>'procurement' AND product_id IS NULL)
 OR (SELECT count(*) FROM history_receipts)<>(SELECT count(*) FROM commerce_receipts)
 OR (SELECT count(*) FROM history_allocations)<>(SELECT count(*) FROM commerce_receipt_allocations)+(SELECT count(*) FROM cooperation_purchase_allocations)
 OR (SELECT count(*) FROM history_orders WHERE conditions ? 'delivery_id')<>(SELECT count(*) FROM commerce_deliveries)
 OR EXISTS (SELECT FROM history_receipts r JOIN commerce_receipts c ON r.id=c.id
   WHERE (r.operator_id,r.currency,r.amount,r.paid_at,r.allocated_book)
      IS DISTINCT FROM (c.operator_id,c.currency,c.original_amount::numeric,c.paid_at,c.allocated_money))
 OR EXISTS (SELECT FROM history_orders h JOIN commerce_orders o USING(id)
    WHERE (h.operator_id,h.customer_id,h.amount,h.paid_atg,h.status) IS DISTINCT FROM
    (o.original_operator_id,o.customer_id,o.due_money,o.paid_atg,o.status))
 OR EXISTS (SELECT FROM history_orders h JOIN cooperation_purchase_orders o USING(id)
    WHERE (h.operator_id,h.buyer_id,h.amount,h.paid_atg,h.status) IS DISTINCT FROM
    (o.supplier_id,o.buyer_id,o.due_money,o.paid_atg,o.status))
 THEN RAISE EXCEPTION 'Historical sales and payment reconciliation failed'; END IF;
END $$;
