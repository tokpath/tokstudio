ALTER TABLE atg_supplies ADD COLUMN proof_name text NOT NULL DEFAULT '',
 ADD COLUMN proof_type text NOT NULL DEFAULT '', ADD COLUMN proof_digest text NOT NULL DEFAULT '',
 ADD CONSTRAINT atg_supply_proof CHECK(
  (proof_name='' AND proof_type='' AND proof_digest='') OR
  (proof_name<>'' AND proof_type IN ('image/png','image/jpeg','application/pdf') AND proof_digest ~ '^[0-9a-f]{64}$'));
