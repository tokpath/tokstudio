-- Facts with different lifecycles share a read-only timeline. Identity,
-- parties, amount, unit, timestamp and linkage are always normal columns.
-- Details are a whitelist of event-specific evidence, never a row dump.
CREATE TABLE history_events(
 kind text NOT NULL,source_key text NOT NULL,operator_id uuid NOT NULL,
 customer_id uuid,order_id uuid,receipt_id uuid,parent_ref text,
 status text,amount numeric,currency text,quantity numeric,
 occurred_at timestamptz,created_at timestamptz NOT NULL,
 reference text,staff_ref text,evidence_ref text,details jsonb NOT NULL DEFAULT '{}',
 PRIMARY KEY(kind,source_key)
);
CREATE INDEX history_events_party ON history_events(operator_id,created_at DESC,kind,source_key);
CREATE INDEX history_events_customer ON history_events(customer_id,created_at DESC) WHERE customer_id IS NOT NULL;
CREATE INDEX history_events_order ON history_events(order_id) WHERE order_id IS NOT NULL;
CREATE INDEX history_events_receipt ON history_events(receipt_id) WHERE receipt_id IS NOT NULL;
CREATE INDEX history_events_parent ON history_events(parent_ref) WHERE parent_ref IS NOT NULL;
CREATE INDEX history_events_flow ON history_events(operator_id,occurred_at) WHERE amount IS NOT NULL;

-- Original package and campaign terms belong on the accepted order. They
-- will not call live eligibility checks or create new commissions.
UPDATE history_orders o SET conditions=conditions||jsonb_strip_nulls(jsonb_build_object(
 'policy_id',s.policy_id,'direct_id',s.direct_customer_id,'indirect_id',s.indirect_customer_id,
 'direct_rate',s.direct_rate,'indirect_rate',s.indirect_rate,'concession_rate',s.concession_rate,
 'merchant_campaign_id',s.merchant_campaign_id,'kol_campaign_id',s.kol_campaign_id,
 'merchant_version_id',s.merchant_version_id,'kol_version_id',s.kol_version_id,
 'allocation_status',s.status,'discount',s.discount_money,'promoter',s.kol_customer_id))
 FROM incentives_order_snapshots s WHERE o.id=s.order_id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,parent_ref,created_at,amount,currency,quantity,status,details)
 SELECT 'campaign',v.id::text,c.original_operator_id,c.owner_customer_id,c.id,v.created_at,
 v.final_price_money,NULL,v.gift_atg,CASE WHEN v.enabled THEN 'enabled' ELSE 'disabled' END,
 jsonb_strip_nulls(jsonb_build_object('name',v.name,'kind',c.kind,'version',v.version,
 'starts_at',v.starts_at,'ends_at',v.ends_at,'eligibility',v.eligibility,'product',p.name,'product_id',v.package_id,
 'rate',v.concession_rate,'per_customer',v.per_customer_limit,'total',v.total_use_limit,'used',c.used_uses))
 FROM incentives_campaign_versions v JOIN incentives_campaigns c ON c.id=v.campaign_id
 LEFT JOIN commerce_packages p ON p.id=v.package_id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,parent_ref,status,amount,currency,occurred_at,created_at,reference,details)
 SELECT 'qualification_source',e.id,e.original_operator_id,e.customer_id,e.order_id,e.original_event_id,e.status,e.paid_money,
 o.currency,e.source_occurred_at,e.occurred_at,e.source_event_id,
 jsonb_build_object('kind',e.kind,'confirm_at',e.confirm_at,'policy_id',e.policy_id,'responsible_id',e.operator_id)
 FROM incentives_confirmation_events e LEFT JOIN history_orders o ON o.id=e.order_id;
