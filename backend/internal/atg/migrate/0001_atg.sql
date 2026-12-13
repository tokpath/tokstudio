-- Immutable historical orders and journals are intentionally retained.
-- New sales have a single stock hold, a locked all-in price and no renewals.
CREATE TABLE atg_settings (
 operator_id uuid PRIMARY KEY REFERENCES organization_operators(id),
 tiers jsonb NOT NULL DEFAULT '[]',
 currencies jsonb NOT NULL DEFAULT '["USD"]',
 instructions text NOT NULL DEFAULT '',
 withdrawal_minimum numeric(38,18) NOT NULL DEFAULT 0 CHECK(withdrawal_minimum>=0),
 version bigint NOT NULL DEFAULT 1,
 updated_at timestamptz NOT NULL DEFAULT now(),
 updated_by uuid NOT NULL
);

CREATE TABLE atg_supplies (
 id uuid PRIMARY KEY, supplier_id uuid NOT NULL REFERENCES organization_operators(id), buyer_id uuid NOT NULL REFERENCES organization_operators(id),
 amount numeric(38,18) NOT NULL CHECK (amount>0), currency text NOT NULL, quantity numeric(38,18) NOT NULL CHECK(quantity>0),
 reference text NOT NULL, note text NOT NULL DEFAULT '', received_at timestamptz NOT NULL,
 staff_id uuid NOT NULL, created_at timestamptz NOT NULL,
 reversed_at timestamptz, reversed_by uuid, reversal_reason text NOT NULL DEFAULT '',
 UNIQUE(supplier_id,reference), CHECK (buyer_id<>supplier_id)
);
CREATE INDEX atg_supply_buyer ON atg_supplies(buyer_id,created_at DESC,id);
CREATE INDEX atg_supply_seller ON atg_supplies(supplier_id,created_at DESC,id);

CREATE TABLE atg_campaigns (
 id uuid PRIMARY KEY, operator_id uuid NOT NULL REFERENCES organization_operators(id),
 promoter_id uuid NOT NULL REFERENCES organization_customers(id),
 name text NOT NULL, concession numeric(38,18) NOT NULL CHECK(concession>0 AND concession<1),
 starts_at timestamptz NOT NULL, ends_at timestamptz NOT NULL, enabled boolean NOT NULL,
 per_customer integer NOT NULL CHECK(per_customer>0), max_uses integer NOT NULL DEFAULT 0 CHECK(max_uses>=0),
 version bigint NOT NULL DEFAULT 1, created_at timestamptz NOT NULL DEFAULT now(),
 CHECK(ends_at>starts_at)
);
CREATE INDEX atg_campaign_owner ON atg_campaigns(operator_id,promoter_id,ends_at DESC);

CREATE TABLE atg_orders (
 id uuid PRIMARY KEY, operator_id uuid NOT NULL REFERENCES organization_operators(id),
 customer_id uuid NOT NULL REFERENCES organization_customers(id), business_key text NOT NULL, fingerprint text NOT NULL,
 currency text NOT NULL, amount numeric(38,18) NOT NULL CHECK(amount>0),
 quantity numeric(38,18) NOT NULL CHECK(quantity>0), paid_atg numeric(38,18) NOT NULL CHECK(paid_atg>0),
 commission_atg numeric(38,18) NOT NULL CHECK(commission_atg>=0),
 snapshot jsonb NOT NULL, hold_id uuid NOT NULL UNIQUE REFERENCES ledger_holds(id),
 campaign_id uuid REFERENCES atg_campaigns(id), promoter_id uuid,
 status text NOT NULL CHECK(status IN ('pending','completed','expired','closed')),
 created_at timestamptz NOT NULL, expires_at timestamptz NOT NULL, completed_at timestamptz, closed_at timestamptz,
 grant_id uuid REFERENCES ledger_grants(id), reference text, staff_id uuid, note text NOT NULL DEFAULT '',
 CHECK(expires_at>created_at), CHECK((status='completed')=(grant_id IS NOT NULL)),
 UNIQUE(customer_id,business_key), UNIQUE(operator_id,reference)
);
CREATE INDEX atg_order_customer ON atg_orders(customer_id,created_at DESC,id DESC);
CREATE INDEX atg_order_operator ON atg_orders(operator_id,created_at DESC,id DESC);
CREATE INDEX atg_order_close ON atg_orders(expires_at,id) WHERE status='pending';
CREATE INDEX atg_order_campaign ON atg_orders(campaign_id,customer_id) WHERE campaign_id IS NOT NULL AND status IN ('completed','pending');
CREATE INDEX atg_order_limit ON atg_orders(operator_id,promoter_id,customer_id) WHERE campaign_id IS NOT NULL AND status IN ('completed','pending');

