CREATE TABLE portal_renewal_work (
 subscription_id uuid PRIMARY KEY REFERENCES commerce_subscriptions(id) ON DELETE CASCADE,
 cycle_due_at timestamptz NOT NULL,
 next_check_at timestamptz,
 due_pending boolean NOT NULL
);
CREATE INDEX portal_renewal_next_check ON portal_renewal_work(next_check_at,subscription_id)
 WHERE next_check_at IS NOT NULL;
CREATE INDEX portal_renewal_next_due ON portal_renewal_work(cycle_due_at,subscription_id)
 WHERE due_pending;
CREATE INDEX commerce_renewal_customer_lookup ON commerce_subscriptions(operator_id,customer_id,next_due_at)
 WHERE status IN ('active','needs_funds');
CREATE INDEX commerce_renewal_customer_status_lookup ON commerce_subscriptions(customer_id)
 WHERE status IN ('active','needs_funds');
CREATE INDEX commerce_renewal_package_lookup ON commerce_subscriptions(package_id,next_due_at)
 WHERE status IN ('active','needs_funds');

-- Existing overdue subscriptions get one due check. The commerce state and
-- notification keys still determine whether another charge or notice is owed.
INSERT INTO portal_renewal_work(subscription_id,cycle_due_at,next_check_at,due_pending)
 SELECT id,next_due_at,CASE WHEN next_due_at>statement_timestamp()
   THEN next_due_at-interval '72 hours' END,true
 FROM commerce_subscriptions WHERE status IN ('active','needs_funds');

CREATE FUNCTION portal_request_renewal_checks(subscriptions uuid[], field text DEFAULT '', target uuid DEFAULT NULL)
 RETURNS void LANGUAGE plpgsql AS $$
DECLARE requested boolean; requested_at timestamptz := clock_timestamp();
BEGIN
 -- Lock even an already requested check so dispatch cannot consume it before
 -- the funding or eligibility change becomes visible to its job.
 WITH targets AS (
  SELECT unnest(subscriptions) AS id
  UNION ALL
  SELECT s.id FROM commerce_subscriptions s
  WHERE target IS NOT NULL AND s.status IN ('active','needs_funds') AND (
   (field='package' AND s.package_id=target)
   OR (field='operator' AND s.operator_id=target)
   OR (field='customer' AND s.customer_id=target)
   OR (field='brand' AND EXISTS (SELECT 1 FROM organization_operators o WHERE o.id=s.operator_id AND o.brand_id=target))
  )
 ), locked AS MATERIALIZED (
  SELECT w.subscription_id,w.next_check_at,GREATEST(w.cycle_due_at-interval '72 hours',requested_at) AS check_at
  FROM portal_renewal_work w JOIN targets t ON t.id=w.subscription_id
  ORDER BY w.subscription_id FOR UPDATE OF w
 ), changed AS (
  UPDATE portal_renewal_work w SET next_check_at=l.check_at
  FROM locked l WHERE w.subscription_id=l.subscription_id
  AND (l.next_check_at IS NULL OR l.next_check_at>l.check_at)
 )
 SELECT EXISTS(SELECT 1 FROM locked WHERE check_at<=clock_timestamp()) INTO requested;
 IF requested THEN
  PERFORM pg_notify('tokenhub_worker_'||md5(current_schema()),'renewals');
 END IF;
END $$;

CREATE FUNCTION portal_sync_renewal_work() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='UPDATE' THEN
  IF NEW.status NOT IN ('active','needs_funds') THEN
   DELETE FROM portal_renewal_work WHERE subscription_id=NEW.id;
   RETURN NEW;
  END IF;
  IF OLD.status IN ('active','needs_funds') AND NEW.next_due_at=OLD.next_due_at THEN
   IF (NEW.operator_id,NEW.customer_id,NEW.package_id,NEW.authorized_quote_id,NEW.authorization_evidence,NEW.allow_commission)
     IS DISTINCT FROM (OLD.operator_id,OLD.customer_id,OLD.package_id,OLD.authorized_quote_id,OLD.authorization_evidence,OLD.allow_commission)
     OR (OLD.status='needs_funds' AND NEW.status='active') THEN
    PERFORM portal_request_renewal_checks(ARRAY[NEW.id]);
   END IF;
   RETURN NEW;
  END IF;
 ELSIF NEW.status NOT IN ('active','needs_funds') THEN
  RETURN NEW;
 END IF;
 INSERT INTO portal_renewal_work(subscription_id,cycle_due_at,next_check_at,due_pending)
 VALUES(NEW.id,NEW.next_due_at,NEW.next_due_at-interval '72 hours',true)
 ON CONFLICT(subscription_id) DO UPDATE
 SET cycle_due_at=EXCLUDED.cycle_due_at,next_check_at=EXCLUDED.next_check_at,due_pending=true;
 PERFORM pg_notify('tokenhub_worker_'||md5(TG_TABLE_SCHEMA),'renewals');
 RETURN NEW;
