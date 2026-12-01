ALTER TABLE incentives_confirmation_events ADD UNIQUE (id, occurred_at);
ALTER TABLE incentives_commission_bases ADD COLUMN occurred_at timestamptz;

UPDATE incentives_commission_bases b SET occurred_at=e.occurred_at
FROM incentives_confirmation_events e WHERE e.id=b.event_id;

ALTER TABLE incentives_commission_bases
 ALTER COLUMN occurred_at SET NOT NULL,
 DROP CONSTRAINT incentives_commission_bases_event_id_fkey,
 ADD FOREIGN KEY (event_id, occurred_at) REFERENCES incentives_confirmation_events(id, occurred_at),
 DROP CONSTRAINT incentives_commission_bases_pkey,
 ADD PRIMARY KEY (event_id, occurred_at, hop);

-- Domain-only installations use the same lookup contract as the full service.
CREATE VIEW incentives_confirmation_identities AS
 SELECT id,occurred_at,source_event_id FROM incentives_confirmation_events;
