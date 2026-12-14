-- A global uniqueness index and partition locator, not a second statement.
CREATE TABLE ledger_journal_identities(
 id uuid PRIMARY KEY, created_at timestamptz NOT NULL,
 operator_id uuid NOT NULL, business_key text NOT NULL,
 UNIQUE(operator_id,business_key)
);
CREATE TABLE ledger_hold_identities(LIKE ledger_journal_identities INCLUDING INDEXES);
INSERT INTO ledger_journal_identities SELECT id,created_at,operator_id,business_key FROM ledger_journals;
INSERT INTO ledger_hold_identities SELECT id,created_at,operator_id,business_key FROM ledger_holds;

CREATE FUNCTION ledger_register_posting() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  IF TG_ARGV[0]='journal' THEN
   INSERT INTO ledger_journal_identities VALUES(NEW.id,NEW.created_at,NEW.operator_id,NEW.business_key);
  ELSE
   INSERT INTO ledger_hold_identities VALUES(NEW.id,NEW.created_at,NEW.operator_id,NEW.business_key);
  END IF;
 ELSIF (OLD.id,OLD.created_at,OLD.operator_id,OLD.business_key) IS DISTINCT FROM
       (NEW.id,NEW.created_at,NEW.operator_id,NEW.business_key) THEN
  RAISE EXCEPTION 'posting identity cannot change' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER ledger_journal_register BEFORE INSERT ON ledger_journals
 FOR EACH ROW EXECUTE FUNCTION ledger_register_posting('journal');
CREATE TRIGGER ledger_hold_register BEFORE INSERT OR UPDATE OF id,created_at,operator_id,business_key ON ledger_holds
 FOR EACH ROW EXECUTE FUNCTION ledger_register_posting('hold');
CREATE TRIGGER ledger_journal_keys_immutable BEFORE UPDATE OR DELETE ON ledger_journal_identities
 FOR EACH ROW EXECUTE FUNCTION ledger_immutable_fact();
CREATE TRIGGER ledger_hold_keys_immutable BEFORE UPDATE OR DELETE ON ledger_hold_identities
 FOR EACH ROW EXECUTE FUNCTION ledger_immutable_fact();
