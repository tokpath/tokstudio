-- This short-lived lookup index contains no request payload or credentials.
CREATE TABLE portal_model_request_diagnostics (
 id uuid PRIMARY KEY,
 http_request_id text NOT NULL DEFAULT '',
 usage_request_id uuid,
 batch_id uuid,
 customer_id uuid,
 key_id uuid,
 cf_ray text NOT NULL DEFAULT '',
 turn integer NOT NULL DEFAULT 0,
 route text NOT NULL,
 method text NOT NULL,
 content_type text NOT NULL DEFAULT '',
 phase text NOT NULL DEFAULT '',
 status integer NOT NULL DEFAULT 0,
 payload_state text NOT NULL CHECK (payload_state IN ('stored','metadata_only','write_failed')),
 created_at timestamptz NOT NULL,
 last_read_at timestamptz,
 read_count integer NOT NULL DEFAULT 0
);
CREATE INDEX portal_model_diagnostics_expiry ON portal_model_request_diagnostics(created_at,id);
CREATE INDEX portal_model_diagnostics_http ON portal_model_request_diagnostics(http_request_id) WHERE http_request_id<>'';
CREATE INDEX portal_model_diagnostics_usage ON portal_model_request_diagnostics(usage_request_id) WHERE usage_request_id IS NOT NULL;
CREATE INDEX portal_model_diagnostics_batch ON portal_model_request_diagnostics(batch_id) WHERE batch_id IS NOT NULL;
CREATE INDEX portal_model_diagnostics_ray ON portal_model_request_diagnostics(cf_ray) WHERE cf_ray<>'';
