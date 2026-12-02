package commerce

// RetailOnlineReceiptClaimsSQL finds online payment evidence for the original order (alias o).
const RetailOnlineReceiptClaimsSQL = `EXISTS (SELECT 1 FROM payments_verified_facts f WHERE f.order_id=o.id::text AND f.kind='receipt'
 AND f.operator_id IN (o.operator_id::text,o.original_operator_id::text))
 OR EXISTS (SELECT 1 FROM payments_intents i WHERE i.order_id=o.id::text AND i.kvoucher_payment_observed
  AND i.operator_id IN (o.operator_id::text,o.original_operator_id::text))
 OR EXISTS (SELECT 1 FROM payments_webhook_inbox h JOIN payments_merchants m ON m.id=h.merchant_id
  WHERE h.hint->>'order_id'=o.id::text AND m.operator_id IN (o.operator_id::text,o.original_operator_id::text)
  AND (h.hint->>'kind'='receipt' OR h.hint->>'payment_observed'='true'))`

// RetailDeliverableReceiptSQL matches an original order (alias o) to a
// complete, timely receipt that can still be used for delivery.
const RetailDeliverableReceiptSQL = `FROM commerce_receipts r
 LEFT JOIN payments_verified_facts f ON f.kind='receipt' AND f.order_id=o.id::text AND f.operator_id=o.operator_id::text AND f.receipt_id=r.id::text
 WHERE r.operator_id=o.operator_id AND r.verified_order_id=o.id
 AND r.allocation_ready_at<o.created_at+interval '1 hour' AND COALESCE(r.paid_at,r.observed_at)<=o.expires_at
 AND r.allocated_money=0 AND r.gross_money-r.payment_fee_money=o.due_money-o.internal_money-o.commission_money
 AND (f.id IS NOT NULL OR (r.provider='manual' AND NOT (` + RetailOnlineReceiptClaimsSQL + `)))
 AND NOT EXISTS (SELECT 1 FROM payments_intents i WHERE i.operator_id=f.operator_id AND i.merchant_id=f.merchant_id
  AND i.order_id=f.order_id AND i.kvoucher_terminal_status='refunded')
 AND NOT EXISTS (SELECT 1 FROM payments_kvoucher_review_resolutions v WHERE v.operator_id=f.operator_id
  AND v.merchant_id=f.merchant_id AND v.order_id=f.order_id AND v.outcome='refunded')`
