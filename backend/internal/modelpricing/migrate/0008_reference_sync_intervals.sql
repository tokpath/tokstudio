ALTER TABLE model_pricing_settings
 ADD COLUMN sync_interval_hours INTEGER NOT NULL DEFAULT 1 CHECK (sync_interval_hours BETWEEN 1 AND 720),
 ADD COLUMN sync_settings_version BIGINT NOT NULL DEFAULT 1 CHECK (sync_settings_version > 0);

ALTER TABLE model_directory_settings
 ADD COLUMN sync_interval_hours INTEGER NOT NULL DEFAULT 1 CHECK (sync_interval_hours BETWEEN 1 AND 720),
 ADD COLUMN sync_settings_version BIGINT NOT NULL DEFAULT 1 CHECK (sync_settings_version > 0),
 ADD COLUMN price_projection_requested_version BIGINT NOT NULL DEFAULT 0,
 ADD COLUMN price_projection_completed_version BIGINT NOT NULL DEFAULT 0,
 ADD COLUMN price_projection_attempted_at TIMESTAMPTZ,
 ADD CHECK (price_projection_completed_version >= 0 AND price_projection_completed_version <= price_projection_requested_version);

UPDATE model_directory_settings SET price_projection_requested_version=1 WHERE snapshot_at IS NOT NULL;
