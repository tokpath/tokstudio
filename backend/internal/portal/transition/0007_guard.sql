-- A mismatch rolls back the original retirement, not just this check.
DO $$
DECLARE changed text;
BEGIN
 SELECT source INTO changed FROM (
    (TABLE protected_before EXCEPT ALL TABLE unchanged_at_cutover)
    UNION ALL (TABLE unchanged_at_cutover EXCEPT ALL TABLE protected_before)
 ) delta LIMIT 1;
 IF changed IS NOT NULL THEN RAISE EXCEPTION 'Protected business facts changed in %',changed; END IF;
 IF EXISTS(
  SELECT FROM expected_accounts x FULL JOIN ledger_accounts a USING(operator_id,owner_id,purpose,unit)
  WHERE a.id IS NULL OR x.operator_id IS NULL OR
   (x.balance,x.held,x.available) IS DISTINCT FROM (a.balance,a.held,a.balance-a.held)
 ) THEN RAISE EXCEPTION 'Balance, reserve or availability mismatch by owner and unit'; END IF;
 IF EXISTS(SELECT FROM history_allocations a JOIN history_receipts r ON r.id=a.receipt_id
   JOIN history_orders o ON o.id=a.order_id
   WHERE r.operator_id<>o.operator_id AND r.operator_id<>o.responsible_id)
 OR EXISTS (SELECT FROM history_orders o WHERE o.allocated<>(SELECT coalesce(sum(a.amount),0)
    FROM history_allocations a WHERE a.order_id=o.id))
 THEN RAISE EXCEPTION 'Historical receipt ownership or allocation does not reconcile'; END IF;
END $$;
DROP VIEW unchanged_at_cutover;

-- The whole-row qualification hash above includes the original values.
-- Remove retired amounts only after both progress and ownership match.
DO $$
BEGIN
 IF EXISTS(SELECT 1 FROM incentives_qualification_accounts q
   WHERE (q.confirmed_money<>0 OR q.pending_offset_money<>0)
   AND NOT EXISTS(SELECT 1 FROM history_events h WHERE h.kind='qualification_balance'
     AND h.source_key=q.operator_id::text||'/'||q.customer_id AND h.operator_id=q.original_operator_id
     AND h.amount=q.confirmed_money AND h.quantity=q.paid_atg
     AND (h.details->>'pending_offset')::numeric=q.pending_offset_money))
 THEN RAISE EXCEPTION 'Historical qualification evidence missing'; END IF;
END $$;
ALTER TABLE incentives_qualification_accounts DROP COLUMN confirmed_money, DROP COLUMN pending_offset_money;
