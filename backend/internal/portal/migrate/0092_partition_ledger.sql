ALTER TABLE ledger_entries RENAME TO ledger_entries_before_partitioning;
ALTER TABLE ledger_hold_allocations RENAME TO ledger_hold_allocations_before_partitioning;

CREATE TABLE ledger_entry_identities (
 id uuid PRIMARY KEY,
 created_at timestamptz NOT NULL,
 journal_id uuid NOT NULL,
 account_id uuid NOT NULL,
 UNIQUE (id, created_at),
 UNIQUE (journal_id, account_id)
);

CREATE TABLE ledger_entries (
 LIKE ledger_entries_before_partitioning INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING STORAGE,
 PRIMARY KEY (id, created_at),
 FOREIGN KEY (id, created_at) REFERENCES ledger_entry_identities(id, created_at),
 FOREIGN KEY (journal_id) REFERENCES ledger_journals(id),
 FOREIGN KEY (account_id) REFERENCES ledger_accounts(id)
) PARTITION BY RANGE (created_at);

-- The original global uniqueness follows from the hold ID referencing one
-- immutable creation time. The existing hold already serves as the identity.
CREATE TABLE ledger_hold_allocations (
 LIKE ledger_hold_allocations_before_partitioning INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING STORAGE,
 PRIMARY KEY (hold_id, hold_created_at, account_id),
 FOREIGN KEY (hold_id, hold_created_at) REFERENCES ledger_holds(id, created_at),
 FOREIGN KEY (account_id) REFERENCES ledger_accounts(id)
) PARTITION BY RANGE (hold_created_at);

SELECT tokenhub_create_upgrade_partitions('ledger_entries','ledger_entries_before_partitioning','created_at');
SELECT tokenhub_create_upgrade_partitions('ledger_hold_allocations','ledger_holds','created_at');

INSERT INTO ledger_entry_identities(id,created_at,journal_id,account_id)
 SELECT id,created_at,journal_id,account_id FROM ledger_entries_before_partitioning;
INSERT INTO ledger_entries SELECT * FROM ledger_entries_before_partitioning;
INSERT INTO ledger_hold_allocations SELECT * FROM ledger_hold_allocations_before_partitioning;

ALTER TABLE ledger_entry_identities ADD FOREIGN KEY (id, created_at)
 REFERENCES ledger_entries(id, created_at) DEFERRABLE INITIALLY DEFERRED;

DROP TABLE ledger_entries_before_partitioning;
DROP TABLE ledger_hold_allocations_before_partitioning;

CREATE INDEX ledger_entries_account_time ON ledger_entries(account_id,created_at,id);
CREATE INDEX ledger_entries_journal ON ledger_entries(journal_id,account_id);
CREATE INDEX ledger_hold_allocations_account ON ledger_hold_allocations(account_id,hold_id);

CREATE FUNCTION ledger_register_entry_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO ledger_entry_identities(id,created_at,journal_id,account_id)
  VALUES (NEW.id,NEW.created_at,NEW.journal_id,NEW.account_id);
 RETURN NEW;
END $$;

CREATE TRIGGER ledger_entries_identity_insert BEFORE INSERT ON ledger_entries
 FOR EACH ROW EXECUTE FUNCTION ledger_register_entry_identity();
CREATE TRIGGER ledger_entries_immutable BEFORE UPDATE OR DELETE ON ledger_entries
 FOR EACH ROW EXECUTE FUNCTION ledger_immutable_fact();
CREATE TRIGGER ledger_entry_identity_immutable BEFORE UPDATE ON ledger_entry_identities
 FOR EACH ROW EXECUTE FUNCTION tokenhub_immutable_partition_identity();

-- Normal postings assign one timestamp to the header and its lines. Consult
-- the identity index first so the deferred balance check can prune to one
-- month, while preserving compatibility with any separately dated lines.
CREATE OR REPLACE FUNCTION ledger_validate_journal() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
 only_at timestamptz;
BEGIN
 SELECT CASE WHEN min(created_at)=max(created_at) THEN min(created_at) END
 INTO only_at FROM ledger_entry_identities WHERE journal_id=NEW.id;

 IF NOT EXISTS (
  SELECT 1 FROM ledger_entries WHERE journal_id=NEW.id AND (only_at IS NULL OR created_at=only_at)
 ) THEN
  RAISE EXCEPTION 'journal has no entries';
 END IF;
 IF EXISTS (
  SELECT 1 FROM ledger_entries WHERE journal_id=NEW.id AND (only_at IS NULL OR created_at=only_at)
  GROUP BY unit HAVING sum(amount)<>0
 ) THEN
  RAISE EXCEPTION 'journal is not balanced per unit';
 END IF;
 IF EXISTS (
  SELECT 1 FROM ledger_entries e JOIN ledger_accounts a ON a.id=e.account_id
  WHERE e.journal_id=NEW.id AND (only_at IS NULL OR e.created_at=only_at)
   AND (e.unit<>a.unit OR a.operator_id<>NEW.operator_id)
 ) THEN
  RAISE EXCEPTION 'journal account scope or unit mismatch';
 END IF;
 RETURN NULL;
END $$;
