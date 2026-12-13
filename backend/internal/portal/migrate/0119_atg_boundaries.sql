-- Keep all historical orders in the original merchant's books. A change of
-- brand must never make a historical receipt a sale of the new merchant.
ALTER TABLE commerce_orders DROP CONSTRAINT commerce_orders_customer_id_brand_id_fkey,
 ADD CONSTRAINT commerce_order_customer_fk FOREIGN KEY(customer_id) REFERENCES organization_customers(id);
ALTER TABLE organization_service_ownerships DROP CONSTRAINT organization_service_ownerships_customer_id_brand_id_fkey,
 ADD COLUMN live_brand_id uuid GENERATED ALWAYS AS (CASE WHEN ended_at IS NULL THEN brand_id END) STORED,
 ADD CONSTRAINT service_customer_fk FOREIGN KEY(customer_id) REFERENCES organization_customers(id),
 ADD CONSTRAINT service_live_customer_fk FOREIGN KEY(customer_id,live_brand_id) REFERENCES organization_customers(id,brand_id);
ALTER TABLE organization_customer_identities ALTER CONSTRAINT organization_customer_identities_customer_id_brand_id_fkey DEFERRABLE INITIALLY IMMEDIATE;

-- Remove legacy scheduling at the source, including triggers that would
-- otherwise enqueue renewal work on an unrelated ledger or membership write.
DO $$
DECLARE t record;
BEGIN
 FOR t IN SELECT tgname,tgrelid::regclass AS rel FROM pg_trigger
 WHERE NOT tgisinternal AND tgrelid IN (SELECT oid FROM pg_class WHERE relnamespace=current_schema()::regnamespace)
 AND (tgname LIKE '%_renewal_check' OR tgname LIKE 'replenishment_%_worker_wakeup'
  OR tgname IN ('commerce_initialize_operator_packages','commerce_subscription_renewal_work',
   'durable_renewal_finished','payments_intents_kvoucher_wakeup','payments_intents_unpaid_orders_wakeup',
   'payments_inbox_worker_wakeup','payments_facts_worker_wakeup')) LOOP
  EXECUTE format('DROP TRIGGER %I ON %s',t.tgname,t.rel);
 END LOOP;
END $$;

DROP TRIGGER commerce_events_worker_wakeup ON commerce_events;
DROP TRIGGER remediation_events_worker_wakeup ON remediation_events;
DROP TRIGGER delivery_recovery_worker_wakeup ON commerce_orders;
DROP TABLE portal_renewal_work;
-- Retired queues cannot be redriven against ATG orders. Keep completed and
-- failure details. Close only technical tasks, never change a receipt.
UPDATE durable_jobs SET status='completed',completed_at=now(),lease_until=NULL,lease_owner='',updated_at=now()
 WHERE status IN ('pending','running','dead') AND (queue IN ('portal-commerce-notifications','portal-delivery','portal-price-check')
 OR (queue='portal-maintenance' AND kind IN ('qualification','renewal','renewal_pause','package_change','expiry',
  'delivery','unpaid_orders','kvoucher_payments','risks','remediation_events')));

DROP TRIGGER operations_deliveries_worker_wakeup ON operations_deliveries;
