ALTER TABLE portal_sessions ADD COLUMN auth_source text NOT NULL DEFAULT '';

-- One staff principal across workspaces. Customers remain separate per brand.
CREATE TABLE portal_casdoor_staff (
    issuer text NOT NULL, subject text NOT NULL,
    staff_id uuid NOT NULL UNIQUE REFERENCES portal_staff(id),
    PRIMARY KEY (issuer, subject)
);
CREATE TABLE portal_casdoor_customers (
    issuer text NOT NULL, subject text NOT NULL, brand_id uuid NOT NULL,
    customer_id uuid NOT NULL UNIQUE REFERENCES organization_customers(id),
    PRIMARY KEY (issuer, subject, brand_id)
);
