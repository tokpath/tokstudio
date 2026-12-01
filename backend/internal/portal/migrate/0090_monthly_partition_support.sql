CREATE FUNCTION tokenhub_create_month_partition(parent_table regclass, month_start date)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 schema_name name;
 parent_name name;
 partition_column name;
 child_name name;
 child_table regclass;
 lower_bound timestamptz;
 upper_bound timestamptz;
BEGIN
 SELECT n.nspname, c.relname, a.attname INTO STRICT schema_name, parent_name, partition_column
 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 JOIN pg_partitioned_table p ON p.partrelid=c.oid
 JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum=p.partattrs[0]
 WHERE c.oid=parent_table AND p.partnatts=1;

 child_name := parent_name || '_' || to_char(month_start,'YYYY_MM');
 child_table := to_regclass(format('%I.%I',schema_name,child_name));
 IF child_table IS NOT NULL THEN
  IF EXISTS (SELECT 1 FROM pg_inherits WHERE inhparent=parent_table AND inhrelid=child_table) THEN
   RETURN;
  END IF;
  RAISE EXCEPTION 'monthly partition name already belongs to another relation: %', child_table;
 END IF;

 lower_bound := month_start::timestamp AT TIME ZONE 'UTC';
 upper_bound := (month_start + interval '1 month') AT TIME ZONE 'UTC';
 -- Attaching an empty, prechecked table takes SHARE UPDATE EXCLUSIVE on the
 -- parent. Routine partition preparation can proceed alongside normal writes.
 EXECUTE format('CREATE TABLE %I.%I (LIKE %s INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING STORAGE,
                 CHECK (%I >= %L AND %I < %L))',
                schema_name,child_name,parent_table,partition_column,lower_bound,partition_column,upper_bound);
 EXECUTE format('ALTER TABLE %s ATTACH PARTITION %I.%I FOR VALUES FROM (%L) TO (%L)',
                parent_table,schema_name,child_name,lower_bound,upper_bound);
END $$;

-- Only used while replacing the unpartitioned tables. Precreate every historical
-- month and the rolling maintenance window before replaying any original row.
CREATE FUNCTION tokenhub_create_upgrade_partitions(parent_table regclass, old_table regclass, time_column name)
RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 first_at timestamptz;
 last_at timestamptz;
 this_month date := date_trunc('month',clock_timestamp() AT TIME ZONE 'UTC')::date;
 partition_month date;
BEGIN
 EXECUTE format('SELECT min(%1$I), max(%1$I) FROM %2$s',time_column,old_table)
 INTO first_at,last_at;
 FOR partition_month IN
  SELECT generate_series(
   LEAST(date_trunc('month',first_at AT TIME ZONE 'UTC'),this_month - interval '1 month'),
   GREATEST(date_trunc('month',last_at AT TIME ZONE 'UTC'),this_month + interval '2 months'),
   interval '1 month')::date
 LOOP
  PERFORM tokenhub_create_month_partition(parent_table,partition_month);
 END LOOP;
END $$;

CREATE FUNCTION tokenhub_immutable_partition_identity()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 RAISE EXCEPTION 'partition identity is immutable' USING ERRCODE='23514';
END $$;
