ALTER TABLE incentives_registration_deliveries DROP CONSTRAINT incentives_registration_deliveries_grant_id_fkey;
ALTER TABLE incentives_registration_deliveries RENAME COLUMN grant_id TO credit_journal_id;
UPDATE incentives_registration_deliveries d SET credit_journal_id=j.id
 FROM ledger_grants g JOIN ledger_journals j ON j.kind='grant' AND j.source_id=g.id::text AND j.operator_id=g.original_operator_id
 WHERE d.credit_journal_id=g.id;
ALTER TABLE incentives_registration_deliveries ADD FOREIGN KEY(credit_journal_id) REFERENCES ledger_journals(id);
