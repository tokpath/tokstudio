ALTER TABLE commerce_packages
    ADD COLUMN arbitrary_amount BOOLEAN NOT NULL DEFAULT FALSE,
    ADD CONSTRAINT commerce_arbitrary_package_no_renewal
        CHECK (NOT arbitrary_amount OR NOT renewal_enabled);

CREATE UNIQUE INDEX commerce_one_arbitrary_package_per_operator
    ON commerce_packages (operator_id) WHERE arbitrary_amount;

ALTER TABLE commerce_package_quotes
    ALTER COLUMN price_money DROP NOT NULL,
    ALTER COLUMN paid_atg DROP NOT NULL,
    ADD COLUMN arbitrary_amount BOOLEAN NOT NULL DEFAULT FALSE,
    ADD CONSTRAINT commerce_package_quote_amount_mode CHECK (
        (arbitrary_amount AND price_money IS NULL AND paid_atg IS NULL AND gift_atg = 0 AND period = 'lifetime')
        OR (NOT arbitrary_amount AND price_money IS NOT NULL AND paid_atg IS NOT NULL)
    );

CREATE FUNCTION commerce_ensure_arbitrary_amount_package(operating_id UUID) RETURNS VOID
LANGUAGE plpgsql AS $$
DECLARE
    plan_id UUID;
    plan_quote_id UUID;
BEGIN
    INSERT INTO commerce_packages (id, operator_id, name, arbitrary_amount, created_at)
    VALUES (gen_random_uuid(), operating_id, '任意金额', TRUE, now())
    ON CONFLICT (operator_id) WHERE arbitrary_amount DO NOTHING
    RETURNING id INTO plan_id;

    IF plan_id IS NOT NULL THEN
        plan_quote_id := gen_random_uuid();
        INSERT INTO commerce_package_quotes
            (id, package_id, operator_id, version, arbitrary_amount, gift_atg, period, timezone, terms_reference, created_at)
        VALUES
            (plan_quote_id, plan_id, operating_id, 1, TRUE, 0, 'lifetime', 'Asia/Shanghai', 'package-terms:' || plan_id::text || ':v1', now());
        UPDATE commerce_packages SET current_quote_id = plan_quote_id WHERE id = plan_id;
    END IF;
END;
$$;

CREATE FUNCTION commerce_initialize_operator_packages() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM commerce_ensure_arbitrary_amount_package(NEW.id);
    RETURN NEW;
END;
$$;

CREATE TRIGGER commerce_initialize_operator_packages
    AFTER INSERT ON organization_operators
    FOR EACH ROW EXECUTE FUNCTION commerce_initialize_operator_packages();

SELECT commerce_ensure_arbitrary_amount_package(id) FROM organization_operators;
