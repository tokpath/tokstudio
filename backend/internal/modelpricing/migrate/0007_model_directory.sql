CREATE TABLE model_directory_settings (
 id TEXT PRIMARY KEY CHECK (id='platform'),
 version TEXT NOT NULL DEFAULT '',
 snapshot_at TIMESTAMPTZ,
 last_success_at TIMESTAMPTZ,
 last_attempt_at TIMESTAMPTZ,
 last_error TEXT NOT NULL DEFAULT '',
 requested_version BIGINT NOT NULL DEFAULT 1,
 completed_version BIGINT NOT NULL DEFAULT 0,
 sync_requested BOOLEAN GENERATED ALWAYS AS (requested_version > completed_version) STORED,
 CHECK (completed_version <= requested_version)
);
INSERT INTO model_directory_settings(id) VALUES('platform');

CREATE TABLE model_directory_rows (
 provider TEXT NOT NULL,
 model_id TEXT NOT NULL,
 definition JSONB NOT NULL,
 search_text TEXT NOT NULL,
 PRIMARY KEY (provider,model_id)
);

CREATE TABLE model_directory_proxies (
 provider TEXT NOT NULL,
 model_id TEXT NOT NULL,
 reference_provider TEXT NOT NULL,
 reference_model TEXT NOT NULL,
 PRIMARY KEY (provider,model_id),
 FOREIGN KEY (reference_provider,reference_model) REFERENCES model_directory_rows(provider,model_id) ON DELETE CASCADE
);
CREATE INDEX model_directory_proxy_reference ON model_directory_proxies(reference_provider,reference_model);
