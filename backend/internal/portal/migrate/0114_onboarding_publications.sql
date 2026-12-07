CREATE TABLE portal_onboarding_publications (
 preview_id uuid NOT NULL,
 model_id text NOT NULL,
 operator_id uuid NOT NULL REFERENCES organization_operators(id),
 actor_id uuid NOT NULL REFERENCES portal_staff(id),
 position integer NOT NULL,
 result jsonb NOT NULL,
 snapshot jsonb NOT NULL,
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY (preview_id, model_id)
);

CREATE TABLE portal_onboarding_price_origins (
 price_id text PRIMARY KEY REFERENCES tokenhub_model_price_versions(id),
 automatic_components jsonb NOT NULL
);
