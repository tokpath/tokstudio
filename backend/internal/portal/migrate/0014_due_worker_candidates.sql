ALTER TABLE payments_intents ADD COLUMN kvoucher_next_check_at timestamptz;
CREATE INDEX payments_intents_kvoucher_due
 ON payments_intents(COALESCE(kvoucher_next_check_at,updated_at),merchant_id,order_id)
 WHERE state IN ('created','outcome_unknown') AND COALESCE(provider_id,'')<>'';

CREATE FUNCTION notify_kvoucher_check() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='UPDATE' THEN
  IF (NEW.state,NEW.provider_id) IS NOT DISTINCT FROM (OLD.state,OLD.provider_id) THEN
   RETURN NEW;
  END IF;
 END IF;
 IF NEW.state IN ('created','outcome_unknown') AND COALESCE(NEW.provider_id,'')<>''
 AND EXISTS (SELECT 1 FROM payments_merchants WHERE id=NEW.merchant_id AND driver='kvoucher') THEN
  PERFORM pg_notify('tokenhub_kvoucher_'||md5(current_schema()),'');
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER payments_intents_kvoucher_wakeup AFTER INSERT OR UPDATE OF state,provider_id ON payments_intents
 FOR EACH ROW EXECUTE FUNCTION notify_kvoucher_check();

CREATE INDEX incentives_registration_release_due
 ON incentives_registration_promises(expires_at,intent_id) WHERE status='reserved';
CREATE INDEX incentives_unpublished_events
 ON incentives_events(created_at,id) WHERE published_at IS NULL;
CREATE INDEX tokenhub_route_leases_expiry ON tokenhub_route_leases(expires_at,attempt_id);
CREATE INDEX cooperation_replenishment_check_due ON cooperation_replenishment_authorizations(last_checked_at,buyer_id)
 WHERE enabled;

CREATE INDEX durable_jobs_completed_maintenance_age ON durable_jobs(completed_at,id)
 WHERE queue='portal-maintenance' AND status='completed' AND exhausted_at IS NULL;
CREATE INDEX portal_schedules_current_job ON portal_schedules(last_job_id) WHERE last_job_id IS NOT NULL;
