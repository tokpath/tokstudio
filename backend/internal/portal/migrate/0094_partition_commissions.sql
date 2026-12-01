DROP VIEW incentives_confirmation_identities;
ALTER TABLE incentives_confirmation_events RENAME TO confirmation_events_before_partitioning;
ALTER TABLE incentives_commission_entries RENAME TO commission_entries_before_partitioning;
ALTER TABLE incentives_commission_bases RENAME TO commission_bases_before_partitioning;

CREATE TABLE incentives_confirmation_identities (
 id uuid PRIMARY KEY,
 occurred_at timestamptz NOT NULL,
 source_event_id uuid NOT NULL UNIQUE,
 UNIQUE (id, occurred_at)
);

CREATE TABLE incentives_commission_entry_identities (
 id uuid PRIMARY KEY,
 created_at timestamptz NOT NULL,
 event_id uuid NOT NULL,
 hop integer NOT NULL,
 UNIQUE (id, created_at),
 UNIQUE (event_id, hop)
);

CREATE TABLE incentives_confirmation_events (
 LIKE confirmation_events_before_partitioning INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING STORAGE,
 PRIMARY KEY (id, occurred_at),
 FOREIGN KEY (id, occurred_at) REFERENCES incentives_confirmation_identities(id, occurred_at),
 FOREIGN KEY (original_event_id) REFERENCES incentives_confirmation_identities(id),
 FOREIGN KEY (policy_id) REFERENCES incentives_policies(id)
) PARTITION BY RANGE (occurred_at);

CREATE TABLE incentives_commission_entries (
 LIKE commission_entries_before_partitioning INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING STORAGE,
 PRIMARY KEY (id, created_at),
 FOREIGN KEY (id, created_at) REFERENCES incentives_commission_entry_identities(id, created_at),
 FOREIGN KEY (event_id) REFERENCES incentives_confirmation_identities(id)
) PARTITION BY RANGE (created_at);

CREATE TABLE incentives_commission_bases (
 LIKE commission_bases_before_partitioning INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING STORAGE,
 PRIMARY KEY (event_id, occurred_at, hop),
 FOREIGN KEY (event_id, occurred_at) REFERENCES incentives_confirmation_identities(id, occurred_at)
) PARTITION BY RANGE (occurred_at);

SELECT tokenhub_create_upgrade_partitions('incentives_confirmation_events',
 'confirmation_events_before_partitioning','occurred_at');
SELECT tokenhub_create_upgrade_partitions('incentives_commission_entries',
 'commission_entries_before_partitioning','created_at');
SELECT tokenhub_create_upgrade_partitions('incentives_commission_bases',
 'commission_bases_before_partitioning','occurred_at');

INSERT INTO incentives_confirmation_identities(id,occurred_at,source_event_id)
 SELECT id,occurred_at,source_event_id FROM confirmation_events_before_partitioning;
INSERT INTO incentives_commission_entry_identities(id,created_at,event_id,hop)
 SELECT id,created_at,event_id,hop FROM commission_entries_before_partitioning;
INSERT INTO incentives_confirmation_events SELECT * FROM confirmation_events_before_partitioning;
INSERT INTO incentives_commission_entries SELECT * FROM commission_entries_before_partitioning;
INSERT INTO incentives_commission_bases SELECT * FROM commission_bases_before_partitioning;

ALTER TABLE incentives_confirmation_identities ADD FOREIGN KEY (id,occurred_at)
 REFERENCES incentives_confirmation_events(id,occurred_at) DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE incentives_commission_entry_identities ADD FOREIGN KEY (id,created_at)
 REFERENCES incentives_commission_entries(id,created_at) DEFERRABLE INITIALLY DEFERRED;

ALTER TABLE incentives_event_dispute_holders
 DROP CONSTRAINT incentives_event_dispute_holders_event_id_fkey,
 ADD FOREIGN KEY (event_id) REFERENCES incentives_confirmation_identities(id);
ALTER TABLE incentives_corrections
 DROP CONSTRAINT incentives_corrections_original_event_id_fkey,
 ADD FOREIGN KEY (original_event_id) REFERENCES incentives_confirmation_identities(id);
ALTER TABLE incentives_commission_source_flags
 DROP CONSTRAINT incentives_commission_source_flags_event_id_fkey,
 ADD FOREIGN KEY (event_id) REFERENCES incentives_confirmation_identities(id);

ALTER TABLE incentives_commission_funding_lots
 DROP CONSTRAINT incentives_commission_funding_lots_entry_id_fkey,
 ADD FOREIGN KEY (entry_id) REFERENCES incentives_commission_entry_identities(id);
ALTER TABLE incentives_commission_funding_commands
 DROP CONSTRAINT incentives_commission_funding_commands_restricted_entry_id_fkey,
 ADD FOREIGN KEY (restricted_entry_id) REFERENCES incentives_commission_entry_identities(id);
