-- Neither this metadata nor estimated unit prices participate in new
-- billing. Retain historical observations once, outside the write path and
-- separately from manual provider statements. Money stays in original units.
DO $$
DECLARE expected bigint;
BEGIN
 SELECT count(reported_cost_amount)+count(reference_cost_amount) INTO expected FROM usage_attempts;
 IF expected>0 THEN
  INSERT INTO history_events(kind,source_key,operator_id,parent_ref,reference,status,currency,amount,
      created_at,occurred_at,details)
   SELECT observation.kind,a.id,(SELECT id FROM organization_operators WHERE kind='platform'),a.request_id,
    a.provider_id,a.cost_status,observation.unit,observation.amount,
    coalesce(observation.observed_at,a.cost_recorded_at,a.started_at),coalesce(observation.observed_at,a.cost_recorded_at),
    jsonb_build_object('upstream_id',a.upstream_id,'supplier_model_id',a.supplier_model_id,'started_at',a.started_at)
   FROM usage_attempts a CROSS JOIN LATERAL (VALUES
    ('supplier_charge',a.reported_cost_currency,a.reported_cost_amount,a.reported_cost_recorded_at),
    ('supplier_reference',a.reference_cost_currency,a.reference_cost_amount,a.reference_cost_recorded_at)
   ) observation(kind,unit,amount,observed_at)
   WHERE observation.amount IS NOT NULL;
  IF expected<>(SELECT count(*) FROM history_events WHERE kind IN ('supplier_charge','supplier_reference'))
   THEN RAISE EXCEPTION 'Historical supplier observations cannot be matched'; END IF;
 END IF;
 IF EXISTS(SELECT FROM usage_requests WHERE supply_holds<>'[]'::jsonb AND
     (jsonb_typeof(supply_holds)<>'array' OR status IN ('accepted','executing','submitted','awaiting_usage'))) THEN
   RAISE EXCEPTION 'Unsettled or unrecognized historical procurement holds';
 END IF;
 INSERT INTO history_events(kind,source_key,operator_id,parent_ref,reference,quantity,status,created_at,occurred_at)
  SELECT 'supply_hold',r.id::text||'/'||s.i,(s.v->>'buyer_id')::uuid,r.id,nullif(s.v->>'hold_id',''),
   (s.v->>'maximum')::numeric,r.status,r.accepted_at,r.completed_at
  FROM usage_requests r CROSS JOIN LATERAL jsonb_array_elements(r.supply_holds) WITH ORDINALITY s(v,i)
  WHERE r.supply_holds<>'[]'::jsonb;
 IF EXISTS(SELECT FROM history_events e LEFT JOIN ledger_holds h ON h.id=(CASE WHEN e.kind='supply_hold' THEN e.reference END)::uuid AND h.operator_id=e.operator_id
     WHERE e.kind='supply_hold' AND e.reference IS NOT NULL AND (h.id IS NULL OR h.status='active')) THEN
   RAISE EXCEPTION 'Historical procurement reservation missing or still active';
 END IF;
END $$;
ALTER TABLE usage_requests DROP COLUMN supply_holds;
ALTER TABLE usage_attempts DROP COLUMN cost_status, DROP COLUMN cost_recorded_at, DROP COLUMN cost_observation,
 DROP COLUMN reference_cost_amount, DROP COLUMN reference_cost_currency, DROP COLUMN reference_cost_recorded_at,
 DROP COLUMN reported_cost_amount, DROP COLUMN reported_cost_currency, DROP COLUMN reported_cost_recorded_at;

-- Secondary evidence and the original book currency. A missing original
-- currency stays unknown. No conversion and no assignment to today's OEM.
INSERT INTO history_events(kind,source_key,operator_id,parent_ref,amount,status,created_at,reference,evidence_ref,details)
 SELECT 'refund_proposal',d.id,d.operator_id,d.leg_id,NULL,'proposed',d.created_at,d.authorization_reference,NULL,
 jsonb_build_object('network',d.network,'asset',d.asset,'route_version',d.route_version)
 FROM remediation_refund_destination_proposals d;
