-- An attempt selected under the request deadline can be settled after a worker interruption.
ALTER TABLE usage_requests
 ADD COLUMN settlement_attempt_id uuid,
 ADD COLUMN settlement_recover_at timestamptz,
 ADD CHECK ((settlement_attempt_id IS NULL)=(settlement_recover_at IS NULL));

CREATE INDEX usage_requests_reconcilable ON usage_requests(settlement_recover_at,id)
 WHERE settlement_attempt_id IS NOT NULL AND status IN ('executing','awaiting_usage');
