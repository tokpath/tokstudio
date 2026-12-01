ALTER TABLE ledger_holds ADD UNIQUE (id, created_at);
ALTER TABLE ledger_hold_allocations ADD COLUMN hold_created_at timestamptz;

UPDATE ledger_hold_allocations a SET hold_created_at=h.created_at
FROM ledger_holds h WHERE h.id=a.hold_id;

ALTER TABLE ledger_hold_allocations
 ALTER COLUMN hold_created_at SET NOT NULL,
 DROP CONSTRAINT ledger_hold_allocations_hold_id_fkey,
 ADD FOREIGN KEY (hold_id, hold_created_at) REFERENCES ledger_holds(id, created_at),
 DROP CONSTRAINT ledger_hold_allocations_pkey,
 ADD PRIMARY KEY (hold_id, hold_created_at, account_id);
