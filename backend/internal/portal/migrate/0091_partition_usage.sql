DROP VIEW usage_request_identities;
ALTER TABLE usage_requests RENAME TO usage_requests_before_partitioning;
ALTER TABLE usage_attempts RENAME TO usage_attempts_before_partitioning;

CREATE TABLE usage_request_identities (
 id uuid PRIMARY KEY,
 accepted_at timestamptz NOT NULL,
 key_id uuid NOT NULL,
 source text NOT NULL,
 business_key text NOT NULL,
 UNIQUE (id, accepted_at),
 UNIQUE (key_id, source, business_key)
);

CREATE TABLE usage_attempt_identities (
 id uuid PRIMARY KEY,
 request_accepted_at timestamptz NOT NULL,
 UNIQUE (id, request_accepted_at)
);

CREATE TABLE usage_requests (
 LIKE usage_requests_before_partitioning INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING STORAGE,
 PRIMARY KEY (id, accepted_at),
 FOREIGN KEY (id, accepted_at) REFERENCES usage_request_identities(id, accepted_at),
 FOREIGN KEY (key_id) REFERENCES usage_keys(id),
 FOREIGN KEY (customer_hold_id) REFERENCES ledger_holds(id)
) PARTITION BY RANGE (accepted_at);

CREATE TABLE usage_attempts (
 LIKE usage_attempts_before_partitioning INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING STORAGE,
 PRIMARY KEY (id, request_accepted_at),
 FOREIGN KEY (id, request_accepted_at) REFERENCES usage_attempt_identities(id, request_accepted_at),
 FOREIGN KEY (request_id, request_accepted_at) REFERENCES usage_request_identities(id, accepted_at)
) PARTITION BY RANGE (request_accepted_at);

SELECT tokenhub_create_upgrade_partitions('usage_requests','usage_requests_before_partitioning','accepted_at');
SELECT tokenhub_create_upgrade_partitions('usage_attempts','usage_requests_before_partitioning','accepted_at');

INSERT INTO usage_request_identities (id, accepted_at, key_id, source, business_key)
 SELECT id, accepted_at, key_id, source, business_key FROM usage_requests_before_partitioning;
INSERT INTO usage_attempt_identities (id, request_accepted_at)
 SELECT id, request_accepted_at FROM usage_attempts_before_partitioning;
INSERT INTO usage_requests SELECT * FROM usage_requests_before_partitioning;
INSERT INTO usage_attempts SELECT * FROM usage_attempts_before_partitioning;

-- A committed identity must have exactly one body. Inbound foreign keys retain
-- their original UUID shapes rather than inheriting a physical partition key.
ALTER TABLE usage_request_identities ADD FOREIGN KEY (id, accepted_at)
 REFERENCES usage_requests(id, accepted_at) DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE usage_attempt_identities ADD FOREIGN KEY (id, request_accepted_at)
 REFERENCES usage_attempts(id, request_accepted_at) DEFERRABLE INITIALLY DEFERRED;

ALTER TABLE usage_results
 DROP CONSTRAINT usage_results_request_id_fkey,
 ADD FOREIGN KEY (request_id) REFERENCES usage_request_identities(id);
ALTER TABLE usage_charge_corrections
 DROP CONSTRAINT usage_charge_corrections_request_id_fkey,
 ADD FOREIGN KEY (request_id) REFERENCES usage_request_identities(id);
ALTER TABLE usage_image_batch_items
 DROP CONSTRAINT usage_image_batch_items_request_id_fkey,
 ADD FOREIGN KEY (request_id) REFERENCES usage_request_identities(id);

DROP TABLE usage_attempts_before_partitioning;
DROP TABLE usage_requests_before_partitioning;

CREATE INDEX usage_requests_budget ON usage_requests(key_id,accepted_at);
CREATE INDEX usage_requests_pending ON usage_requests(usage_deadline)
 WHERE status IN ('accepted','executing','submitted','awaiting_usage');