INSERT INTO history_events(kind,source_key,operator_id,receipt_id,amount,created_at,occurred_at,reference,status,details)
 SELECT 'refund_reservation',receipt_id::text||'/'||reference,operator_id,receipt_id,amount_money,created_at,resolved_at,
 reference,state,jsonb_build_object('completed',completed_money) FROM remediation_refund_capacity;
INSERT INTO history_events(kind,source_key,operator_id,parent_ref,created_at,occurred_at,staff_ref,evidence_ref,details)
 SELECT 'payment_valuation',v.id,v.operator_id::uuid,v.fact_id,v.created_at,v.paid_at,v.verified_by,v.evidence_reference,
 jsonb_build_object('version',v.version,'time_proof',v.payment_time_evidence,'rate',v.valuation,'result',v.value)
 FROM payments_receipt_valuations v;
INSERT INTO history_events(kind,source_key,operator_id,amount,quantity,created_at,reference,details)
 SELECT 'supply_position',p.buyer_id,p.buyer_id,p.cost,p.quantity,transaction_timestamp(),p.supplier_id,
 jsonb_build_object('version',p.version,'account',p.account_id) FROM cooperation_procurement_positions p;

-- Historical prices and audit trails are not live configuration or new
-- money. Keep references and the relevant attributes instead of raw events.
INSERT INTO history_events(kind,source_key,operator_id,parent_ref,order_id,receipt_id,created_at,staff_ref,evidence_ref,reference,details)
 SELECT 'sale_audit',e.id,e.operator_id,e.aggregate_id,o.id,r.id,e.created_at,
 e.payload->>'actor_id',CASE WHEN jsonb_typeof(e.payload->'evidence')='string' THEN e.payload->>'evidence' END,e.kind,
 jsonb_strip_nulls(jsonb_build_object('old_status',e.payload#>>'{before,status}','status',e.payload#>>'{after,status}',
 'old_fee_status',e.payload#>>'{before,fee_status}','fee_status',e.payload#>>'{after,fee_status}'))
 FROM commerce_events e LEFT JOIN history_orders o ON o.id=e.aggregate_id AND e.operator_id IN (o.operator_id,o.responsible_id)
 LEFT JOIN history_receipts r ON r.id=e.aggregate_id AND r.operator_id=e.operator_id;
INSERT INTO history_events(kind,source_key,operator_id,order_id,parent_ref,quantity,status,created_at,occurred_at,details)
 SELECT 'stock_commitment',id,operator_id,order_id,buyer_id,atg,status,created_at,updated_at,
 jsonb_build_object('version',catalog_version) FROM cooperation_sales_commitments;
INSERT INTO history_events(kind,source_key,operator_id,receipt_id,parent_ref,amount,currency,created_at)
 SELECT 'invoice_source',s.invoice_id::text||'/'||s.receipt_id,i.operator_id,s.receipt_id,s.invoice_id,s.amount_money,
 nullif(i.currency,''),i.created_at FROM operations_invoice_sources s JOIN operations_invoices i ON i.id=s.invoice_id;
INSERT INTO history_events(kind,source_key,operator_id,reference,created_at,occurred_at,staff_ref,details)
 SELECT 'valuation',id,operator_id,source,created_at,effective_at,actor_id,
 jsonb_build_object('currency',currency,'rate',money_per_unit,'expires_at',expires_at) FROM portal_valuations;

-- Preserve the old book unit for old journal interpretation. New invoices
-- always take their unit from the originating document.
CREATE TABLE history_units(
 version bigint PRIMARY KEY,currency text NOT NULL,atg_per_unit numeric NOT NULL,
 effective_at timestamptz,recorded_at timestamptz,action text,actor_ref text,source_id uuid
);
INSERT INTO history_units
 SELECT version,currency,atg_per_unit,effective_at,created_at,action,actor_id,id FROM ledger_monetary_events;
INSERT INTO history_units(version,currency,atg_per_unit,effective_at,recorded_at,actor_ref,action)
 SELECT version,currency,atg_per_unit,effective_at,confirmed_at,configured_by,'cutover'
 FROM ledger_monetary_settings WHERE effective_at IS NOT NULL ON CONFLICT DO NOTHING;

-- Stored preferences document past consent. No worker may infer permission
-- to send future email from them. Never copy the obsolete transport payload.
INSERT INTO history_events(kind,source_key,operator_id,created_at,details)
 SELECT 'notification_preference',operator_id::text||'/'||recipient_id,operator_id,updated_at,
 jsonb_build_object('recipient_id',recipient_id,'marketing',marketing,'usage_email',usage_email,'language',language)
 FROM operations_preferences;
DO $$
BEGIN
 IF EXISTS(SELECT FROM operations_deliveries d LEFT JOIN operations_notifications n ON n.id=d.notification_id
  WHERE n.id IS NULL OR (n.mail_state,n.mail_attempts,n.mail_error_code,n.mail_accepted_at)
    IS DISTINCT FROM (d.state,d.attempts,d.error_code,d.accepted_at))
 THEN RAISE EXCEPTION 'Historical delivery evidence missing'; END IF;
END $$;
ALTER TABLE operations_notifications DROP COLUMN email_key;

-- Keep original, pre-ATG promotional terms and any nonzero monetary evidence
-- out of the active rule, wallet and per-call schemas. A missing historical
-- currency is left unknown. These rows do not create cash flows.
INSERT INTO history_events(kind,source_key,operator_id,amount,currency,quantity,created_at,occurred_at,details)
 SELECT 'policy_terms',id,operator_id,threshold_money,
   (SELECT currency FROM ledger_monetary_settings WHERE id='platform' AND effective_at IS NOT NULL),threshold_atg,
   transaction_timestamp(),effective_at,jsonb_strip_nulls(jsonb_build_object('version',version,
   'confirmation_seconds',confirmation_seconds,'reward_validity_seconds',reward_validity_seconds))
 FROM incentives_policies WHERE threshold_money<>0 OR confirmation_seconds IS NOT NULL OR reward_validity_seconds IS NOT NULL;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,amount,currency,quantity,created_at,details)
 SELECT 'qualification_balance',operator_id::text||'/'||customer_id,original_operator_id,customer_id,confirmed_money,
   (SELECT currency FROM ledger_monetary_settings WHERE id='platform' AND effective_at IS NOT NULL),paid_atg,
   transaction_timestamp(),jsonb_build_object('operator_id',operator_id,'pending_offset',pending_offset_money)
 FROM incentives_qualification_accounts WHERE confirmed_money<>0 OR pending_offset_money<>0;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,parent_ref,created_at,details)
 SELECT 'reward_terms',intent_id,original_operator_id,customer_id,policy_id,created_at,
   jsonb_build_object('reward_validity_seconds',reward_validity_seconds)
 FROM incentives_registration_promises WHERE reward_validity_seconds IS NOT NULL;
