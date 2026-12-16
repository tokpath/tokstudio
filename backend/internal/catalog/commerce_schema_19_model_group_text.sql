-- Existing pool identity, spelling, descriptions and prices remain authoritative.
-- Empty group_name denotes an ungrouped pool and never creates a group record.
CREATE TABLE tokenhub_model_groups (
 id text PRIMARY KEY DEFAULT gen_random_uuid()::text,
 name text NOT NULL UNIQUE CHECK (length(name)>0),
 names jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(names)='object'),
 review_names jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(review_names)='array'),
 aliases jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(aliases)='array'),
 version bigint NOT NULL DEFAULT 1 CHECK(version>0)
);
INSERT INTO tokenhub_model_groups(name) SELECT DISTINCT group_name FROM tokenhub_model_pools WHERE group_name<>'';
ALTER TABLE tokenhub_model_pools
 ADD COLUMN group_id text REFERENCES tokenhub_model_groups(id),
 ADD COLUMN descriptions jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(descriptions)='object'),
 ADD COLUMN review_descriptions jsonb NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(review_descriptions)='array');
UPDATE tokenhub_model_pools p SET group_id=g.id FROM tokenhub_model_groups g WHERE p.group_name=g.name;
CREATE INDEX tokenhub_model_pools_group ON tokenhub_model_pools(group_id);

-- During a rolling release an older staff screen may still submit only a name.
-- Resolve an exact match without folding case or whitespace, or create it once.
CREATE FUNCTION tokenhub_bind_model_group() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.group_name='' THEN
   NEW.group_id=NULL;
 ELSE
   SELECT id INTO NEW.group_id FROM tokenhub_model_groups WHERE name=NEW.group_name;
   IF NEW.group_id IS NULL THEN
     INSERT INTO tokenhub_model_groups(name) VALUES(NEW.group_name)
       ON CONFLICT(name) DO UPDATE SET name=EXCLUDED.name RETURNING id INTO NEW.group_id;
   END IF;
 END IF;
 IF TG_OP='UPDATE' AND NEW.description IS DISTINCT FROM OLD.description THEN
   NEW.review_descriptions=to_jsonb(ARRAY(SELECT jsonb_object_keys(NEW.descriptions) ORDER BY 1));
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER tokenhub_bind_pool_group BEFORE INSERT OR UPDATE OF group_name,group_id,description
 ON tokenhub_model_pools FOR EACH ROW EXECUTE FUNCTION tokenhub_bind_model_group();

ALTER TABLE tokenhub_catalog_changes ADD COLUMN operation_guard jsonb;
ALTER TABLE tokenhub_model_price_versions ADD COLUMN operation_guard jsonb;
CREATE INDEX tokenhub_guarded_changes ON tokenhub_catalog_changes((operation_guard->>'pool_id'),effective_at) WHERE operation_guard IS NOT NULL;
CREATE INDEX tokenhub_guarded_books ON tokenhub_model_price_versions((operation_guard->>'pool_id'),effective_at) WHERE operation_guard IS NOT NULL;
