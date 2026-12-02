ALTER TABLE usage_attempts
 ADD COLUMN reference_cost_recorded_at timestamptz,
 ADD COLUMN reported_cost_recorded_at timestamptz;

UPDATE usage_attempts
 SET reference_cost_recorded_at=CASE WHEN reference_cost_amount IS NOT NULL THEN cost_recorded_at END,
     reported_cost_recorded_at=CASE WHEN reported_cost_amount IS NOT NULL THEN cost_recorded_at END
 WHERE cost_recorded_at IS NOT NULL
  AND (reference_cost_amount IS NOT NULL OR reported_cost_amount IS NOT NULL);
