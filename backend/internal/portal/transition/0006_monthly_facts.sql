-- The per-module key tables keep UUID and business-key uniqueness across
-- months. A deferred FK in the other direction prevents dangling locators.
-- Recreate all non-unique indexes, checks and triggers, including the deferred
-- per-unit journal balance check. No trigger, alarm or worker runs on copies.
SET CONSTRAINTS ALL IMMEDIATE;
LOCK TABLE ledger_journals, ledger_holds, atg_orders, atg_commissions IN ACCESS EXCLUSIVE MODE;
CREATE TEMP TABLE monthly_parents(parent regclass PRIMARY KEY, name text NOT NULL, locator regclass NOT NULL) ON COMMIT DROP;
INSERT INTO monthly_parents VALUES
 ('ledger_journals','ledger_journals','ledger_journal_identities'),
 ('ledger_holds','ledger_holds','ledger_hold_identities'),
 ('atg_orders','atg_orders','atg_order_identities'),
 ('atg_commissions','atg_commissions','atg_commission_identities');
CREATE TEMP TABLE monthly_restore(sequence int,ddl text) ON COMMIT DROP;
INSERT INTO monthly_restore
 SELECT 1,pg_get_indexdef(i.indexrelid) FROM pg_index i JOIN monthly_parents p ON p.parent=i.indrelid WHERE NOT i.indisunique
 UNION ALL
 SELECT 2,pg_get_triggerdef(t.oid) FROM pg_trigger t JOIN monthly_parents p ON p.parent=t.tgrelid WHERE NOT t.tgisinternal
 UNION ALL
 SELECT 3,format('ALTER TABLE %s ADD CONSTRAINT %I %s',c.conrelid::regclass,c.conname,
  CASE WHEN p.parent IS NOT NULL AND cardinality(c.confkey)=1 THEN
    replace(pg_get_constraintdef(c.oid),'REFERENCES '||p.name||'(id)','REFERENCES '||p.locator||'(id)')
  ELSE pg_get_constraintdef(c.oid) END)
 FROM pg_constraint c LEFT JOIN monthly_parents p ON c.confrelid=p.parent
 WHERE c.contype='f' AND c.conparentid=0 AND (p.parent IS NOT NULL OR c.conrelid IN(SELECT parent FROM monthly_parents));

DO $$
DECLARE r record; child_month date; current_utc timestamp:=date_trunc('month',clock_timestamp() AT TIME ZONE 'UTC');
BEGIN
 -- The known unique keys (including the original hold timestamp) are represented
 -- by the locators and composite primary keys. Abort on unexpected indexes.
 IF (SELECT count(*) FROM pg_index WHERE indisunique AND indrelid IN(SELECT parent FROM monthly_parents))<>10 THEN
  RAISE EXCEPTION 'review unexpected global business key constraints';
 END IF;
 FOR r IN SELECT conrelid::regclass tab,conname FROM pg_constraint
   WHERE contype='f' AND conparentid=0 AND confrelid IN (SELECT parent FROM monthly_parents)
    AND conrelid NOT IN (SELECT parent FROM monthly_parents)
 LOOP
  EXECUTE format('ALTER TABLE %s DROP CONSTRAINT %I',r.tab,r.conname);
 END LOOP;
 FOR r IN SELECT * FROM monthly_parents ORDER BY name LOOP
  EXECUTE format('ALTER TABLE %I RENAME TO %I',r.name,r.name||'_before_months');
  EXECUTE format('CREATE TABLE %I (LIKE %I INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING STORAGE,
    CONSTRAINT %I PRIMARY KEY(id,created_at)) PARTITION BY RANGE(created_at)',r.name,r.name||'_before_months',r.name||'_by_month');
  FOR child_month IN EXECUTE format('SELECT DISTINCT date_trunc(''month'',created_at AT TIME ZONE ''UTC'')::date FROM %s
    UNION SELECT generate_series($1 - interval ''1 month'',$1 + interval ''2 months'',interval ''1 month'')::date ORDER BY 1',r.locator) USING current_utc
  LOOP
   PERFORM tokenhub_create_month_partition(r.name::regclass,child_month);
  END LOOP;
  EXECUTE format('INSERT INTO %I SELECT * FROM %I',r.name,r.name||'_before_months');
  EXECUTE format('ALTER TABLE %s ADD FOREIGN KEY(id,created_at) REFERENCES %I(id,created_at) DEFERRABLE INITIALLY DEFERRED',r.locator,r.name);
  EXECUTE format('ALTER TABLE %I ADD FOREIGN KEY(id) REFERENCES %s(id)',r.name,r.locator);
 END LOOP;
 DROP TABLE atg_commissions_before_months,atg_orders_before_months,ledger_holds_before_months,ledger_journals_before_months;
 FOR r IN SELECT * FROM monthly_restore ORDER BY sequence,ddl LOOP EXECUTE r.ddl; END LOOP;
END $$;
SET CONSTRAINTS ALL DEFERRED;
