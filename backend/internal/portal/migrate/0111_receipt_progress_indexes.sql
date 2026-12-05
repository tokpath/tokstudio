CREATE INDEX commerce_receipts_operator_id ON commerce_receipts(operator_id,id);
CREATE INDEX commerce_receipts_allocated_page ON commerce_receipts(operator_id,id)
WHERE allocated_money=gross_money;
CREATE INDEX commerce_receipt_allocations_by_receipt ON commerce_receipt_allocations(receipt_id);
CREATE INDEX cooperation_purchase_allocations_by_receipt ON cooperation_purchase_allocations(receipt_id);
CREATE INDEX remediation_chargebacks_unallocatable_receipt ON remediation_chargebacks(operator_id,receipt_id)
WHERE state IN ('disputed','invalid_payment');
