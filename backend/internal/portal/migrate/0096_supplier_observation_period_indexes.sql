CREATE INDEX usage_reference_cost_period ON usage_attempts
 ((COALESCE(reference_cost_recorded_at,cost_recorded_at)),reference_cost_currency,id)
 WHERE reference_cost_amount IS NOT NULL;
CREATE INDEX usage_reported_cost_period ON usage_attempts
 ((COALESCE(reported_cost_recorded_at,cost_recorded_at)),reported_cost_currency,id)
 WHERE reported_cost_amount IS NOT NULL;
CREATE INDEX usage_supplier_attempts_started_period ON usage_attempts(provider_id,started_at);