END $$;
CREATE TRIGGER commerce_subscription_renewal_work
 AFTER INSERT OR UPDATE OF operator_id,customer_id,package_id,authorized_quote_id,authorization_evidence,allow_commission,status,next_due_at
 ON commerce_subscriptions FOR EACH ROW EXECUTE FUNCTION portal_sync_renewal_work();

CREATE FUNCTION portal_check_customer_renewals(operator uuid, customer uuid, commission boolean) RETURNS void LANGUAGE sql AS $$
 SELECT portal_request_renewal_checks(ARRAY(
  SELECT s.id FROM commerce_subscriptions s
  WHERE s.operator_id=operator AND s.customer_id=customer AND s.status IN ('active','needs_funds')
   AND (NOT commission OR s.allow_commission)
 ))
$$;

CREATE FUNCTION portal_check_renewal_wallet() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='INSERT' THEN
  IF NEW.balance=NEW.held THEN RETURN NEW; END IF;
 ELSIF NEW.balance-NEW.held=OLD.balance-OLD.held THEN
  RETURN NEW;
 END IF;
 PERFORM portal_check_customer_renewals(NEW.operator_id,NEW.owner_id,NEW.purpose='commission:available');
 RETURN NEW;
END $$;
CREATE TRIGGER ledger_wallet_renewal_check AFTER INSERT OR UPDATE OF balance,held ON ledger_accounts
 FOR EACH ROW WHEN (NEW.unit='MONEY' AND NEW.purpose IN ('customer:money','commission:available'))
 EXECUTE FUNCTION portal_check_renewal_wallet();

CREATE FUNCTION portal_check_renewal_commission_lot() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='UPDATE' THEN
  IF (NEW.operator_id,NEW.amount_money-NEW.reserved_money-NEW.consumed_money)
   IS NOT DISTINCT FROM (OLD.operator_id,OLD.amount_money-OLD.reserved_money-OLD.consumed_money) THEN
   RETURN NEW;
  END IF;
  IF NEW.operator_id<>OLD.operator_id THEN
   PERFORM portal_check_customer_renewals(OLD.operator_id,OLD.customer_id,true);
  END IF;
 END IF;
 PERFORM portal_check_customer_renewals(NEW.operator_id,NEW.customer_id,true);
 RETURN NEW;
END $$;
CREATE TRIGGER incentives_lot_renewal_check AFTER INSERT OR UPDATE OF operator_id,amount_money,reserved_money,consumed_money
 ON incentives_commission_funding_lots FOR EACH ROW EXECUTE FUNCTION portal_check_renewal_commission_lot();

CREATE FUNCTION portal_check_renewal_commission_source() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE entry uuid; owner record;
BEGIN
 IF TG_TABLE_NAME='incentives_commission_entry_flags' THEN
  IF TG_OP='DELETE' THEN
   IF NOT OLD.active OR OLD.blocked_money=0 THEN RETURN OLD; END IF;
   entry := OLD.entry_id;
  ELSE
   IF TG_OP='UPDATE' THEN
    IF (CASE WHEN NEW.active THEN NEW.blocked_money ELSE 0 END)=
       (CASE WHEN OLD.active THEN OLD.blocked_money ELSE 0 END) THEN RETURN NEW; END IF;
   ELSIF NOT NEW.active OR NEW.blocked_money=0 THEN RETURN NEW;
   END IF;
   entry := NEW.entry_id;
  END IF;
 ELSE
  IF TG_OP='DELETE' THEN
   IF OLD.state<>'reserved' OR NOT EXISTS(
    SELECT 1 FROM incentives_commission_funding_commands WHERE id=OLD.command_id AND kind='dispute'
   ) THEN RETURN OLD; END IF;
   entry := OLD.entry_id;
  ELSE
   IF TG_OP='UPDATE' THEN
    IF (CASE WHEN NEW.state='reserved' THEN NEW.amount_money ELSE 0 END)=
       (CASE WHEN OLD.state='reserved' THEN OLD.amount_money ELSE 0 END) THEN RETURN NEW; END IF;
   ELSIF NEW.state<>'reserved' THEN RETURN NEW;
   END IF;
   IF NOT EXISTS(
    SELECT 1 FROM incentives_commission_funding_commands WHERE id=NEW.command_id AND kind='dispute'
   ) THEN RETURN NEW; END IF;
   entry := NEW.entry_id;
  END IF;
 END IF;
 SELECT l.operator_id,l.customer_id INTO owner FROM incentives_commission_funding_lots l WHERE l.entry_id=entry;
 IF FOUND THEN
  PERFORM portal_check_customer_renewals(owner.operator_id,owner.customer_id,true);
 END IF;
 RETURN NULL;
END $$;
CREATE TRIGGER incentives_flag_renewal_check AFTER INSERT OR UPDATE OF active,blocked_money OR DELETE
 ON incentives_commission_entry_flags FOR EACH ROW EXECUTE FUNCTION portal_check_renewal_commission_source();
