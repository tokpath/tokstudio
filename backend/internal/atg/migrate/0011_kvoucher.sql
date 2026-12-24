-- Only the merchant's encrypted credentials live here. A disabled method
-- can still reconcile its earlier checks and signed callbacks.
CREATE TABLE atg_kvoucher_merchants (
 operator_id uuid PRIMARY KEY REFERENCES organization_operators(id),
 merchant_id text NOT NULL, sandbox boolean NOT NULL,
 credentials text NOT NULL, hook_id text NOT NULL, hook_url text NOT NULL,
 updated_by uuid NOT NULL, updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(sandbox,merchant_id)
);

-- Bind a unique channel order to the month-independent ATG order identity.
-- No raw callback, PIN, signed form or payer contact data is persisted.
CREATE TABLE atg_kvoucher_orders (
 order_id uuid PRIMARY KEY REFERENCES atg_order_identities(id),
 operator_id uuid NOT NULL REFERENCES atg_kvoucher_merchants(operator_id),
 provider_id text NOT NULL DEFAULT '', order_no text NOT NULL DEFAULT '',
 gross numeric(38,2) NOT NULL DEFAULT 0 CHECK(gross>=0),
 generation integer NOT NULL DEFAULT 0 CHECK(generation>=0),
 claim_id uuid, claim_until timestamptz,
 observed_at timestamptz, event_id text NOT NULL DEFAULT '',
 event_ref_hash text NOT NULL DEFAULT '', reference_hash text NOT NULL DEFAULT '',
 state text NOT NULL DEFAULT 'pending',
 CHECK((provider_id='')=(order_no='')),
 CHECK((claim_id IS NULL)=(claim_until IS NULL)),
 CHECK((event_id='')=(observed_at IS NULL)),
 CHECK((generation=0)=(gross=0))
);
CREATE UNIQUE INDEX atg_kv_id ON atg_kvoucher_orders(operator_id,provider_id) WHERE provider_id<>'';
CREATE UNIQUE INDEX atg_kv_no ON atg_kvoucher_orders(operator_id,order_no) WHERE order_no<>'';
CREATE UNIQUE INDEX atg_kv_event ON atg_kvoucher_orders(operator_id,event_id) WHERE event_id<>'';
CREATE UNIQUE INDEX atg_kv_ref ON atg_kvoucher_orders(operator_id,reference_hash) WHERE reference_hash<>'';

-- Cart IDs are single use. Keep only their digest, even after a re-sign.
CREATE TABLE atg_kvoucher_forms (
 order_id uuid NOT NULL REFERENCES atg_kvoucher_orders(order_id),
 action_id uuid NOT NULL, cart_hash text NOT NULL UNIQUE,
 PRIMARY KEY (order_id,action_id)
);
