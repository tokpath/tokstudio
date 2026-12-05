CREATE UNIQUE INDEX commerce_manual_receipt_fee_confirmations ON commerce_events(operator_id,aggregate_id)
 WHERE kind='receipt.manual_fee_confirmed';
