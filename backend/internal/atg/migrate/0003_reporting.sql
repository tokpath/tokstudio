CREATE INDEX atg_sales_period ON atg_orders(operator_id,completed_at) WHERE status='completed';
CREATE INDEX atg_supply_period ON atg_supplies(supplier_id,received_at) WHERE reversed_at IS NULL;
CREATE INDEX atg_payout_period ON atg_payouts(operator_id,completed_at) WHERE status='paid';
