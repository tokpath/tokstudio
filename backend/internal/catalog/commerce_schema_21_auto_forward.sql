-- Do not reinterpret historical attempts or accepted request snapshots.
ALTER TABLE tokenhub_model_pools
    DROP CONSTRAINT IF EXISTS tokenhub_model_pools_forwarding_check,
    ALTER COLUMN forwarding SET DEFAULT 'auto';
UPDATE tokenhub_model_pools SET forwarding='auto' WHERE forwarding<>'auto';
ALTER TABLE tokenhub_model_pools ADD CONSTRAINT tokenhub_model_pools_forwarding_check
    CHECK (forwarding IN ('auto','direct','standard'));
UPDATE tokenhub_public_models SET definition = definition - 'forwarding' WHERE definition ? 'forwarding';
