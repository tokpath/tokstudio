CREATE TABLE IF NOT EXISTS tokenhub_supplier_connections (
 credential_id text PRIMARY KEY REFERENCES tokenhub_provider_credentials(id),
 operator_id text NOT NULL,
 base_url text NOT NULL,
 adapter text NOT NULL CHECK(adapter IN ('openai','anthropic','gemini','openrouter','elevenlabs')),
 version bigint NOT NULL CHECK(version>0),
 revision bigint NOT NULL CHECK(revision>0),
 discovered_at timestamptz,
 discovery_status text NOT NULL DEFAULT '',
 discovery_credential_version bigint NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS tokenhub_supplier_connection_models (
 connection_id text NOT NULL REFERENCES tokenhub_provider_credentials(id),
 id text NOT NULL,
 model text NOT NULL,
 definition jsonb NOT NULL,
 manual boolean NOT NULL DEFAULT false,
 directory_credential_version bigint NOT NULL DEFAULT 0,
 verification_credential_version bigint NOT NULL DEFAULT 0,
 verification_base_url text NOT NULL DEFAULT '',
 version bigint NOT NULL CHECK(version>0),
 PRIMARY KEY(connection_id,id)
);
CREATE INDEX IF NOT EXISTS tokenhub_supplier_connection_models_model
 ON tokenhub_supplier_connection_models(connection_id,model);
CREATE INDEX IF NOT EXISTS tokenhub_supplier_model_credential ON tokenhub_supplier_models((definition->>'credential_id'));
CREATE INDEX IF NOT EXISTS tokenhub_upstream_credential ON tokenhub_upstreams((definition->>'credential_id'));
