-- Rebuild the index when the monthly partition upgrade copied an already
-- migrated usage table. A staged upgrade can add the usage columns and index later.
DO $$ BEGIN
 IF EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid='usage_requests'::regclass
            AND attname='settlement_recover_at' AND NOT attisdropped) THEN
  CREATE INDEX IF NOT EXISTS usage_requests_reconcilable ON usage_requests(settlement_recover_at,id)
   WHERE settlement_attempt_id IS NOT NULL AND status IN ('executing','awaiting_usage');
 END IF;
END $$;
