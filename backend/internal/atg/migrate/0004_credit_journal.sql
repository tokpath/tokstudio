ALTER TABLE atg_orders DROP CONSTRAINT atg_orders_grant_id_fkey;
ALTER TABLE atg_orders RENAME COLUMN grant_id TO credit_journal_id;
UPDATE atg_orders d SET credit_journal_id=j.id
 FROM ledger_grants g JOIN ledger_journals j ON j.kind='grant' AND j.source_id=g.id::text AND j.operator_id=g.original_operator_id
 WHERE d.credit_journal_id=g.id;
ALTER TABLE atg_orders ADD FOREIGN KEY(credit_journal_id) REFERENCES ledger_journals(id);
ALTER TABLE atg_gifts DROP CONSTRAINT atg_gifts_grant_id_fkey;
ALTER TABLE atg_gifts RENAME COLUMN grant_id TO credit_journal_id;
UPDATE atg_gifts d SET credit_journal_id=j.id
 FROM ledger_grants g JOIN ledger_journals j ON j.kind='grant' AND j.source_id=g.id::text AND j.operator_id=g.original_operator_id
 WHERE d.credit_journal_id=g.id;
ALTER TABLE atg_gifts ADD FOREIGN KEY(credit_journal_id) REFERENCES ledger_journals(id);
