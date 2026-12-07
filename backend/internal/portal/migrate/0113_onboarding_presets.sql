CREATE TABLE portal_onboarding_presets (
 operator_id uuid NOT NULL REFERENCES organization_operators(id),
 name text NOT NULL,
 definition jsonb NOT NULL,
 version bigint NOT NULL DEFAULT 1,
 PRIMARY KEY (operator_id, name)
);
