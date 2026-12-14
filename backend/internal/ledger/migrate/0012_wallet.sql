-- Only a customer's uncovered amount cannot be reconstructed from a journal.
ALTER TABLE ledger_holds ADD COLUMN shortfall_atg numeric(38,18) NOT NULL DEFAULT 0 CHECK (shortfall_atg>=0);
UPDATE ledger_holds h SET shortfall_atg=(r.result->>'shortfall')::numeric FROM ledger_credit_results r
 WHERE r.hold_id=h.id AND (r.result->>'shortfall')::numeric>0;
DROP TABLE ledger_credit_results;
-- Only pre-consolidation entries have source attribution.
ALTER TABLE ledger_entries ADD COLUMN legacy_credit jsonb;
-- Request snapshots and ledger entries retain actual posted amounts.
-- The current fractional remainder stays on ledger_carries.
DROP TABLE ledger_rounding_results;
