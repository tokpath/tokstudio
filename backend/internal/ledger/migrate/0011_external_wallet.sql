CREATE TABLE ledger_external_wallet_identities (
 entry_id uuid PRIMARY KEY,
 operator_id uuid NOT NULL,
 transaction_id text CHECK (char_length(transaction_id) BETWEEN 1 AND 128),
 business_key text NOT NULL,
 fingerprint text NOT NULL DEFAULT '',
 original_entry_id uuid REFERENCES ledger_external_wallet_identities(entry_id),
 created_at timestamptz NOT NULL,
 UNIQUE (entry_id, created_at),
 UNIQUE (operator_id, transaction_id),
 UNIQUE (operator_id, business_key)
);

CREATE INDEX ledger_external_wallet_corrections
 ON ledger_external_wallet_identities(original_entry_id)
 WHERE original_entry_id IS NOT NULL;

CREATE TABLE ledger_external_wallet_entries (
 entry_id uuid NOT NULL,
 operator_id uuid NOT NULL,
 customer_id uuid NOT NULL,
 transaction_id text,
 type text NOT NULL CHECK (type IN ('credit','debit','model_usage','correction')),
 amount_atg numeric(38,18) NOT NULL CHECK (amount_atg <> 0),
 model_request_id uuid,
 journal_id uuid NOT NULL REFERENCES ledger_journals(id),
 created_at timestamptz NOT NULL,
 after_balance_atg numeric(38,18) NOT NULL,
 after_held_atg numeric(38,18) NOT NULL CHECK (after_held_atg >= 0),
 after_available_atg numeric(38,18) NOT NULL CHECK (after_available_atg >= 0),
 PRIMARY KEY (entry_id, created_at),
 FOREIGN KEY (entry_id, created_at) REFERENCES ledger_external_wallet_identities(entry_id, created_at),
 CHECK (after_balance_atg = after_held_atg + after_available_atg),
 CHECK ((type IN ('credit','debit') AND transaction_id IS NOT NULL AND model_request_id IS NULL)
     OR (type IN ('model_usage','correction') AND transaction_id IS NULL AND model_request_id IS NOT NULL)),
 CHECK ((type IN ('credit','correction') AND amount_atg > 0)
     OR (type IN ('debit','model_usage') AND amount_atg < 0))
) PARTITION BY RANGE (created_at);

CREATE INDEX ledger_external_wallet_customer_time
 ON ledger_external_wallet_entries(operator_id, customer_id, created_at DESC, entry_id DESC);

CREATE TRIGGER ledger_external_wallet_identity_immutable
 BEFORE UPDATE OR DELETE ON ledger_external_wallet_identities
 FOR EACH ROW EXECUTE FUNCTION ledger_immutable_fact();
CREATE TRIGGER ledger_external_wallet_entry_immutable
 BEFORE UPDATE OR DELETE ON ledger_external_wallet_entries
 FOR EACH ROW EXECUTE FUNCTION ledger_immutable_fact();

CREATE FUNCTION ledger_ensure_external_wallet_month(fact_time timestamptz) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 schema_name name := current_schema();
 month_start date := date_trunc('month', fact_time AT TIME ZONE 'UTC')::date;
 child_name name := 'ledger_external_wallet_entries_' || to_char(month_start, 'YYYY_MM');
 child_path text := format('%I.%I', schema_name, child_name);
 lower_bound timestamptz := month_start::timestamp AT TIME ZONE 'UTC';
 upper_bound timestamptz := (month_start + interval '1 month') AT TIME ZONE 'UTC';
BEGIN
 IF to_regclass(child_path) IS NOT NULL THEN
  RETURN;
 END IF;
 PERFORM pg_advisory_xact_lock(hashtextextended('tokenhub/ledger-external-wallet/' || schema_name, 0));
 IF to_regclass(child_path) IS NOT NULL THEN
  RETURN;
 END IF;
 EXECUTE format(
  'CREATE TABLE %s (LIKE %I.ledger_external_wallet_entries INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING STORAGE,
   CHECK (created_at >= %L AND created_at < %L))',
  child_path, schema_name, lower_bound, upper_bound
 );
 EXECUTE format('ALTER TABLE %I.ledger_external_wallet_entries ATTACH PARTITION %s FOR VALUES FROM (%L) TO (%L)',
  schema_name, child_path, lower_bound, upper_bound);
END $$;

SELECT ledger_ensure_external_wallet_month(period AT TIME ZONE 'UTC')
FROM generate_series(
 date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC') - interval '1 month',
 date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC') + interval '2 months',
 interval '1 month'
) period;
