-- Move funding facts onto the original journal lines. An identity's account_id
-- remains the original posting identity: two lines from one historical debit
-- can belong to the same ordinary wallet after this migration.
LOCK TABLE ledger_accounts,ledger_entries,ledger_holds,ledger_hold_allocations,
 ledger_grants,ledger_grant_sources,ledger_grant_events,ledger_grant_reversals IN SHARE ROW EXCLUSIVE MODE;

-- Independent pre-cutover baselines exist only inside this transaction.
-- Never serialize a Key, ciphertext, request body or recipient into a report.
CREATE TEMP VIEW unchanged_at_cutover AS
 SELECT 'organization_operators' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM organization_operators r
 UNION ALL
 SELECT 'organization_brands' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM organization_brands r
 UNION ALL
 SELECT 'organization_service_ownerships' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM organization_service_ownerships r
 UNION ALL
 SELECT 'organization_referral_edges' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM organization_referral_edges r
 UNION ALL
 SELECT 'organization_staff_memberships' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM organization_staff_memberships r
 UNION ALL
 SELECT 'branding_domains' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM branding_domains r
 UNION ALL
 SELECT 'branding_theme_configs' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM branding_theme_configs r
 UNION ALL
 SELECT 'organization_google_configs' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM organization_google_configs r
 UNION ALL
 SELECT 'mail_settings' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM mail_settings r
 UNION ALL
 SELECT 'portal_partner_keys' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM portal_partner_keys r
 UNION ALL
 SELECT 'usage_keys' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM usage_keys r
 UNION ALL
 SELECT 'usage_key_budget_totals' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM usage_key_budget_totals r
 UNION ALL
 SELECT 'incentives_qualification_accounts' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM incentives_qualification_accounts r
 UNION ALL
 SELECT 'tokenhub_public_models' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM tokenhub_public_models r
 UNION ALL
 SELECT 'tokenhub_model_pools' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM tokenhub_model_pools r
 UNION ALL
 SELECT 'tokenhub_model_pool_listings' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM tokenhub_model_pool_listings r
 UNION ALL
 SELECT 'tokenhub_model_pool_authorizations' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM tokenhub_model_pool_authorizations r
 UNION ALL
 SELECT 'tokenhub_provider_credentials' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM tokenhub_provider_credentials r
 UNION ALL
 SELECT 'tokenhub_supplier_models' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM tokenhub_supplier_models r
 UNION ALL
 SELECT 'tokenhub_upstreams' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM tokenhub_upstreams r
 UNION ALL
 SELECT 'tokenhub_route_policies' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM tokenhub_route_policies r
 UNION ALL
 SELECT 'tokenhub_model_price_versions' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM tokenhub_model_price_versions r
 UNION ALL
 SELECT 'atg_supplies' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM atg_supplies r
 UNION ALL
 SELECT 'atg_payouts' AS source,sha256(convert_to(to_jsonb(r)::text,'UTF8')) AS fingerprint FROM atg_payouts r
 UNION ALL
 SELECT 'usage_requests',sha256(convert_to(row(r.key_id,r.customer_id,r.brand_id,r.operator_id,r.ownership_version,
    count(*),sum(r.charged_atg),sum(r.corrected_charged_atg),sum(r.merchant_shortfall),
    bit_xor(hashtextextended(row(r.id,r.accepted_at,r.status,r.model_id,r.operation,r.source,r.charged_atg,
      r.corrected_charged_atg,r.price_snapshot)::text,0)))::text,'UTF8'))
 FROM usage_requests r GROUP BY r.key_id,r.customer_id,r.brand_id,r.operator_id,r.ownership_version;
CREATE TEMP TABLE protected_before ON COMMIT DROP AS TABLE unchanged_at_cutover;

-- Compute the expected customer, operator and currency balances directly from
-- the old subledger, independently of the account mapping used to post them.
CREATE TEMP TABLE expected_accounts ON COMMIT DROP AS
WITH cut AS (
 SELECT a.operator_id,a.owner_id,a.purpose,a.unit,a.balance,a.held,
 CASE WHEN g.expires_at<=transaction_timestamp() THEN g.total-g.expired-g.consumed-g.cancelled ELSE 0 END expired
 FROM ledger_accounts a LEFT JOIN ledger_grants g ON g.account_id=a.id
), expected AS (
 SELECT operator_id,owner_id,
  CASE WHEN purpose LIKE 'customer:atg:%' AND unit='ATG' AND purpose<>'customer:atg:external'
    THEN 'customer:atg:ordinary' ELSE purpose END AS purpose,
  unit,balance-expired balance,held FROM cut
 UNION ALL
 SELECT operator_id,operator_id,'control:expired','ATG',expired,0 FROM cut WHERE expired>0
)
SELECT operator_id,owner_id,purpose,unit,sum(balance) balance,sum(held) held,sum(balance-held) available
FROM expected GROUP BY operator_id,owner_id,purpose,unit;

