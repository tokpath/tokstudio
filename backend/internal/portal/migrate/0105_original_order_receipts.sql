-- Link receipts whose original order was already established by payment evidence.
WITH timing AS (
    SELECT aggregate_id,max(created_at) AS confirmed_at FROM commerce_events
    WHERE kind IN ('receipt.payment_time_confirmed','receipt.observation_confirmed') GROUP BY aggregate_id
)
UPDATE commerce_receipts r SET verified_order_id=f.order_id,
    first_verified_at=LEAST(r.first_verified_at,f.first_verified_at),
    allocation_ready_at=CASE WHEN r.allocated_money=0 AND (
        EXISTS (SELECT 1 FROM commerce_orders o WHERE o.id=f.order_id AND o.operator_id=r.operator_id AND o.status='pending'
            AND r.gross_money-r.payment_fee_money=o.due_money-o.internal_money-o.commission_money
            AND COALESCE(r.paid_at,r.observed_at)<=o.expires_at)
        OR EXISTS (SELECT 1 FROM cooperation_purchase_orders o WHERE o.id=f.order_id AND o.supplier_id=r.operator_id AND o.status='awaiting_payment'
            AND r.gross_money-r.payment_fee_money=o.due_money AND COALESCE(r.paid_at,r.observed_at)<=o.expires_at)
    ) THEN GREATEST(r.created_at,f.first_verified_at,timing.confirmed_at) END
FROM (SELECT CASE WHEN pg_input_is_valid(receipt_id,'uuid') THEN receipt_id::uuid END AS receipt_id,
        operator_id,CASE WHEN pg_input_is_valid(min(order_id),'uuid') THEN min(order_id)::uuid END AS order_id,
        min(first_verified_at) AS first_verified_at
      FROM payments_verified_facts WHERE kind='receipt' AND receipt_id IS NOT NULL
      GROUP BY receipt_id,operator_id HAVING count(DISTINCT order_id)=1) f
LEFT JOIN timing ON timing.aggregate_id=f.receipt_id
WHERE r.id=f.receipt_id AND r.operator_id::text=f.operator_id AND f.order_id IS NOT NULL;
