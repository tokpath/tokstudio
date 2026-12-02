DROP INDEX payments_intents_kvoucher_due;
CREATE INDEX payments_intents_kvoucher_due
 ON payments_intents(COALESCE(kvoucher_next_check_at,updated_at),merchant_id,order_id)
 WHERE state IN ('created','outcome_unknown','executing') AND COALESCE(provider_id,'')<>'' AND kvoucher_terminal_checked_at IS NULL;

CREATE OR REPLACE FUNCTION notify_kvoucher_check() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='UPDATE' THEN
  IF (NEW.state,NEW.provider_id) IS NOT DISTINCT FROM (OLD.state,OLD.provider_id) THEN
   RETURN NEW;
  END IF;
 END IF;
 IF NEW.state IN ('created','outcome_unknown','executing') AND COALESCE(NEW.provider_id,'')<>''
    AND EXISTS (SELECT 1 FROM payments_merchants WHERE id=NEW.merchant_id AND driver='kvoucher') THEN
  PERFORM pg_notify('tokenhub_kvoucher_'||md5(TG_TABLE_SCHEMA),'');
 END IF;
 RETURN NEW;
END $$;

DROP INDEX payments_intents_kvoucher_terminal_review;
CREATE INDEX payments_intents_kvoucher_terminal_review
 ON payments_intents(operator_id,kvoucher_terminal_checked_at DESC,order_id DESC,merchant_id DESC)
 WHERE kvoucher_terminal_checked_at IS NOT NULL;

CREATE TRIGGER cooperation_lot_renewal_check AFTER INSERT ON cooperation_procurement_lots
 FOR EACH ROW EXECUTE FUNCTION portal_check_renewal_business('operator','buyer_id');
CREATE TRIGGER cooperation_oversell_renewal_check AFTER UPDATE OF allowance ON cooperation_oversell_policies
 FOR EACH ROW WHEN (NEW.allowance>OLD.allowance) EXECUTE FUNCTION portal_check_renewal_business('operator','operator_id');

-- Give existing failed due checks one chance under the recovery rules.
UPDATE portal_renewal_work w SET next_check_at=clock_timestamp()
 FROM portal_schedules s JOIN durable_jobs j ON j.id=s.last_job_id AND j.kind='renewal' AND j.status='dead'
 WHERE s.id='renewal:'||w.subscription_id::text AND w.cycle_due_at<=statement_timestamp()
 AND NOT w.due_pending AND w.next_check_at IS NULL
 AND (j.payload->>'cycle_due_at' IS NULL OR (j.payload->>'cycle_due_at')::timestamptz=w.cycle_due_at);
