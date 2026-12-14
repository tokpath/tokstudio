-- Receipt processing, including a later manual delivery, always resolves to
-- the original order month. Changes of state do not move sales across months.
CREATE TABLE atg_order_identities(
 id uuid PRIMARY KEY, created_at timestamptz NOT NULL,
 customer_id uuid NOT NULL, business_key text NOT NULL, hold_id uuid NOT NULL UNIQUE,
 UNIQUE(customer_id,business_key)
);
CREATE TABLE atg_commission_identities(
 id uuid PRIMARY KEY, created_at timestamptz NOT NULL,
 order_id uuid NOT NULL, hop smallint NOT NULL, UNIQUE(order_id,hop)
);
INSERT INTO atg_order_identities SELECT id,created_at,customer_id,business_key,hold_id FROM atg_orders;
INSERT INTO atg_commission_identities SELECT id,created_at,order_id,hop FROM atg_commissions;
CREATE FUNCTION atg_register_sale() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_ARGV[0]='commission' THEN
  INSERT INTO atg_commission_identities VALUES(NEW.id,NEW.created_at,NEW.order_id,NEW.hop);
 ELSIF TG_OP='INSERT' THEN
  INSERT INTO atg_order_identities VALUES(NEW.id,NEW.created_at,NEW.customer_id,NEW.business_key,NEW.hold_id);
 ELSIF (NEW.id,NEW.created_at,NEW.customer_id,NEW.business_key,NEW.hold_id) IS DISTINCT FROM
       (OLD.id,OLD.created_at,OLD.customer_id,OLD.business_key,OLD.hold_id) THEN
  RAISE EXCEPTION 'order identity cannot change' USING ERRCODE='23514';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER atg_order_register BEFORE INSERT OR UPDATE OF id,created_at,customer_id,business_key,hold_id ON atg_orders
 FOR EACH ROW EXECUTE FUNCTION atg_register_sale('order');
CREATE TRIGGER atg_commission_register BEFORE INSERT ON atg_commissions
 FOR EACH ROW EXECUTE FUNCTION atg_register_sale('commission');
CREATE TRIGGER atg_commission_immutable BEFORE UPDATE OR DELETE ON atg_commissions
 FOR EACH ROW EXECUTE FUNCTION ledger_immutable_fact();
CREATE TRIGGER atg_order_keys_immutable BEFORE UPDATE OR DELETE ON atg_order_identities
 FOR EACH ROW EXECUTE FUNCTION ledger_immutable_fact();
CREATE TRIGGER atg_commission_keys_immutable BEFORE UPDATE OR DELETE ON atg_commission_identities
 FOR EACH ROW EXECUTE FUNCTION ledger_immutable_fact();
