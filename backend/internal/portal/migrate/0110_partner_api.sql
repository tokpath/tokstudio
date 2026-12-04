CREATE TABLE portal_partner_keys (
    id uuid PRIMARY KEY,
    brand_id uuid NOT NULL REFERENCES organization_brands(id),
    operator_id uuid NOT NULL REFERENCES organization_operators(id),
    name text NOT NULL,
    token_hash text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    revoked_at timestamptz
);
CREATE INDEX portal_partner_keys_operator ON portal_partner_keys(operator_id, created_at, id);

CREATE TABLE portal_partner_customer_bindings (
    operator_id uuid NOT NULL REFERENCES organization_operators(id),
    customer_id uuid NOT NULL REFERENCES organization_customers(id),
    external_user_id text NOT NULL CHECK(char_length(external_user_id) BETWEEN 1 AND 128),
    created_at timestamptz NOT NULL,
    PRIMARY KEY(operator_id, external_user_id),
    UNIQUE(operator_id, customer_id)
);