CREATE TRIGGER incentives_dispute_renewal_check AFTER INSERT OR UPDATE OF state,amount_money OR DELETE
 ON incentives_commission_funding_allocations FOR EACH ROW EXECUTE FUNCTION portal_check_renewal_commission_source();

CREATE FUNCTION portal_check_renewal_commission_allowed() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.release_blocked IS DISTINCT FROM COALESCE((
  SELECT f.release_blocked FROM incentives_function_states f
  WHERE f.operator_id=NEW.operator_id AND f.customer_id=NEW.customer_id
  AND (f.effective_at,f.business_sequence)<(NEW.effective_at,NEW.business_sequence)
  ORDER BY f.effective_at DESC,f.business_sequence DESC LIMIT 1
 ),false) THEN
  PERFORM portal_check_customer_renewals(NEW.operator_id,NEW.customer_id,true);
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER incentives_function_renewal_check AFTER INSERT ON incentives_function_states
 FOR EACH ROW EXECUTE FUNCTION portal_check_renewal_commission_allowed();

CREATE FUNCTION portal_check_renewal_business() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE scope text := TG_ARGV[0]; target uuid; row_data jsonb;
BEGIN
 IF TG_OP='DELETE' THEN
  row_data := to_jsonb(OLD);
 ELSE
  row_data := to_jsonb(NEW);
 END IF;
 target := (row_data->>TG_ARGV[1])::uuid;
 IF TG_TABLE_NAME='organization_scope_freezes' THEN
  scope := row_data->>'scope_kind';
 END IF;
 PERFORM portal_request_renewal_checks(NULL,scope,target);
 RETURN NULL;
END $$;
CREATE TRIGGER commerce_package_renewal_check AFTER UPDATE OF current_quote_id,renewal_enabled ON commerce_packages
 FOR EACH ROW WHEN (NEW.renewal_enabled AND (NEW.current_quote_id,NEW.renewal_enabled) IS DISTINCT FROM (OLD.current_quote_id,OLD.renewal_enabled))
 EXECUTE FUNCTION portal_check_renewal_business('package','id');
CREATE TRIGGER organization_status_renewal_check AFTER UPDATE OF renewal ON organization_operator_statuses
 FOR EACH ROW WHEN (NEW.renewal AND NOT OLD.renewal) EXECUTE FUNCTION portal_check_renewal_business('operator','operator_id');
CREATE TRIGGER organization_operator_renewal_check AFTER UPDATE OF lifecycle ON organization_operators
 FOR EACH ROW WHEN (NEW.lifecycle='active' AND NEW.lifecycle<>OLD.lifecycle) EXECUTE FUNCTION portal_check_renewal_business('operator','id');
CREATE TRIGGER organization_brand_renewal_check AFTER UPDATE OF status ON organization_brands
 FOR EACH ROW WHEN (NEW.status='active' AND NEW.status<>OLD.status) EXECUTE FUNCTION portal_check_renewal_business('brand','id');
CREATE TRIGGER organization_customer_renewal_check AFTER UPDATE OF status ON organization_customers
 FOR EACH ROW WHEN (NEW.status='active' AND NEW.status<>OLD.status) EXECUTE FUNCTION portal_check_renewal_business('customer','id');
CREATE TRIGGER organization_supply_renewal_check AFTER UPDATE OF status ON organization_supply_agreements
 FOR EACH ROW WHEN (NEW.status='active' AND NEW.status<>OLD.status) EXECUTE FUNCTION portal_check_renewal_business('operator','buyer_id');
CREATE TRIGGER organization_takeover_renewal_check AFTER DELETE ON organization_takeover_locks
 FOR EACH ROW EXECUTE FUNCTION portal_check_renewal_business('operator','operator_id');
CREATE TRIGGER organization_unfreeze_renewal_check AFTER UPDATE OF enabled ON organization_scope_freezes
 FOR EACH ROW WHEN (OLD.enabled AND NOT NEW.enabled AND NEW.action IN ('renewal','all_new_business'))
 EXECUTE FUNCTION portal_check_renewal_business('','scope_id');
CREATE TRIGGER organization_ownership_renewal_check AFTER INSERT ON organization_service_ownerships
 FOR EACH ROW WHEN (NEW.ended_at IS NULL) EXECUTE FUNCTION portal_check_renewal_business('customer','customer_id');

CREATE FUNCTION portal_notify_finished_renewal() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 PERFORM pg_notify('tokenhub_worker_'||md5(TG_TABLE_SCHEMA),'renewals');
 RETURN NEW;
END $$;
CREATE TRIGGER durable_renewal_finished AFTER UPDATE OF status ON durable_jobs
 FOR EACH ROW WHEN (NEW.queue='portal-maintenance' AND NEW.kind='renewal'
  AND NEW.status IN ('completed','dead') AND NEW.status<>OLD.status)
 EXECUTE FUNCTION portal_notify_finished_renewal();