INSERT INTO history_events(kind,source_key,operator_id,parent_ref,created_at,reference,details)
 SELECT 'provider_statement',id,(SELECT id FROM organization_operators WHERE kind='platform'),provider_id,created_at,
   statement_reference,jsonb_build_object('kind',subscription_kind,'coverage',account_coverage)
 FROM model_actual_costs WHERE subscription_kind<>'' OR statement_reference<>'' OR account_coverage<>'';
INSERT INTO history_events(kind,source_key,operator_id,parent_ref,created_at,occurred_at,amount,currency,reference)
 SELECT 'correction_value',id,operator_id,request_id,created_at,created_at,paid_money,
   (SELECT currency FROM ledger_monetary_settings WHERE id='platform' AND effective_at IS NOT NULL),business_key
 FROM usage_charge_corrections WHERE paid_money<>0;
INSERT INTO history_events(kind,source_key,operator_id,parent_ref,created_at,occurred_at,amount,currency,reference)
 SELECT 'takeover_value',id,brand_operator_id,channel_id,created_at,completed_at,cash_money,
   (SELECT currency FROM ledger_monetary_settings WHERE id='platform' AND effective_at IS NOT NULL),contract_reference
 FROM remediation_takeovers WHERE cash_money<>0;
ALTER TABLE incentives_policies DROP COLUMN threshold_money, DROP COLUMN confirmation_seconds, DROP COLUMN reward_validity_seconds;
ALTER TABLE incentives_registration_promises DROP COLUMN reward_validity_seconds;
ALTER TABLE model_actual_costs DROP COLUMN subscription_kind, DROP COLUMN statement_reference, DROP COLUMN account_coverage;
ALTER TABLE usage_charge_corrections DROP COLUMN paid_money;
ALTER TABLE remediation_takeovers DROP COLUMN cash_money;
ALTER TABLE organization_operator_statuses DROP COLUMN renewal;

