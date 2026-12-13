-- Only already installed pools inherit direct forwarding. A subsequently created
-- pool starts in standard mode, and an explicit per-model setting wins.
ALTER TABLE tokenhub_model_pools
 ADD COLUMN group_name text NOT NULL DEFAULT '',
 ADD COLUMN forwarding text NOT NULL DEFAULT 'standard' CHECK (forwarding IN ('standard','direct'));
UPDATE tokenhub_model_pools p SET forwarding='direct' WHERE EXISTS (SELECT 1 FROM tokenhub_public_models m WHERE m.pool_id=p.id);

UPDATE tokenhub_route_policies SET strategy='priority',version=version+1 WHERE strategy='lowest_cost';
ALTER TABLE tokenhub_route_policies DROP CONSTRAINT tokenhub_route_policies_strategy_check;
ALTER TABLE tokenhub_route_policies ADD CONSTRAINT tokenhub_route_policies_strategy_check CHECK (strategy IN ('priority','lowest_latency'));

-- Retire account-only routes. Do not delete public models, prices, normal
-- credentials or the immutable history of attempts and their settlements.
ALTER TABLE tokenhub_route_leases DROP COLUMN subscription_account_id, DROP COLUMN subscription_account_version;
DROP TABLE tokenhub_subscription_accounts;
DELETE FROM tokenhub_route_leases l USING tokenhub_upstreams u, tokenhub_provider_credentials c
 WHERE l.upstream_id=u.id AND c.id=u.definition->>'credential_id' AND c.subscription_kind<>'';
DELETE FROM tokenhub_route_health h USING tokenhub_upstreams u, tokenhub_provider_credentials c
 WHERE h.upstream_id=u.id AND c.id=u.definition->>'credential_id' AND c.subscription_kind<>'';
DELETE FROM tokenhub_upstreams u USING tokenhub_provider_credentials c
 WHERE c.id=u.definition->>'credential_id' AND c.subscription_kind<>'';
DELETE FROM tokenhub_supplier_models s USING tokenhub_provider_credentials c
 WHERE c.id=s.definition->>'credential_id' AND c.subscription_kind<>'';
DELETE FROM tokenhub_supplier_connection_models s USING tokenhub_provider_credentials c WHERE s.connection_id=c.id AND c.subscription_kind<>'';
DELETE FROM tokenhub_supplier_connections s USING tokenhub_provider_credentials c WHERE s.credential_id=c.id AND c.subscription_kind<>'';
DELETE FROM tokenhub_provider_credentials WHERE subscription_kind<>'';
ALTER TABLE tokenhub_provider_credentials DROP COLUMN subscription_kind;
UPDATE tokenhub_catalog_revisions SET version=version+1 WHERE id='global';

-- Preserve explicit directory choices from the former optional cost selector.
UPDATE tokenhub_supplier_models
 SET definition=definition||jsonb_build_object('reference_provider',definition->>'cost_provider','reference_model',definition->>'cost_model')
 WHERE COALESCE(definition->>'reference_provider','')='' AND COALESCE(definition->>'pricing_reference','')<>''
 AND COALESCE(definition->>'cost_provider','')<>'' AND COALESCE(definition->>'cost_model','')<>'';
