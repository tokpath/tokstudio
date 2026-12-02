CREATE UNIQUE INDEX commerce_campaign_delivery_conflicts ON commerce_events (aggregate_id)
WHERE kind='order.activity_delivery_conflict';
