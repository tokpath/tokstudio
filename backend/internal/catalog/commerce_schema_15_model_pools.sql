CREATE TABLE tokenhub_model_pools (
 id text PRIMARY KEY,
 name text NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 200),
 description text NOT NULL DEFAULT '',
 version bigint NOT NULL CHECK (version>0)
);
INSERT INTO tokenhub_model_pools(id,name,version)
VALUES('00000000-0000-0000-0000-000000000001','Malaysia专属池',1);

ALTER TABLE tokenhub_public_models
 ADD COLUMN pool_id text NOT NULL DEFAULT '00000000-0000-0000-0000-000000000001' REFERENCES tokenhub_model_pools(id),
 ADD COLUMN call_name text;
UPDATE tokenhub_public_models SET call_name=id;
ALTER TABLE tokenhub_public_models
 ALTER COLUMN call_name SET NOT NULL,
 ADD CONSTRAINT tokenhub_public_models_pool_call_name_key UNIQUE(pool_id,call_name);

CREATE TABLE tokenhub_model_pool_authorizations (
 seller_id text NOT NULL,
 buyer_id text NOT NULL,
 pool_id text NOT NULL REFERENCES tokenhub_model_pools(id),
 enabled boolean NOT NULL,
 version bigint NOT NULL CHECK (version>0),
 PRIMARY KEY(seller_id,buyer_id,pool_id),
 CHECK(seller_id<>buyer_id)
);
CREATE INDEX tokenhub_model_pool_authorizations_buyer ON tokenhub_model_pool_authorizations(buyer_id,pool_id) WHERE enabled;

CREATE TABLE tokenhub_model_pool_listings (
 operator_id text NOT NULL,
 pool_id text NOT NULL REFERENCES tokenhub_model_pools(id),
 enabled boolean NOT NULL,
 version bigint NOT NULL CHECK (version>0),
 PRIMARY KEY(operator_id,pool_id)
);
CREATE INDEX tokenhub_model_pool_listings_pool ON tokenhub_model_pool_listings(pool_id) WHERE enabled;

INSERT INTO tokenhub_model_pool_authorizations(seller_id,buyer_id,pool_id,enabled,version)
SELECT a.seller_id,a.buyer_id,m.pool_id,bool_or(a.enabled),max(a.version)
FROM tokenhub_model_authorizations a JOIN tokenhub_public_models m ON m.id=a.public_model_id
GROUP BY a.seller_id,a.buyer_id,m.pool_id;

INSERT INTO tokenhub_model_pool_listings(operator_id,pool_id,enabled,version)
SELECT l.operator_id,m.pool_id,bool_or(l.enabled),max(l.version)
FROM tokenhub_model_listings l JOIN tokenhub_public_models m ON m.id=l.public_model_id
GROUP BY l.operator_id,m.pool_id;

-- A queued change for one model cannot become a change for every model in the pool.
UPDATE tokenhub_catalog_changes
SET state='superseded',error_code='model_pool_access_replaced'
WHERE kind IN ('listing','authorization') AND state IN ('announcing','announced');
