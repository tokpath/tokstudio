-- Deliver hints only after the business transaction commits. A worker always
-- reads these durable rows again before handing work to the existing claimers.
CREATE FUNCTION notify_portal_worker() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE wakeup text;
BEGIN
 IF TG_NARGS = 0 THEN
  wakeup := NEW.queue;
 ELSE
  wakeup := TG_ARGV[0];
 END IF;
 PERFORM pg_notify('tokenhub_worker_'||md5(TG_TABLE_SCHEMA),wakeup);
 RETURN NEW;
END $$;

CREATE TRIGGER durable_jobs_worker_wakeup AFTER INSERT OR UPDATE OF status,available_at ON durable_jobs
 FOR EACH ROW WHEN (NEW.status='pending' AND NEW.queue IN ('portal-mail','portal-delivery',
  'portal-price-check','portal-maintenance','portal-commerce-notifications','portal-incentive-notifications','portal-image-tasks'))
 EXECUTE FUNCTION notify_portal_worker();

CREATE TRIGGER payments_inbox_worker_wakeup AFTER INSERT OR UPDATE OF state,next_attempt_at ON payments_webhook_inbox
 FOR EACH ROW WHEN (NEW.state='pending') EXECUTE FUNCTION notify_portal_worker('payments');
CREATE TRIGGER payments_facts_worker_wakeup AFTER INSERT OR UPDATE OF state,receipt_id ON payments_verified_facts
 FOR EACH ROW WHEN (NEW.kind='receipt' AND COALESCE(NEW.receipt_id,'')=''
  AND NEW.state IN ('awaiting_settlement','verified_pending_receipt','verified'))
 EXECUTE FUNCTION notify_portal_worker('payments');
CREATE TRIGGER operations_deliveries_worker_wakeup AFTER INSERT OR UPDATE OF state,next_attempt_at ON operations_deliveries
 FOR EACH ROW WHEN (NEW.state='pending') EXECUTE FUNCTION notify_portal_worker('notifications');
CREATE TRIGGER operations_exports_worker_wakeup AFTER INSERT OR UPDATE OF state ON operations_exports
 FOR EACH ROW WHEN (NEW.state='pending') EXECUTE FUNCTION notify_portal_worker('exports');
CREATE TRIGGER replenishment_authorizations_worker_wakeup AFTER INSERT OR UPDATE OF enabled,updated_at
 ON cooperation_replenishment_authorizations FOR EACH ROW WHEN (NEW.enabled)
 EXECUTE FUNCTION notify_portal_worker('replenishment');
CREATE TRIGGER replenishment_attempts_worker_wakeup AFTER INSERT OR UPDATE OF state ON cooperation_replenishment_attempts
 FOR EACH ROW WHEN (NEW.lease_until IS NULL) EXECUTE FUNCTION notify_portal_worker('replenishment');

CREATE FUNCTION notify_portal_replenishment_order() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE purchase_id uuid;
BEGIN
 IF TG_TABLE_NAME='payments_verified_facts' THEN
  IF NOT pg_input_is_valid(NEW.order_id,'uuid') THEN RETURN NEW; END IF;
  purchase_id := NEW.order_id::uuid;
 ELSE
  purchase_id := NEW.id;
 END IF;
 IF EXISTS (SELECT 1 FROM cooperation_replenishment_attempts j WHERE j.purchase_order_id=purchase_id
  AND j.state NOT IN ('completed','cancelled_unpaid','failed_unpaid')) THEN
  PERFORM pg_notify('tokenhub_worker_'||md5(TG_TABLE_SCHEMA),'replenishment');
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER replenishment_orders_worker_wakeup AFTER UPDATE OF status ON cooperation_purchase_orders
 FOR EACH ROW WHEN (NEW.status IN ('paid','completed','closed') AND NEW.status IS DISTINCT FROM OLD.status)
 EXECUTE FUNCTION notify_portal_replenishment_order();
CREATE TRIGGER replenishment_receipts_worker_wakeup AFTER INSERT OR UPDATE OF receipt_id ON payments_verified_facts
 FOR EACH ROW WHEN (NEW.kind='receipt' AND COALESCE(NEW.receipt_id,'')<>'')
 EXECUTE FUNCTION notify_portal_replenishment_order();

CREATE TRIGGER media_requests_worker_wakeup AFTER INSERT ON usage_requests
 FOR EACH ROW WHEN (NEW.async_image OR NEW.operation='video') EXECUTE FUNCTION notify_portal_worker('usage');
CREATE TRIGGER commerce_events_worker_wakeup AFTER INSERT ON commerce_events
 FOR EACH ROW WHEN (NEW.published_at IS NULL) EXECUTE FUNCTION notify_portal_worker('commerce_events');
CREATE TRIGGER incentive_events_worker_wakeup AFTER INSERT ON incentives_events
 FOR EACH ROW WHEN (NEW.published_at IS NULL) EXECUTE FUNCTION notify_portal_worker('incentive_events');
CREATE TRIGGER remediation_events_worker_wakeup AFTER INSERT ON remediation_events
 FOR EACH ROW EXECUTE FUNCTION notify_portal_worker('remediation_events');
CREATE TRIGGER delivery_recovery_worker_wakeup AFTER INSERT OR UPDATE OF status ON commerce_orders
 FOR EACH ROW WHEN (NEW.status IN ('paid','exception')) EXECUTE FUNCTION notify_portal_worker('delivery_recovery');
CREATE TRIGGER registration_rewards_worker_wakeup AFTER INSERT OR UPDATE OF status ON incentives_registration_promises
 FOR EACH ROW WHEN (NEW.status='pending_delivery') EXECUTE FUNCTION notify_portal_worker('registration_rewards');
CREATE TRIGGER model_pricing_worker_wakeup AFTER UPDATE OF sync_requested ON model_pricing_settings
 FOR EACH ROW WHEN (NEW.sync_requested AND NEW.sync_requested IS DISTINCT FROM OLD.sync_requested)
 EXECUTE FUNCTION notify_portal_worker('model_pricing');

CREATE INDEX payments_webhook_expired_lease ON payments_webhook_inbox(lease_until) WHERE state='processing';
CREATE INDEX operations_exports_pending ON operations_exports(expires_at) WHERE state='pending';
CREATE INDEX operations_exports_expired_lease ON operations_exports(lease_until) WHERE state='processing';