CREATE TEMP TABLE credit_map ON COMMIT DROP AS
SELECT a.id AS old_id,a.operator_id,a.owner_id,a.balance,a.held,a.created_at,
 g.id AS source_id, CASE WHEN g.expires_at<=transaction_timestamp() THEN a.balance ELSE 0 END AS write_off,
 first_value(a.id) OVER (PARTITION BY a.operator_id,a.owner_id ORDER BY a.created_at,a.id) AS new_id
FROM ledger_accounts a LEFT JOIN ledger_grants g ON g.account_id=a.id
WHERE a.purpose LIKE 'customer:atg:%' AND a.purpose NOT IN ('customer:atg:external','customer:atg:ordinary') AND a.unit='ATG';
CREATE UNIQUE INDEX ON credit_map(old_id);
CREATE INDEX ON credit_map(new_id);

DO $$
BEGIN
 IF EXISTS(SELECT FROM credit_map WHERE source_id IS NULL AND (balance<>0 OR held<>0))
 OR EXISTS(SELECT FROM ledger_grants g LEFT JOIN credit_map c ON c.old_id=g.account_id
  WHERE c.old_id IS NULL OR c.owner_id<>g.customer_id OR c.operator_id<>g.operator_id
    OR c.balance<>g.total-g.expired-g.cancelled-g.consumed
    OR g.effective_at>transaction_timestamp() AND c.balance>0
    OR c.write_off>0 AND c.held>0
    OR (SELECT sum(s.quantity) FROM ledger_grant_sources s WHERE s.grant_id=g.id) IS DISTINCT FROM g.total
    OR 1<>(SELECT count(*) FROM ledger_journals j JOIN ledger_entries e ON e.journal_id=j.id
        JOIN ledger_accounts a ON a.id=e.account_id
        WHERE j.kind='grant' AND j.source_id=g.id::text AND j.operator_id=g.original_operator_id
        AND a.owner_id=g.customer_id AND e.amount=g.total))
 OR EXISTS(SELECT FROM ledger_grant_events v WHERE v.journal_id IS NULL OR NOT EXISTS(
   SELECT FROM ledger_entries e JOIN ledger_accounts a ON a.id=e.account_id WHERE e.journal_id=v.journal_id
    AND a.purpose='customer:atg:'||v.grant_id::text AND e.amount=-v.amount)) THEN
   RAISE EXCEPTION 'Unmatched credit source, balance or adjustment. Resolve before consolidation.';
 END IF;
 IF EXISTS(SELECT FROM credit_map c WHERE c.balance<>(SELECT coalesce(sum(e.amount),0) FROM ledger_entries e WHERE e.account_id=c.old_id)
   OR c.held<>(SELECT coalesce(sum(p.amount),0) FROM ledger_hold_allocations p JOIN ledger_holds h ON h.id=p.hold_id
   WHERE p.account_id=c.old_id AND h.status='active')) THEN
   RAISE EXCEPTION 'Customer ledger does not reconcile before consolidation';
 END IF;
END $$;

-- Retain each immutable ID, amount, original ownership, source and event.
-- The displayed running balance is now for the consolidated wallet.
CREATE TEMP TABLE credit_lines ON COMMIT DROP AS
SELECT e.id,e.created_at,c.old_id,c.new_id,
 sum(e.amount) OVER (PARTITION BY c.new_id ORDER BY e.created_at,e.id) AS after_total,
 jsonb_strip_nulls(jsonb_build_object(
   'original_account_id',c.old_id,'original_balance_after',e.balance_after::text,
   'source_id',COALESCE(g.id,v.grant_id),'order_id',nullif(g.order_id,''),
   'kind',CASE WHEN g.id IS NOT NULL THEN src.kind ELSE v.kind END,
   'effective_at',g.effective_at,'expires_at',g.expires_at,
   'paid',g.paid_money::text,'consumed',g.consumed::text,'expired',g.expired::text,'cancelled',g.cancelled::text,
   'consumed_paid',g.consumed_paid_money::text,'expired_paid',g.expired_paid_money::text,'cancelled_paid',g.cancelled_paid_money::text,
   'sources',coalesce(src.detail,v.sources),
   'event_id',v.id,'event_key',v.business_key,'event_paid',v.paid_money::text,'event_at',v.created_at,
   'reversed_event_id',r.original_event_id,'reversal_id',r.id)) AS facts
FROM credit_map c
JOIN ledger_entries e ON e.account_id=c.old_id
JOIN ledger_journals j ON j.id=e.journal_id
JOIN ledger_accounts a ON a.id=c.old_id
LEFT JOIN ledger_grants g ON j.kind='grant' AND g.id::text=j.source_id AND g.customer_id=c.owner_id
LEFT JOIN LATERAL (SELECT CASE WHEN count(*)=1 THEN max(kind) ELSE 'mixed' END kind,
 jsonb_agg(jsonb_build_object('kind',kind,'amount',quantity::text,'consumed',consumed::text,
    'cancelled',cancelled::text,'expired',expired::text) ORDER BY kind) detail
 FROM ledger_grant_sources WHERE grant_id=g.id) src ON g.id IS NOT NULL
