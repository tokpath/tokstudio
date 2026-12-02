CREATE TABLE schema_migration_readiness (
 id boolean PRIMARY KEY DEFAULT TRUE CHECK (id) REFERENCES schema_identity(id),
 fingerprint text CHECK (fingerprint IS NULL OR length(fingerprint)=64)
);
INSERT INTO schema_migration_readiness(id) VALUES(TRUE);

-- Only the migration runner publishes a new stamp after it has verified the
-- ledger. An out-of-band change makes both listeners unready immediately.
CREATE FUNCTION invalidate_schema_readiness() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 UPDATE schema_migration_readiness SET fingerprint=NULL WHERE id=TRUE;
 RETURN NULL;
END $$;

CREATE TRIGGER schema_migrations_readiness AFTER INSERT OR UPDATE OR DELETE OR TRUNCATE ON schema_migrations
 FOR EACH STATEMENT EXECUTE FUNCTION invalidate_schema_readiness();
