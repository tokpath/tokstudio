CREATE INDEX incentives_campaign_reservations_by_merchant ON incentives_order_snapshots (merchant_campaign_id)
WHERE status IN ('reserved','released') AND merchant_campaign_id IS NOT NULL;

CREATE INDEX incentives_campaign_reservations_by_kol ON incentives_order_snapshots (kol_campaign_id)
WHERE status IN ('reserved','released') AND kol_campaign_id IS NOT NULL;

CREATE INDEX incentives_campaign_reservations_by_kol_customer ON incentives_order_snapshots (operator_id,kol_customer_id,customer_id)
WHERE status IN ('reserved','released') AND kol_customer_id IS NOT NULL;

CREATE INDEX incentives_reserved_activity_orders ON incentives_order_snapshots (operator_id,customer_id,order_id)
WHERE status='reserved' AND (merchant_campaign_id IS NOT NULL OR kol_campaign_id IS NOT NULL);
