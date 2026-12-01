ALTER TABLE usage_requests ADD COLUMN source TEXT NOT NULL DEFAULT 'api' CHECK(source IN ('api','playground'));

UPDATE usage_requests r SET source='playground'
FROM usage_keys k WHERE r.key_id=k.id AND k.kind='playground';

ALTER TABLE usage_requests
 DROP CONSTRAINT usage_requests_key_id_business_key_key,
 ADD UNIQUE (key_id,source,business_key);