CREATE INDEX usage_requests_customer ON usage_requests(customer_id,accepted_at DESC,id DESC);
CREATE INDEX usage_requests_pending_key ON usage_requests(key_id)
 WHERE status IN ('accepted','executing','submitted','awaiting_usage');
CREATE INDEX usage_requests_recent_video ON usage_requests(completed_at,id)
 WHERE status='completed' AND operation='video';
CREATE INDEX usage_requests_completed_period ON usage_requests(operator_id, completed_at)
 WHERE status='completed';
CREATE INDEX usage_requests_operator_time ON usage_requests(operator_id,accepted_at DESC,id DESC);
CREATE INDEX usage_requests_idempotency ON usage_requests(key_id,source,business_key);
CREATE INDEX usage_attempts_request ON usage_attempts(request_id,started_at DESC,id);
CREATE INDEX usage_attempt_model_period ON usage_attempts(provider_id,supplier_model_id,started_at);
CREATE INDEX usage_attempt_cost_currency ON usage_attempts(cost_recorded_at,reference_cost_currency,reported_cost_currency);

CREATE FUNCTION usage_sync_request_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  INSERT INTO usage_request_identities(id,accepted_at,key_id,source,business_key)
   VALUES (NEW.id,NEW.accepted_at,NEW.key_id,NEW.source,NEW.business_key);
  RETURN NEW;
 END IF;
 DELETE FROM usage_request_identities WHERE id=OLD.id;
 RETURN OLD;
END $$;

CREATE TRIGGER usage_requests_identity_insert BEFORE INSERT ON usage_requests
 FOR EACH ROW EXECUTE FUNCTION usage_sync_request_identity();
CREATE TRIGGER usage_requests_identity_delete AFTER DELETE ON usage_requests
 FOR EACH ROW EXECUTE FUNCTION usage_sync_request_identity();
CREATE TRIGGER usage_requests_identity_immutable BEFORE UPDATE OF id,accepted_at,key_id,source,business_key ON usage_requests
 FOR EACH ROW WHEN (ROW(OLD.id,OLD.accepted_at,OLD.key_id,OLD.source,OLD.business_key)
                IS DISTINCT FROM ROW(NEW.id,NEW.accepted_at,NEW.key_id,NEW.source,NEW.business_key))
 EXECUTE FUNCTION tokenhub_immutable_partition_identity();
CREATE TRIGGER usage_key_budget_totals_changed
 AFTER INSERT OR UPDATE OF status,estimate_atg,actual_atg,corrected_atg ON usage_requests
 FOR EACH ROW EXECUTE FUNCTION usage_update_key_budget();

CREATE FUNCTION usage_sync_attempt_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  INSERT INTO usage_attempt_identities(id,request_accepted_at) VALUES (NEW.id,NEW.request_accepted_at);
  RETURN NEW;
 END IF;
 DELETE FROM usage_attempt_identities WHERE id=OLD.id;
 RETURN OLD;
END $$;

CREATE TRIGGER usage_attempts_identity_insert BEFORE INSERT ON usage_attempts
 FOR EACH ROW EXECUTE FUNCTION usage_sync_attempt_identity();
CREATE TRIGGER usage_attempts_identity_delete AFTER DELETE ON usage_attempts
 FOR EACH ROW EXECUTE FUNCTION usage_sync_attempt_identity();
CREATE TRIGGER usage_attempts_identity_immutable BEFORE UPDATE OF id,request_id,request_accepted_at ON usage_attempts
 FOR EACH ROW WHEN (ROW(OLD.id,OLD.request_id,OLD.request_accepted_at)
                IS DISTINCT FROM ROW(NEW.id,NEW.request_id,NEW.request_accepted_at))
 EXECUTE FUNCTION tokenhub_immutable_partition_identity();

CREATE TRIGGER usage_request_identity_immutable BEFORE UPDATE ON usage_request_identities
 FOR EACH ROW EXECUTE FUNCTION tokenhub_immutable_partition_identity();
CREATE TRIGGER usage_attempt_identity_immutable BEFORE UPDATE ON usage_attempt_identities
 FOR EACH ROW EXECUTE FUNCTION tokenhub_immutable_partition_identity();