ALTER TABLE incentives_commission_entry_flags
 DROP CONSTRAINT incentives_commission_entry_flags_entry_id_fkey,
 ADD FOREIGN KEY (entry_id) REFERENCES incentives_commission_entry_identities(id);
ALTER TABLE incentives_commission_dispute_holds
 DROP CONSTRAINT incentives_commission_dispute_holds_entry_id_fkey,
 ADD FOREIGN KEY (entry_id) REFERENCES incentives_commission_entry_identities(id);

DROP TABLE commission_entries_before_partitioning;
DROP TABLE commission_bases_before_partitioning;
DROP TABLE confirmation_events_before_partitioning;

CREATE INDEX incentives_due_events ON incentives_confirmation_events(operator_id,confirm_at,business_sequence)
 WHERE status='pending';
CREATE INDEX incentives_pending_qualification ON incentives_confirmation_events(confirm_at,customer_id)
 INCLUDE (operator_id) WHERE status='pending';
CREATE INDEX incentives_confirmation_customer_time
 ON incentives_confirmation_events(operator_id,customer_id,confirm_at,business_sequence)
 WHERE status IN ('pending','confirmed');
CREATE INDEX incentives_confirmation_source ON incentives_confirmation_events(source_event_id);
CREATE INDEX incentives_frozen_commissions ON incentives_commission_entries(operator_id,beneficiary_id,confirm_at)
 WHERE status='frozen';
CREATE INDEX incentives_due_frozen_commissions ON incentives_commission_entries(confirm_at,beneficiary_id)
 INCLUDE (operator_id,event_id) WHERE status='frozen';
CREATE INDEX incentives_commission_entries_event ON incentives_commission_entries(event_id,hop);
CREATE INDEX incentives_commission_entries_correction
 ON incentives_commission_entries(order_id,beneficiary_id,hop,created_at,id)
 WHERE reversed_money<amount_money;

CREATE FUNCTION incentives_register_confirmation_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO incentives_confirmation_identities(id,occurred_at,source_event_id)
  VALUES (NEW.id,NEW.occurred_at,NEW.source_event_id);
 RETURN NEW;
END $$;

CREATE TRIGGER incentives_confirmation_identity_insert BEFORE INSERT ON incentives_confirmation_events
 FOR EACH ROW EXECUTE FUNCTION incentives_register_confirmation_identity();
CREATE TRIGGER incentives_confirmation_history BEFORE UPDATE OR DELETE ON incentives_confirmation_events
 FOR EACH ROW EXECUTE FUNCTION incentives_preserve_confirmation();
CREATE TRIGGER incentives_origin BEFORE INSERT OR UPDATE ON incentives_confirmation_events
 FOR EACH ROW EXECUTE FUNCTION incentives_preserve_origin();

CREATE FUNCTION incentives_sync_commission_entry_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  INSERT INTO incentives_commission_entry_identities(id,created_at,event_id,hop)
   VALUES (NEW.id,NEW.created_at,NEW.event_id,NEW.hop);
  RETURN NEW;
 END IF;
 DELETE FROM incentives_commission_entry_identities WHERE id=OLD.id;
 RETURN OLD;
END $$;

CREATE TRIGGER incentives_commission_entry_identity_insert BEFORE INSERT ON incentives_commission_entries
 FOR EACH ROW EXECUTE FUNCTION incentives_sync_commission_entry_identity();
CREATE TRIGGER incentives_commission_entry_identity_delete AFTER DELETE ON incentives_commission_entries
 FOR EACH ROW EXECUTE FUNCTION incentives_sync_commission_entry_identity();
CREATE TRIGGER incentives_commission_entry_identity_immutable
 BEFORE UPDATE OF id,created_at,event_id,hop ON incentives_commission_entries
 FOR EACH ROW WHEN (ROW(OLD.id,OLD.created_at,OLD.event_id,OLD.hop)
                IS DISTINCT FROM ROW(NEW.id,NEW.created_at,NEW.event_id,NEW.hop))
 EXECUTE FUNCTION tokenhub_immutable_partition_identity();
CREATE TRIGGER incentives_origin BEFORE INSERT OR UPDATE ON incentives_commission_entries
 FOR EACH ROW EXECUTE FUNCTION incentives_preserve_origin();
CREATE TRIGGER incentives_confirmation_anchor_immutable BEFORE UPDATE ON incentives_confirmation_identities
 FOR EACH ROW EXECUTE FUNCTION tokenhub_immutable_partition_identity();
CREATE TRIGGER incentives_commission_entry_anchor_immutable BEFORE UPDATE ON incentives_commission_entry_identities
 FOR EACH ROW EXECUTE FUNCTION tokenhub_immutable_partition_identity();