-- The beneficiary and hop locate a particular share even if the order has
-- multiple consumption events or the original rate was rounded to zero.
CREATE TABLE history_commissions(
 event_id uuid NOT NULL,hop integer NOT NULL,entry_id uuid UNIQUE,
 operator_id uuid NOT NULL,customer_id uuid NOT NULL,order_id uuid NOT NULL,
 currency text,basis numeric,rate numeric,amount numeric,reversed numeric,offset_amount numeric,
 used_amount numeric,status text,confirmed_at timestamptz,created_at timestamptz NOT NULL,
 PRIMARY KEY(event_id,hop)
);
CREATE INDEX history_commissions_customer ON history_commissions(customer_id,created_at DESC);
CREATE INDEX history_commissions_operator ON history_commissions(operator_id,created_at DESC);
CREATE INDEX history_commissions_order ON history_commissions(order_id);
INSERT INTO history_commissions
 SELECT coalesce(e.event_id,b.event_id),coalesce(e.hop,b.hop),e.id,coalesce(e.original_operator_id,q.original_operator_id),
 coalesce(e.beneficiary_id,b.beneficiary_id),coalesce(e.order_id,b.order_id),o.currency,b.base_money,
 coalesce(c.rate,CASE WHEN coalesce(e.hop,b.hop)=1 THEN s.direct_rate ELSE s.indirect_rate END),
 e.amount_money,e.reversed_money,e.offset_money,l.consumed_money,e.status,e.confirm_at,coalesce(e.created_at,b.occurred_at)
 FROM incentives_commission_entries e FULL JOIN incentives_commission_bases b
 ON b.event_id=e.event_id AND b.hop=e.hop AND b.beneficiary_id=e.beneficiary_id AND b.order_id=e.order_id
 LEFT JOIN incentives_confirmation_events q ON q.id=coalesce(e.event_id,b.event_id)
 LEFT JOIN history_orders o ON o.id=coalesce(e.order_id,b.order_id)
 LEFT JOIN incentives_order_snapshots s ON s.order_id=o.id
 LEFT JOIN incentives_commission_carries c ON c.order_id=coalesce(e.order_id,b.order_id)
 AND c.beneficiary_id=coalesce(e.beneficiary_id,b.beneficiary_id) AND c.hop=coalesce(e.hop,b.hop)
 LEFT JOIN incentives_commission_funding_lots l ON l.entry_id=e.id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,parent_ref,amount,currency,created_at,reference,evidence_ref)
 SELECT 'commission_correction',c.id,c.original_operator_id,e.customer_id,e.order_id,c.original_event_id,c.amount_money,
 e.currency,c.created_at,c.business_key,c.evidence FROM incentives_corrections c
 LEFT JOIN history_events e ON e.kind='qualification_source' AND e.source_key=c.original_event_id::text;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,created_at,amount,reference,details)
 SELECT 'commission_offset',id,original_operator_id,customer_id,created_at,amount_money,source_reference,
 jsonb_build_object('recovered',recovered_money) FROM incentives_offsets;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,parent_ref,status,amount,currency,created_at,reference,details)
 SELECT 'commission_use',a.id,c.operator_id,c.customer_id,a.entry_id,a.state,a.amount_money,c.currency,a.created_at,
 f.reference,jsonb_build_object('kind',f.kind,'restored',a.restored_money,'command_id',a.command_id,'attempt',a.attempt)
 FROM incentives_commission_funding_allocations a JOIN incentives_commission_funding_commands f ON f.id=a.command_id
 JOIN history_commissions c ON c.entry_id=a.entry_id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,amount,currency,created_at,reference,details)
 SELECT 'commission_restore',r.id,r.operator_id,r.customer_id,r.order_id,r.amount_money,o.currency,r.created_at,
 r.reference,jsonb_build_object('allocations',r.allocations) FROM incentives_commission_funding_restorations r LEFT JOIN history_orders o ON o.id=r.order_id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,status,amount,currency,occurred_at,created_at,reference,staff_ref,evidence_ref,details)
 SELECT 'withdrawal',id,original_operator_id,customer_id,status,
 CASE WHEN paid_original_amount>0 THEN paid_original_amount WHEN payout_amount>0 THEN payout_amount ELSE net_money END,
 coalesce(nullif(paid_currency,''),nullif(payout_currency,'')),paid_at,created_at,payment_reference,payment_actor_id,payment_evidence,
 jsonb_strip_nulls(jsonb_build_object('requested',amount_money,'fee',fee_money,'net',net_money,
 'method',method_name,'approved_by',approved_by,'policy_id',policy_id,'payment_id',payment_intent_id,'responsible_id',operator_id,
 'requested_currency',payout_currency,'requested_amount',payout_amount,'paid_currency',paid_currency,'paid_amount',paid_original_amount))
 FROM incentives_withdrawals;

