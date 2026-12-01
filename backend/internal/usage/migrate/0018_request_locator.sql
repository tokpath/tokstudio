-- Domain-only installations use the same lookup contract as the full service.
CREATE VIEW usage_request_identities AS
 SELECT id,accepted_at,key_id,source,business_key FROM usage_requests;
