ALTER TABLE usage_keys
 ADD COLUMN pool_id text NOT NULL DEFAULT '00000000-0000-0000-0000-000000000001' REFERENCES tokenhub_model_pools(id);
CREATE INDEX usage_keys_pool ON usage_keys(pool_id);

ALTER TABLE usage_requests ADD COLUMN model_call_name text NOT NULL DEFAULT '';