-- Check even empty tables and detect dropped or fanned-out join results.
DO $$
DECLARE rec record; actual bigint;
BEGIN
 FOR rec IN SELECT kind,source_table FROM (VALUES
 ('sale_audit','commerce_events'),
 ('notification_preference','operations_preferences'),
 ('stock_commitment','cooperation_sales_commitments'),
 ('invoice_source','operations_invoice_sources'),
 ('valuation','portal_valuations'),
 ('campaign','incentives_campaign_versions'),
 ('qualification_source','incentives_confirmation_events'),
 ('commission_correction','incentives_corrections'),
 ('commission_offset','incentives_offsets'),
 ('commission_use','incentives_commission_funding_allocations'),
 ('commission_restore','incentives_commission_funding_restorations'),
 ('withdrawal','incentives_withdrawals'),
 ('commission_hold','incentives_commission_dispute_holds'),
 ('commission_block','incentives_commission_entry_flags'),
 ('contribution_dispute','incentives_event_dispute_holders'),
 ('source_block','incentives_commission_source_flags'),
 ('order_block','incentives_commission_order_flags'),
 ('case','remediation_cases'),
 ('review','remediation_reviews'),
 ('refund_leg','remediation_refund_legs'),
 ('refund_payment','remediation_payment_observations'),
 ('refund_fee','remediation_refund_fee_confirmations'),
 ('refund_route','remediation_refund_destination_authorizations'),
 ('refund_failure','remediation_manual_refund_failures'),
 ('refund_closure','remediation_refund_execution_closures'),
 ('refund_match','remediation_receipt_refund_observations'),
 ('chargeback','remediation_chargebacks'),
 ('recovery','remediation_chargeback_recoveries'),
 ('chargeback_claim','remediation_chargeback_order_claims'),
 ('chargeback_event','remediation_chargeback_events'),
 ('chargeback_hold','remediation_chargeback_holds'),
 ('gift','commerce_manual_gifts'),
 ('subscription','commerce_subscriptions'),
 ('wallet_source','commerce_wallet_funding_lots'),
 ('wallet_use','commerce_wallet_funding_allocations'),
 ('wallet_refund','commerce_wallet_refund_observations'),
 ('stock_delivery','cooperation_procurement_lots'),
 ('usage_cost','cooperation_procurement_settlements'),
 ('stock_reversal','cooperation_procurement_reversals'),
 ('stock_removal','cooperation_procurement_removals'),
 ('replenishment','cooperation_replenishment_attempts'),
 ('responsibility','commerce_responsibility_transfers'),
 ('reconciliation','operations_discrepancies'),
 ('payment_valuation','payments_receipt_valuations'),
 ('refund_proposal','remediation_refund_destination_proposals'),
 ('refund_reservation','remediation_refund_capacity'),
 ('supply_position','cooperation_procurement_positions')
 ) x(kind,source_table) LOOP
  EXECUTE format('SELECT count(*) FROM %I',rec.source_table) INTO actual;
  IF actual<>(SELECT count(*) FROM history_events h WHERE h.kind=rec.kind) THEN
   RAISE EXCEPTION 'Incomplete historical evidence for %',rec.source_table;
  END IF;
 END LOOP;
 IF EXISTS (SELECT FROM remediation_payment_observations o JOIN history_events e
   ON e.kind='refund_payment' AND e.source_key=o.id::text
   WHERE (e.currency,e.amount,e.occurred_at) IS DISTINCT FROM (o.currency,o.amount::numeric,o.occurred_at))
 OR EXISTS (SELECT FROM history_events e JOIN incentives_withdrawals w ON e.source_key=w.id::text
   WHERE e.kind='withdrawal' AND (e.customer_id,e.operator_id,e.status,e.occurred_at)
     IS DISTINCT FROM (w.customer_id,w.original_operator_id,w.status,w.paid_at))
 OR (SELECT count(*) FROM history_channels)<>(SELECT count(*) FROM payments_intents)
  +(SELECT count(*) FROM payments_verified_facts)+(SELECT count(*) FROM payments_kvoucher_review_resolutions)
  +(SELECT count(*) FROM payments_refund_intents)+(SELECT count(*) FROM payments_refund_execution_closures)
  +(SELECT count(*) FROM payments_refund_fact_bindings)
 THEN RAISE EXCEPTION 'Historical refunds, withdrawals or channel confirmations mismatch'; END IF;
