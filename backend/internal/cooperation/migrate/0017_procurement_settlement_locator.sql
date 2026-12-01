-- Domain-only installations use the same lookup contract as the full service.
CREATE VIEW cooperation_procurement_settlement_identities AS
 SELECT request_id,buyer_id,created_at FROM cooperation_procurement_settlements;
