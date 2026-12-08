ALTER TABLE tokenhub_public_models
 ADD COLUMN archived_at timestamptz,
 ADD COLUMN archive_version bigint NOT NULL DEFAULT 0 CHECK (archive_version>=0);
