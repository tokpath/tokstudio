ALTER TABLE tokenhub_model_price_versions
  ADD COLUMN IF NOT EXISTS pool_id text REFERENCES tokenhub_model_pools(id),
  ADD COLUMN IF NOT EXISTS pool_revision bigint NOT NULL DEFAULT 0;

UPDATE tokenhub_model_price_versions
SET pool_id='00000000-0000-0000-0000-000000000001', pool_revision=1
WHERE public_model_id='*' AND layer='regular' AND pool_id IS NULL AND definition->'rule'->>'mode'='follow';

CREATE UNIQUE INDEX IF NOT EXISTS tokenhub_model_pool_price_effective
ON tokenhub_model_price_versions (pool_id,scope_key,effective_at) WHERE pool_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS tokenhub_official_model_prices (
  id text PRIMARY KEY,
  public_model_id text NOT NULL REFERENCES tokenhub_public_models(id),
  effective_at timestamptz NOT NULL,
  definition jsonb NOT NULL,
  UNIQUE (public_model_id,effective_at)
);
