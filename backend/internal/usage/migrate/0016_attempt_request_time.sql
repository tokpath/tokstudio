ALTER TABLE usage_requests ADD UNIQUE (id, accepted_at);
ALTER TABLE usage_attempts ADD COLUMN request_accepted_at timestamptz;

UPDATE usage_attempts a SET request_accepted_at=r.accepted_at
FROM usage_requests r WHERE r.id=a.request_id;

ALTER TABLE usage_attempts
 ALTER COLUMN request_accepted_at SET NOT NULL,
 DROP CONSTRAINT usage_attempts_request_id_fkey,
 ADD FOREIGN KEY (request_id, request_accepted_at) REFERENCES usage_requests(id, accepted_at);

CREATE FUNCTION usage_fill_attempt_request_time() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.request_accepted_at IS NULL THEN
  SELECT accepted_at INTO NEW.request_accepted_at FROM usage_requests WHERE id=NEW.request_id;
 END IF;
 RETURN NEW;
END $$;

CREATE TRIGGER usage_attempts_request_time BEFORE INSERT ON usage_attempts
 FOR EACH ROW EXECUTE FUNCTION usage_fill_attempt_request_time();
