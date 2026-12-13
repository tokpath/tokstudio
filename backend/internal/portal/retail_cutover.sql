-- Run once, in the same transaction as ledger transfer and opening stock.
DO $$
DECLARE
 platform uuid; official uuid; owner_id uuid;
 retail uuid; storefront uuid;
BEGIN
 SELECT operator_id,brand_id,owner_staff_id INTO STRICT platform,official,owner_id FROM portal_installation WHERE id='platform';
 SELECT operator_id,brand_id INTO STRICT retail,storefront FROM atg_cutover WHERE id='retail';

 UPDATE organization_operators SET lifecycle='active' WHERE id=retail;
 INSERT INTO organization_staff_memberships(id,operator_id,staff_id,role)
 VALUES(gen_random_uuid(),retail,owner_id,'owner');
 UPDATE organization_operator_statuses s SET registration=p.registration, new_purchase=p.new_purchase,
   activity=p.activity, model_usage=p.model_usage, updated_at=now()
 FROM organization_operator_statuses p WHERE s.operator_id=retail AND p.operator_id=platform;
 UPDATE organization_operator_statuses SET registration=false,new_purchase=false,activity=false,renewal=false,updated_at=now()
 WHERE operator_id=platform;
 UPDATE organization_operator_statuses SET renewal=false WHERE renewal;
 INSERT INTO incentives_policies(id,operator_id,version,threshold_atg,direct_rate,indirect_rate,
   invitee_atg,inviter_atg,kol_cross_activity_limit,effective_at)
 SELECT gen_random_uuid(),retail,version,threshold_atg,direct_rate,indirect_rate,invitee_atg,inviter_atg,kol_cross_activity_limit,effective_at
 FROM incentives_policies WHERE operator_id=platform AND version>0;

 INSERT INTO tokenhub_model_pool_authorizations(seller_id,buyer_id,pool_id,enabled,version)
 SELECT platform::text,retail::text,pool_id,true,1 FROM tokenhub_model_pool_listings WHERE operator_id=platform::text AND enabled;
 INSERT INTO tokenhub_model_pool_listings(operator_id,pool_id,enabled,version)
 SELECT retail::text,pool_id,true,1 FROM tokenhub_model_pool_listings WHERE operator_id=platform::text AND enabled;
 INSERT INTO branding_theme_configs(id,brand_id,scope_type,scope_id,values_json,version,updated_by,updated_at)
 SELECT gen_random_uuid(),storefront,'brand',storefront,values_json,1,owner_id,now() FROM branding_theme_configs
 WHERE scope_type='brand' AND scope_id=official;
 UPDATE organization_google_configs SET brand_id=storefront WHERE brand_id=official;

 -- End old service assignments; keep all previous operator/brand pairs.
 UPDATE organization_service_ownerships SET ended_at=now() WHERE operator_id=platform AND ended_at IS NULL;
 ALTER TABLE organization_customer_identities DISABLE TRIGGER organization_identity_history;
 SET CONSTRAINTS organization_customer_identities_customer_id_brand_id_fkey DEFERRED;
 UPDATE organization_customers SET brand_id=storefront WHERE id IN (SELECT customer_id FROM retail_customers);
 UPDATE organization_customer_identities SET brand_id=storefront WHERE customer_id IN (SELECT customer_id FROM retail_customers);
 SET CONSTRAINTS organization_customer_identities_customer_id_brand_id_fkey IMMEDIATE;
 ALTER TABLE organization_customer_identities ENABLE TRIGGER organization_identity_history;
 INSERT INTO organization_service_ownerships(id,customer_id,brand_id,operator_id,version,effective_at,evidence_reference)
 SELECT gen_random_uuid(),customer_id,storefront,retail,version+1,now(),'atg_retail_cutover' FROM retail_customers;
 UPDATE organization_invite_codes SET brand_id=storefront WHERE customer_id IN (SELECT customer_id FROM retail_customers);
 ALTER TABLE organization_referral_edges DISABLE TRIGGER organization_referral_immutable;
 UPDATE organization_referral_edges SET brand_id=storefront,registration_operator_id=retail
 WHERE invitee_id IN (SELECT customer_id FROM retail_customers);
 ALTER TABLE organization_referral_edges ENABLE TRIGGER organization_referral_immutable;
 UPDATE usage_keys SET brand_id=storefront WHERE customer_id IN (SELECT customer_id FROM retail_customers);
 UPDATE incentives_qualification_accounts SET operator_id=retail WHERE operator_id=platform AND customer_id IN (SELECT customer_id FROM retail_customers);
 UPDATE ledger_grants SET expires_at=NULL WHERE expires_at>now() AND total>consumed+expired+cancelled;

 ALTER TABLE ledger_monetary_settings DISABLE TRIGGER ledger_monetary_locked;
 UPDATE ledger_monetary_settings SET currency='USD',atg_per_unit=100,effective_at=least(effective_at,now()),
   configured_by='atg_cutover', confirmed_at=now(),version=version+1 WHERE id='platform';
 ALTER TABLE ledger_monetary_settings ENABLE TRIGGER ledger_monetary_locked;
END $$;
