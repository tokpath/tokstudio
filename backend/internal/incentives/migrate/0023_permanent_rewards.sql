-- Historical rows keep their original terms. New rewards never expire,
-- and new purchases qualify as soon as they settle.
ALTER TABLE incentives_policies
 ALTER COLUMN confirmation_seconds DROP NOT NULL,
 ALTER COLUMN reward_validity_seconds DROP NOT NULL;
ALTER TABLE incentives_registration_promises ALTER COLUMN reward_validity_seconds DROP NOT NULL;

CREATE OR REPLACE FUNCTION incentives_initialize_policy() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO incentives_policies(id,operator_id,version,threshold_atg,direct_rate,indirect_rate,invitee_atg,inviter_atg,effective_at)
 VALUES(gen_random_uuid(),NEW.id,0,0,0,0,0,0,LEAST(NEW.created_at,clock_timestamp()));
 RETURN NEW;
END;
$$;