END $$;
-- The legacy queue must no longer own live work. Keep unrelated jobs untouched.
DELETE FROM portal_schedules WHERE kind IN ('renewal','renewals','unpaid_orders','coverage','replenishment',
 'kvoucher_payments','payment_webhooks','commerce_events','remediation_events','commission_confirmation');
DELETE FROM durable_jobs WHERE kind IN ('renewal','renewals','unpaid_orders','coverage','replenishment',
 'kvoucher_payments','payment_webhooks','commerce_events','commerce_notification','remediation_events','commission_confirmation');
-- Existing registrations, alarms and live model work retain their own schedules.
CREATE OR REPLACE FUNCTION tokenhub_ensure_existing_monthly_partitions() RETURNS void LANGUAGE plpgsql AS $$
DECLARE
 this_month date := date_trunc('month',clock_timestamp() AT TIME ZONE 'UTC')::date;
 partition_month date;
 parent_table regclass;
BEGIN
 PERFORM pg_advisory_xact_lock(hashtextextended('tokenhub/monthly-partitions/' || current_schema(),0));
 FOREACH parent_table IN ARRAY ARRAY['usage_requests'::regclass,'usage_attempts'::regclass,
  'ledger_entries'::regclass,'ledger_hold_allocations'::regclass,
  'ledger_journals'::regclass,'ledger_holds'::regclass,'atg_orders'::regclass,'atg_commissions'::regclass] LOOP
  FOR partition_month IN SELECT generate_series(this_month - interval '1 month',this_month + interval '2 months',interval '1 month')::date LOOP
   PERFORM tokenhub_create_month_partition(parent_table,partition_month);
  END LOOP;
 END LOOP;
END $$;
-- The prototype outbox only ever installed a notifications-v1 subscriber.
-- Current notices use the domain events and durable_jobs tables instead.
LOCK TABLE outbox_consumers, outbox_consumptions, outbox_events IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
 IF EXISTS (SELECT 1 FROM outbox_events) OR EXISTS (SELECT 1 FROM outbox_consumptions)
    OR EXISTS (SELECT 1 FROM outbox_consumers WHERE name <> 'notifications-v1') THEN
   RAISE EXCEPTION 'Unexpected legacy event queue contents. Preserve and reconcile before retirement.';
 END IF;