LEFT JOIN ledger_grant_events v ON v.journal_id=e.journal_id AND a.purpose='customer:atg:'||v.grant_id::text
LEFT JOIN ledger_grant_reversals r ON r.reversal_event_id=v.id;
CREATE UNIQUE INDEX ON credit_lines(id,created_at);
ALTER TABLE ledger_entries DISABLE TRIGGER ledger_entries_immutable;
UPDATE ledger_entries e SET account_id=l.new_id,balance_after=l.after_total,legacy_credit=l.facts
 FROM credit_lines l WHERE (e.id,e.created_at)=(l.id,l.created_at);
ALTER TABLE ledger_entries ENABLE TRIGGER ledger_entries_immutable;

CREATE TEMP TABLE credit_reserved ON COMMIT DROP AS
SELECT h.hold_id,h.hold_created_at,m.new_id,sum(h.amount) AS amount FROM ledger_hold_allocations h
 JOIN credit_map m ON h.account_id=m.old_id GROUP BY h.hold_id,h.hold_created_at,m.new_id;
DELETE FROM ledger_hold_allocations h USING credit_map m WHERE h.account_id=m.old_id;
INSERT INTO ledger_hold_allocations(hold_id,hold_created_at,account_id,amount)
 SELECT hold_id,hold_created_at,new_id,amount FROM credit_reserved;

UPDATE ledger_accounts a SET purpose='customer:atg:ordinary',balance=m.balance,held=m.held,version=a.version+1
 FROM (SELECT new_id,sum(balance) balance,sum(held) held FROM credit_map GROUP BY new_id) m WHERE a.id=m.new_id;

-- A grant already past its deadline may not have had its expiry worker run.
-- Write off the exact remaining amount once instead of reviving it at cutover.
DO $$
DECLARE item record; control_id uuid; journal uuid; stamp timestamptz; after_wallet numeric; after_control numeric;
BEGIN
 FOR item IN SELECT new_id,operator_id,sum(write_off) amount FROM credit_map WHERE write_off>0 GROUP BY new_id,operator_id LOOP
  stamp:=clock_timestamp();
  journal:=gen_random_uuid();
  INSERT INTO ledger_accounts(id,operator_id,owner_id,purpose,unit,allow_negative)
   VALUES(gen_random_uuid(),item.operator_id,item.operator_id,'control:expired','ATG',true) ON CONFLICT DO NOTHING;
  UPDATE ledger_accounts SET balance=balance+item.amount,version=version+1
    WHERE operator_id=item.operator_id AND owner_id=item.operator_id AND unit='ATG' AND purpose='control:expired'
    RETURNING id,balance INTO STRICT control_id,after_control;
  UPDATE ledger_accounts SET balance=balance-item.amount,version=version+1 WHERE id=item.new_id RETURNING balance INTO STRICT after_wallet;
  INSERT INTO ledger_journals(id,operator_id,business_key,kind,source_id,fingerprint,actor_id,reason,created_at)
   VALUES(journal,item.operator_id,'cutover:expired:'||item.new_id,'expiry',item.new_id,item.new_id,'system:migration','Expired before wallet consolidation',stamp);
  INSERT INTO ledger_entries(id,journal_id,account_id,unit,amount,balance_after,created_at)
   VALUES(gen_random_uuid(),journal,item.new_id,'ATG',-item.amount,after_wallet,stamp),
   (gen_random_uuid(),journal,control_id,'ATG',item.amount,after_control,stamp);
 END LOOP;
 IF (SELECT count(*) FROM ledger_grants)<>(SELECT count(*) FROM credit_lines WHERE facts ? 'effective_at')
 OR (SELECT count(*) FROM ledger_grant_events)<>(SELECT count(*) FROM credit_lines WHERE facts ? 'event_id')
 OR EXISTS(SELECT FROM (SELECT new_id,sum(balance-write_off) balance,sum(held) held FROM credit_map GROUP BY new_id) c
  JOIN ledger_accounts a ON a.id=c.new_id WHERE c.balance<>a.balance OR c.held<>a.held
  OR a.balance<>(SELECT coalesce(sum(amount),0) FROM ledger_entries WHERE account_id=a.id)
  OR a.held<>(SELECT coalesce(sum(p.amount),0) FROM ledger_hold_allocations p JOIN ledger_holds h ON p.hold_id=h.id
   WHERE p.account_id=a.id AND h.status='active')) THEN
  RAISE EXCEPTION 'Credit history or ordinary wallet reconciliation failed';
 END IF;
END $$;
ALTER TABLE commerce_deliveries DROP CONSTRAINT commerce_deliveries_grant_id_fkey;
ALTER TABLE commerce_manual_gifts DROP CONSTRAINT commerce_manual_gifts_grant_id_fkey;
DROP TABLE ledger_grant_reversals,ledger_grant_events,ledger_grant_sources,ledger_grants;
DELETE FROM ledger_accounts a USING credit_map m WHERE a.id=m.old_id AND m.old_id<>m.new_id;
