-- Do not rename pools, recreate groups or touch price/route references.
ALTER TABLE tokenhub_model_pools
 ADD COLUMN names jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(names)='object'),
 ADD COLUMN review_pool_names jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(review_pool_names)='array');

CREATE FUNCTION tokenhub_review_pool_names() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.name IS DISTINCT FROM OLD.name THEN
   NEW.review_pool_names=to_jsonb(ARRAY(SELECT jsonb_object_keys(NEW.names) ORDER BY 1));
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER tokenhub_review_pool_names BEFORE UPDATE OF name ON tokenhub_model_pools
 FOR EACH ROW EXECUTE FUNCTION tokenhub_review_pool_names();