-- Changes and holds remain explainable without keeping allocation engines.
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,parent_ref,status,amount,currency,created_at,reference)
 SELECT 'commission_hold',d.entry_id::text||'/'||d.reference,d.operator_id,c.customer_id,c.order_id,d.entry_id,d.state,
 d.amount_money,c.currency,d.created_at,d.reference FROM incentives_commission_dispute_holds d JOIN history_commissions c ON c.entry_id=d.entry_id
 UNION ALL SELECT 'commission_block',d.entry_id::text||'/'||d.reference,c.operator_id,c.customer_id,c.order_id,d.entry_id,
 d.active::text,d.blocked_money,c.currency,d.created_at,d.reference FROM incentives_commission_entry_flags d JOIN history_commissions c ON c.entry_id=d.entry_id;
INSERT INTO history_events(kind,source_key,operator_id,customer_id,order_id,parent_ref,status,created_at,reference,evidence_ref,details)
 SELECT 'contribution_dispute',d.event_id::text||'/'||d.reference,e.operator_id,e.customer_id,e.order_id,d.event_id::text,d.active::text,
 d.created_at,d.reference,d.evidence,jsonb_build_object('updated_at',d.updated_at) FROM incentives_event_dispute_holders d JOIN history_events e ON e.kind='qualification_source' AND e.source_key=d.event_id::text
 UNION ALL SELECT 'source_block',d.event_id::text||'/'||d.reference,d.operator_id,e.customer_id,e.order_id,d.event_id::text,d.active::text,
 d.created_at,d.reference,d.evidence,jsonb_build_object('blocked',d.numerator_money,'base',d.denominator_money)
 FROM incentives_commission_source_flags d JOIN history_events e ON e.kind='qualification_source' AND e.source_key=d.event_id::text
 UNION ALL SELECT 'order_block',d.order_id::text||'/'||d.reference,d.operator_id,o.customer_id,d.order_id,NULL,d.active::text,
 d.created_at,d.reference,d.evidence,jsonb_build_object('blocked',d.numerator_money,'base',d.denominator_money,'future',d.future_events)
 FROM incentives_commission_order_flags d JOIN history_orders o ON o.id=d.order_id;

DO $$
BEGIN
 IF (SELECT count(*) FROM history_commissions WHERE entry_id IS NOT NULL)<>(SELECT count(*) FROM incentives_commission_entries)
 OR (SELECT count(*) FROM history_commissions WHERE basis IS NOT NULL)<>(SELECT count(*) FROM incentives_commission_bases)
 OR (SELECT count(*) FROM history_events WHERE kind='qualification_source')<>(SELECT count(*) FROM incentives_confirmation_events)
 OR (SELECT count(*) FROM history_events WHERE kind='withdrawal')<>(SELECT count(*) FROM incentives_withdrawals)
 OR EXISTS (SELECT FROM history_commissions h JOIN incentives_commission_entries e ON h.entry_id=e.id
  WHERE (h.customer_id,h.operator_id,h.amount,h.reversed,h.status) IS DISTINCT FROM
   (e.beneficiary_id,e.original_operator_id,e.amount_money,e.reversed_money,e.status))
 OR EXISTS (SELECT FROM incentives_order_snapshots s LEFT JOIN history_orders o ON o.id=s.order_id WHERE o.id IS NULL)
 THEN RAISE EXCEPTION 'Historical commission or qualification source mismatch'; END IF;
END $$;
