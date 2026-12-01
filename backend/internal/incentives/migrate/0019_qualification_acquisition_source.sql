ALTER TABLE incentives_qualification_accounts ADD COLUMN acquisition_source TEXT NOT NULL DEFAULT '';

UPDATE incentives_qualification_accounts
SET acquisition_source = 'automatic'
WHERE acquired_at IS NOT NULL;

ALTER TABLE incentives_qualification_accounts ADD CONSTRAINT incentives_qualification_acquisition_source
    CHECK ((acquired_at IS NULL AND acquisition_source = '') OR
           (acquired_at IS NOT NULL AND acquisition_source IN ('automatic', 'manual')));

CREATE OR REPLACE FUNCTION incentives_preserve_qualification() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND OLD.acquired_at IS NOT NULL AND
       (NEW.acquired_at IS DISTINCT FROM OLD.acquired_at OR
        NEW.acquired_policy_id IS DISTINCT FROM OLD.acquired_policy_id OR
        NEW.acquisition_source IS DISTINCT FROM OLD.acquisition_source) THEN
        RAISE EXCEPTION 'formal qualification history cannot be revoked or rewritten' USING ERRCODE = '23514';
    END IF;
    -- Historical fixtures and automated writes without an explicit source
    -- still represent ordinary acquisition.
    IF NEW.acquired_at IS NOT NULL AND NEW.acquisition_source = '' THEN
        NEW.acquisition_source := 'automatic';
    END IF;
    RETURN NEW;
END;
$$;

DROP TRIGGER incentives_qualification_history ON incentives_qualification_accounts;
CREATE TRIGGER incentives_qualification_history BEFORE INSERT OR UPDATE ON incentives_qualification_accounts
    FOR EACH ROW EXECUTE FUNCTION incentives_preserve_qualification();
