DROP VIEW cooperation_procurement_settlement_identities;
ALTER TABLE cooperation_procurement_settlements RENAME TO procurement_settlements_before_partitioning;

CREATE TABLE cooperation_procurement_settlement_identities (
 request_id text NOT NULL,
 buyer_id uuid NOT NULL,
 created_at timestamptz NOT NULL,
 hold_id uuid UNIQUE,
 PRIMARY KEY (request_id,buyer_id),
 UNIQUE (request_id,buyer_id,created_at)
);

CREATE TABLE cooperation_procurement_settlements (
 LIKE procurement_settlements_before_partitioning INCLUDING DEFAULTS INCLUDING CONSTRAINTS INCLUDING STORAGE,
 PRIMARY KEY (request_id,buyer_id,created_at),
 FOREIGN KEY (request_id,buyer_id,created_at)
  REFERENCES cooperation_procurement_settlement_identities(request_id,buyer_id,created_at),
 FOREIGN KEY (buyer_id) REFERENCES organization_operators(id),
 FOREIGN KEY (hold_id) REFERENCES ledger_holds(id),
 FOREIGN KEY (supplier_id) REFERENCES organization_operators(id),
 FOREIGN KEY (shortfall_operator_id) REFERENCES organization_operators(id)
) PARTITION BY RANGE (created_at);

SELECT tokenhub_create_upgrade_partitions('cooperation_procurement_settlements',
 'procurement_settlements_before_partitioning','created_at');

INSERT INTO cooperation_procurement_settlement_identities(request_id,buyer_id,created_at,hold_id)
 SELECT request_id,buyer_id,created_at,hold_id FROM procurement_settlements_before_partitioning;
INSERT INTO cooperation_procurement_settlements SELECT * FROM procurement_settlements_before_partitioning;

ALTER TABLE cooperation_procurement_settlement_identities ADD FOREIGN KEY (request_id,buyer_id,created_at)
 REFERENCES cooperation_procurement_settlements(request_id,buyer_id,created_at) DEFERRABLE INITIALLY DEFERRED;

DROP TABLE procurement_settlements_before_partitioning;

CREATE INDEX cooperation_procurement_shortfall_operator_time
 ON cooperation_procurement_settlements(shortfall_operator_id,created_at)
 WHERE shortfall_operator_id IS NOT NULL;
CREATE INDEX cooperation_procurement_settlements_buyer_time
 ON cooperation_procurement_settlements(buyer_id,created_at);

CREATE FUNCTION cooperation_sync_procurement_settlement_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  INSERT INTO cooperation_procurement_settlement_identities(request_id,buyer_id,created_at,hold_id)
   VALUES (NEW.request_id,NEW.buyer_id,NEW.created_at,NEW.hold_id);
  RETURN NEW;
 END IF;
 DELETE FROM cooperation_procurement_settlement_identities
 WHERE request_id=OLD.request_id AND buyer_id=OLD.buyer_id;
 RETURN OLD;
END $$;

CREATE TRIGGER cooperation_procurement_settlement_identity_insert BEFORE INSERT ON cooperation_procurement_settlements
 FOR EACH ROW EXECUTE FUNCTION cooperation_sync_procurement_settlement_identity();
CREATE TRIGGER cooperation_procurement_settlement_identity_delete AFTER DELETE ON cooperation_procurement_settlements
 FOR EACH ROW EXECUTE FUNCTION cooperation_sync_procurement_settlement_identity();
CREATE TRIGGER cooperation_procurement_settlement_identity_immutable
 BEFORE UPDATE OF request_id,buyer_id,created_at,hold_id ON cooperation_procurement_settlements
 FOR EACH ROW WHEN (ROW(OLD.request_id,OLD.buyer_id,OLD.created_at,OLD.hold_id)
                IS DISTINCT FROM ROW(NEW.request_id,NEW.buyer_id,NEW.created_at,NEW.hold_id))
 EXECUTE FUNCTION tokenhub_immutable_partition_identity();
CREATE TRIGGER cooperation_procurement_identity_immutable BEFORE UPDATE ON cooperation_procurement_settlement_identities
 FOR EACH ROW EXECUTE FUNCTION tokenhub_immutable_partition_identity();