END $$;
-- Explicit list, without CASCADE. Any unknown dependency aborts the cutover.
-- Per-model access was superseded by catalog migration 15. Do not apply
-- those flags again over later pool decisions. Fixed oversell alerts are
-- obsolete. Sent notifications, invoices and authorization changes remain.
DROP TABLE
 tokenhub_model_authorizations,
 tokenhub_model_listings,
 operations_risk_rules,
 operations_risk_states,
 operations_deliveries,
 operations_preferences,
 operations_invoice_sources,
 outbox_consumptions,
 outbox_consumers,
 outbox_events,
 commerce_deliveries,
 commerce_events,
 commerce_manual_gifts,
 commerce_orders,
 commerce_package_quotes,
 commerce_packages,
 commerce_receipt_allocations,
 commerce_receipt_funds_reservations,
 commerce_receipts,
 commerce_responsibility_transfers,
 commerce_subscriptions,
 commerce_wallet_funding_allocations,
 commerce_wallet_funding_commands,
 commerce_wallet_funding_lots,
 commerce_wallet_refund_observations,
 cooperation_coverage_rates,
 cooperation_oversell_policies,
 cooperation_procurement_lots,
 cooperation_procurement_positions,
 cooperation_procurement_removals,
 cooperation_procurement_reversals,
 cooperation_procurement_settlement_identities,
 cooperation_procurement_settlements,
 cooperation_purchase_allocations,
 cooperation_purchase_orders,
 cooperation_purchase_quotes,
 cooperation_replenishment_attempts,
 cooperation_replenishment_authorizations,
 cooperation_sales_commitments,
 incentives_campaign_customer_counts,
 incentives_campaign_versions,
 incentives_campaigns,
 incentives_combinations,
 incentives_commission_bases,
 incentives_commission_carries,
 incentives_commission_dispute_holds,
 incentives_commission_entries,
 incentives_commission_entry_flags,
 incentives_commission_entry_identities,
 incentives_commission_funding_allocations,
 incentives_commission_funding_commands,
 incentives_commission_funding_lots,
 incentives_commission_funding_restorations,
 incentives_commission_order_flags,
 incentives_commission_source_flags,
 incentives_confirmation_events,
 incentives_confirmation_identities,
 incentives_corrections,
 incentives_event_dispute_holders,
 incentives_kol_customer_counts,
 incentives_offsets,
 incentives_order_snapshots,
 incentives_withdrawal_settings,
 incentives_withdrawals,
 operations_discrepancies,
 operations_reconciliations,
 payment_method_identities,
 payment_method_versions,
 payments_intents,
 payments_kvoucher_checkout_actions,
 payments_kvoucher_review_resolutions,
 payments_merchant_versions,
 payments_merchants,
 payments_receipt_valuations,
 payments_refund_execution_closures,
 payments_refund_fact_bindings,
 payments_refund_intents,
 payments_verified_facts,
 payments_webhook_inbox,
 portal_onboarding_presets,
 portal_onboarding_price_origins,
 portal_onboarding_publications,
 portal_order_checkout,
 portal_price_checks,
 portal_procurement_checkouts,
 portal_renewal_notices,
 portal_valuations,
 remediation_cases,
 remediation_chargeback_events,
 remediation_chargeback_holds,
 remediation_chargeback_order_claims,
 remediation_chargeback_recoveries,
 remediation_chargebacks,
 remediation_event_publications,
 remediation_external_refund_observations,
 remediation_manual_refund_failures,
 remediation_payment_fact_bindings,
 remediation_payment_observations,
 remediation_receipt_refund_observations,
 remediation_refund_capacity,
 remediation_refund_destination_authorizations,
 remediation_refund_destination_proposals,
 remediation_refund_execution_closures,
 remediation_refund_fee_confirmations,
 remediation_refund_legs,
 remediation_reviews,
 remediation_wallet_links,
 ledger_monetary_events,
 ledger_monetary_settings;
DROP FUNCTION
 commerce_allocate_receipt(),
 commerce_ensure_arbitrary_amount_package(operating_id uuid),
 commerce_immutable_allocation(),
 commerce_immutable_quote(),
 commerce_immutable_wallet_refund(),
 commerce_initialize_operator_packages(),
 commerce_preserve_audit(),
 commerce_preserve_manual_gift(),
 commerce_preserve_order_origin(),
 commerce_preserve_payment_fee(),
 commerce_preserve_subscription_origin(),
 commerce_reserve_receipt_funds(),
 cooperation_preserve_purchase_order_terms(),
 cooperation_preserve_purchase_quote(),
 cooperation_sync_procurement_settlement_identity(),
 incentives_preserve_commission_lot(),
 incentives_preserve_confirmation(),
 incentives_register_confirmation_identity(),
 incentives_sync_commission_entry_identity(),
 ledger_monetary_lock(),
 ledger_neutral_money_json(value jsonb),
 notify_kvoucher_check(),
 notify_portal_replenishment_order(),
 payment_method_immutable(),
 payments_immutable_receipt_valuation(),
 payments_immutable_refund_binding(),
 payments_immutable_refund_closure(),
 portal_check_customer_renewals(operator uuid, customer uuid, commission boolean),
 portal_check_renewal_business(),
 portal_check_renewal_commission_allowed(),
 portal_check_renewal_commission_lot(),
 portal_check_renewal_commission_source(),
 portal_check_renewal_wallet(),
 portal_notify_finished_renewal(),
 portal_request_renewal_checks(subscriptions uuid[], field text, target uuid),
 portal_sync_renewal_work(),
 tokenhub_ensure_historical_month(fact_time timestamp with time zone, family text);
