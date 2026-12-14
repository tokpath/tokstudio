-- The standalone usage module can now stop writing procurement fields.
-- The final cross-module transition moves old evidence before dropping them.
ALTER TABLE usage_requests ALTER COLUMN supply_holds DROP NOT NULL;
ALTER TABLE usage_attempts ALTER COLUMN cost_status DROP NOT NULL, ALTER COLUMN cost_status DROP DEFAULT;

ALTER TABLE usage_charge_corrections ALTER COLUMN paid_money DROP NOT NULL;
