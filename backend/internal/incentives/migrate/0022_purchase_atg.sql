-- Keep the old money amounts as historical evidence. ATG qualification uses
-- paid value at delivery. The global unit before this cutover is read only here.
ALTER TABLE incentives_policies ADD COLUMN threshold_atg numeric(38,18) NOT NULL DEFAULT 0 CHECK(threshold_atg>=0);
ALTER TABLE incentives_policies ALTER COLUMN threshold_money SET DEFAULT 0;
ALTER TABLE incentives_policies DISABLE TRIGGER incentives_policy_immutable;
UPDATE incentives_policies SET threshold_atg=threshold_money*coalesce(
 (SELECT atg_per_unit FROM ledger_monetary_settings WHERE id='platform'),100) WHERE threshold_money>0;
ALTER TABLE incentives_policies ENABLE TRIGGER incentives_policy_immutable;
ALTER TABLE incentives_qualification_accounts ADD COLUMN paid_atg numeric(38,18) NOT NULL DEFAULT 0 CHECK(paid_atg>=0);
UPDATE incentives_qualification_accounts SET paid_atg=confirmed_money*coalesce(
 (SELECT atg_per_unit FROM ledger_monetary_settings WHERE id='platform'),100) WHERE confirmed_money>0;
CREATE INDEX incentives_purchase_threshold ON incentives_qualification_accounts(operator_id,paid_atg) WHERE acquired_at IS NULL;