CREATE TABLE atg_commissions (
 id uuid PRIMARY KEY, operator_id uuid NOT NULL REFERENCES organization_operators(id),
 order_id uuid NOT NULL REFERENCES atg_orders(id), customer_id uuid NOT NULL REFERENCES organization_customers(id),
 hop smallint NOT NULL CHECK(hop IN (1,2)), rate numeric(38,18) NOT NULL CHECK(rate>0 AND rate<=1),
 basis numeric(38,18) NOT NULL CHECK(basis>0), amount numeric(38,18) NOT NULL CHECK(amount>0),
 created_at timestamptz NOT NULL, UNIQUE(order_id,hop)
);
CREATE INDEX atg_commission_customer ON atg_commissions(customer_id,created_at DESC,id);
CREATE INDEX atg_commission_operator ON atg_commissions(operator_id,created_at DESC,id);

CREATE TABLE atg_payouts (
 id uuid PRIMARY KEY, operator_id uuid NOT NULL REFERENCES organization_operators(id),
 customer_id uuid NOT NULL REFERENCES organization_customers(id), business_key text NOT NULL, fingerprint text NOT NULL,
 quantity numeric(38,18) NOT NULL CHECK(quantity>0), currency text NOT NULL, amount numeric(38,18) NOT NULL CHECK(amount>0),
 rate numeric(38,18) NOT NULL CHECK(rate>0), rate_date date NOT NULL,
 destination text NOT NULL, hold_id uuid REFERENCES ledger_holds(id),
 status text NOT NULL CHECK(status IN ('pending','paid','declined','converted')),
 staff_id uuid, note text NOT NULL DEFAULT '', created_at timestamptz NOT NULL, completed_at timestamptz,
 UNIQUE(customer_id,business_key)
);
CREATE INDEX atg_payout_customer ON atg_payouts(customer_id,created_at DESC,id);
CREATE INDEX atg_payout_operator ON atg_payouts(operator_id,created_at DESC,id);

CREATE TABLE atg_payment_exceptions (
 id uuid PRIMARY KEY, order_id uuid NOT NULL REFERENCES atg_orders(id),
 operator_id uuid NOT NULL REFERENCES organization_operators(id), reference text NOT NULL, currency text NOT NULL,
 amount numeric(38,18) NOT NULL CHECK(amount>0), note text NOT NULL, created_at timestamptz NOT NULL, staff_id uuid NOT NULL,
 resolved_at timestamptz, resolved_by uuid, resolution text NOT NULL DEFAULT '',
 UNIQUE(operator_id,reference)
);

CREATE TABLE atg_gifts (
 id uuid PRIMARY KEY, operator_id uuid NOT NULL REFERENCES organization_operators(id), customer_id uuid NOT NULL REFERENCES organization_customers(id),
 quantity numeric(38,18) NOT NULL CHECK(quantity>0), staff_id uuid NOT NULL, kind text NOT NULL CHECK(kind IN ('gift','compensation')),
 reason text NOT NULL, created_at timestamptz NOT NULL, grant_id uuid NOT NULL UNIQUE REFERENCES ledger_grants(id)
);
CREATE INDEX atg_gift_operator ON atg_gifts(operator_id,created_at DESC,id);

-- Only transitions into/out of a low-stock window write an alert state.
CREATE TABLE atg_stock_alerts (
 operator_id uuid PRIMARY KEY REFERENCES organization_operators(id), opened_at timestamptz NOT NULL,
 available numeric(38,18) NOT NULL, threshold numeric(38,18) NOT NULL
);

CREATE TABLE atg_cutover (
 id text PRIMARY KEY, operator_id uuid NOT NULL, brand_id uuid NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE atg_opening_stock (
 operator_id uuid PRIMARY KEY, original_atg numeric(38,18) NOT NULL, issued_atg numeric(38,18) NOT NULL,
 deducted_atg numeric(38,18) NOT NULL, created_at timestamptz NOT NULL DEFAULT now()
);
