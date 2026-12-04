ALTER FUNCTION tokenhub_ensure_monthly_partitions() RENAME TO tokenhub_ensure_existing_monthly_partitions;

CREATE FUNCTION tokenhub_ensure_monthly_partitions() RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 this_month timestamp := date_trunc('month', clock_timestamp() AT TIME ZONE 'UTC');
BEGIN
 PERFORM tokenhub_ensure_existing_monthly_partitions();
 PERFORM ledger_ensure_external_wallet_month(period AT TIME ZONE 'UTC')
 FROM generate_series(this_month - interval '1 month', this_month + interval '2 months', interval '1 month') period;
END $$;
