DROP FUNCTION tokenhub_create_upgrade_partitions(regclass,regclass,name);

CREATE FUNCTION tokenhub_ensure_monthly_partitions() RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 this_month date := date_trunc('month',clock_timestamp() AT TIME ZONE 'UTC')::date;
 partition_month date;
 parent_table regclass;
BEGIN
 PERFORM pg_advisory_xact_lock(hashtextextended('tokenhub/monthly-partitions/' || current_schema(),0));

 FOREACH parent_table IN ARRAY ARRAY[
  'usage_requests'::regclass,
  'usage_attempts'::regclass,
  'ledger_entries'::regclass,
  'ledger_hold_allocations'::regclass,
  'cooperation_procurement_settlements'::regclass,
  'incentives_confirmation_events'::regclass,
  'incentives_commission_entries'::regclass,
  'incentives_commission_bases'::regclass
 ] LOOP
  FOR partition_month IN
   SELECT generate_series(this_month - interval '1 month',this_month + interval '2 months',interval '1 month')::date
  LOOP
   PERFORM tokenhub_create_month_partition(parent_table,partition_month);
  END LOOP;
 END LOOP;
END $$;

-- A replay can bring an economic fact from a month before the rolling window.
-- Prepare only that family's partitions in the caller's transaction.
CREATE FUNCTION tokenhub_ensure_historical_month(fact_time timestamptz, family text) RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 month_start date := date_trunc('month',fact_time AT TIME ZONE 'UTC')::date;
BEGIN
 PERFORM pg_advisory_xact_lock(hashtextextended('tokenhub/monthly-partitions/' || current_schema(),0));
 CASE family
  WHEN 'incentives' THEN
   PERFORM tokenhub_create_month_partition('incentives_confirmation_events',month_start);
   PERFORM tokenhub_create_month_partition('incentives_commission_entries',month_start);
   PERFORM tokenhub_create_month_partition('incentives_commission_bases',month_start);
  WHEN 'procurement' THEN
   PERFORM tokenhub_create_month_partition('cooperation_procurement_settlements',month_start);
  ELSE
   RAISE EXCEPTION 'unknown historical partition family: %', family;
 END CASE;
END $$;
