package portal

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
)

// Exercise retired facts that can legitimately be absent on a live site.
// Keep field names in this fixture tied to the last deployed schema.
func TestSaleHistoryUpgradeAndReadScopes(t *testing.T) {
	gdb := dbtest.New(t)
	if err := db.Apply(gdb, migrationsBefore(t, nil)); err != nil {
		t.Fatal(err)
	}
	old, err := Bootstrap(t.Context(), upgradeTestConfig(), gdb)
	if err != nil {
		t.Fatal(err)
	}
	op, brand := old.OperatorID, old.BrandID
	customer, other, receipt, first, second := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	source, orderQuote, product := uuid.NewString(), uuid.NewString(), uuid.NewString()
	exec := func(sql string, args ...any) { t.Helper(); mustPartitionExec(t, gdb, sql, args...) }
	exec(`INSERT INTO organization_customers(id,brand_id,display_name,registered_at,new_customer_recorded_at)
 VALUES (?,?,'Buyer A',now(),now()),(?,?,'Buyer B',now(),now())`, customer, brand, other, brand)
	exec(`INSERT INTO operations_preferences(operator_id,recipient_id,marketing,usage_email,language,updated_at)
 VALUES(?,?,true,false,'ru',now())`, op, customer)
	exec(`WITH n AS (INSERT INTO operations_notifications(id,operator_id,recipient_id,business_key,category,severity,title,body,reference,fingerprint,created_at)
 VALUES(gen_random_uuid(),?,?,'old-letter','mandatory','info','receipt','received','order','fixture',now()) RETURNING id)
 INSERT INTO operations_deliveries(notification_id,message_ciphertext,state,attempts,next_attempt_at,accepted_at)
 SELECT id,'do-not-copy','accepted',2,now(),now() FROM n`, op, customer)
	exec(`INSERT INTO incentives_policies(id,operator_id,version,threshold_money,threshold_atg,direct_rate,indirect_rate,invitee_atg,inviter_atg,confirmation_seconds,reward_validity_seconds,effective_at)
 VALUES(gen_random_uuid(),?,1,80,8000,0,0,0,0,2592000,2592000,now())`, op)
	exec(`INSERT INTO incentives_qualification_accounts(operator_id,customer_id,paid_atg,confirmed_money,pending_offset_money)
 VALUES(?,?,4100,41,3)`, op, customer)
	exec(`INSERT INTO model_actual_costs(id,provider_id,starts_at,ends_at,amount,currency,subscription_kind,statement_reference,account_coverage)
 VALUES('historical-line','historical-provider',now()-interval '7 days',now(),2.5,'JPY','codex','reference-1','billing-period')`)
	exec(`INSERT INTO commerce_packages(id,operator_id,name,created_at)VALUES (?,?,'Old month',now())`, product, op)
	exec(`INSERT INTO commerce_package_quotes(id,package_id,operator_id,version,price_money,paid_atg,gift_atg,period,timezone,terms_reference,created_at)
 VALUES (?,?,?,1,25,2500,50,'month','UTC','terms-1',now())`, orderQuote, product, op)
	exec(`INSERT INTO commerce_receipts(id,operator_id,provider,provider_receipt_id,fingerprint,gross_money,net_money,fee_money,original_fee_amount,original_net_amount,fee_status,currency,original_amount,recipient_reference,payer_reference,valuation_evidence,verification_evidence,verified_by,paid_at,observed_at,created_at)
 VALUES(?,?,'wire','bank-ref','receipt',50,49,1,1,49,'confirmed','USD','50','private recipient','private payer','valuation','proof-1','clerk',now()-interval '1 minute',now(),now())`, receipt, op)
	for i, id := range []string{first, second} {
		buyer := []string{customer, other}[i]
		exec(`INSERT INTO commerce_orders(id,operator_id,brand_id,customer_id,ownership_version,business_key,fingerprint,kind,quote_id,due_money,paid_atg,package_gift_atg,merchant_gift_atg,kol_gift_atg,internal_money,commission_money,internal_status,coverage_status,status,period,timezone,expires_at,created_at,monetary_snapshot)
  VALUES(?,?,?,?,1,?,?,'package',?,25,2500,50,0,0,0,0,'none','none','pending','month','UTC',now()+interval '10 minutes',now()-interval '5 minutes','{"currency":"USD","atg_per_unit":"100"}')`, id, op, brand, buyer, id, id, orderQuote)
		exec(`INSERT INTO commerce_receipt_allocations(id,operator_id,business_key,receipt_id,order_id,amount_money,timing_proof,created_at)
  VALUES(gen_random_uuid(),?,?,?,?,25,'actual_provider_time',now())`, op, id, receipt, id)
		exec("UPDATE commerce_orders SET status='completed',completed_at=now() WHERE id=?", id)
	}
	leg, caseID := uuid.NewString(), uuid.NewString()
	exec(`INSERT INTO remediation_cases(id,operator_id,customer_id,business_key,fingerprint,kind,order_id,amount_money,state,reason,evidence,requested_by,created_at,completed_at)
 VALUES(?,?,?,'case','case','package_exception',?,2,'completed','overcharge','private proof','staff',now(),now())`, caseID, op, customer, first)
	exec(`INSERT INTO remediation_refund_legs(id,case_id,operator_id,receipt_id,amount_money,state,execution_reference,completed_at,created_at,source_operator_id,settled_money)
 VALUES(?,?,?,?,2,'completed','original-refund',now(),now(),?,2)`, leg, caseID, op, receipt, op)
	exec(`INSERT INTO remediation_payment_observations(id,leg_id,business_key,fingerprint,actual_money,currency,amount,fee_status,fee_money,evidence,occurred_at,created_at)
 VALUES(gen_random_uuid(),?,'proof','observation',2,'USD','2','confirmed',0.05,'refund-document',now(),now())`, leg)
	exec(`INSERT INTO incentives_confirmation_events(id,source_event_id,operator_id,customer_id,order_id,kind,paid_money,policy_id,occurred_at,source_occurred_at,confirm_at,status,fingerprint)
 VALUES (?,gen_random_uuid(),?,?,?,'usage',25,(SELECT id FROM incentives_policies WHERE operator_id=? AND version=0),now(),now(),now(),'confirmed','contribution')`, source, op, customer, first, op)
	exec(`INSERT INTO incentives_commission_entries(id,event_id,operator_id,order_id,beneficiary_id,hop,amount_money,status,confirm_at,created_at)
 VALUES(gen_random_uuid(),?,?,?,?,1,3,'available',now(),now())`, source, op, first, other)
	exec("INSERT INTO incentives_commission_bases(event_id,order_id,beneficiary_id,hop,base_money,occurred_at) SELECT id,?,?,1,25,occurred_at FROM incentives_confirmation_events WHERE id=?", first, other, source)
	method, hold := uuid.NewString(), uuid.NewString()
	exec("INSERT INTO payment_method_versions(id,method_id,operator_id,version,name) VALUES(?,'wire',?,1,'Bank')", method, op)
	exec(`INSERT INTO ledger_holds(id,operator_id,business_key,purpose,status,fingerprint,expires_at,resolved_at) VALUES(?,?,'paid-commission','withdrawal','captured','paid',now(),now())`, hold, op)
	exec(`INSERT INTO incentives_withdrawals(id,operator_id,customer_id,business_key,fingerprint,policy_id,amount_money,fee_money,net_money,fee_remainder,recipient_reference,hold_id,status,paid_at,created_at,paid_currency,paid_original_amount,payment_reference,payment_evidence)
 VALUES(?,?,?,'payout','payout',?,3,0.5,2.5,'0','private recipient',?,'paid',now(),now(),'CNY',18,'bank-2','payout-document')`, uuid.NewString(), op, other, method, hold)
	// Channel refund links, an old invoice source, and an obsolete stock
	// commitment must survive without starting a new payment or allocation.
	invoice := uuid.NewString()
	exec(`INSERT INTO operations_invoices(id,operator_id,customer_id,business_key,fingerprint,amount_money,state,details_ciphertext,created_at)
 VALUES(?,?,?,'invoice','invoice',25,'issued','private-invoice',now())`, invoice, op, customer)
	exec("INSERT INTO operations_invoice_sources VALUES (?,?,25)", invoice, receipt)
	exec("INSERT INTO operations_invoice_orders(invoice_id,order_id,amount_money) VALUES (?,?,25)", invoice, first)
	exec(`INSERT INTO commerce_events(id,operator_id,aggregate_id,kind,payload,created_at,published_at)
 VALUES(gen_random_uuid(),?,?,'receipt.manual_fee_confirmed','{"evidence":"audit-trail","before":{"bank":"do-not-copy"}}',now(),now())`, op, receipt)
	exec(`INSERT INTO cooperation_sales_commitments(id,operator_id,order_id,atg,status,catalog_version,created_at,updated_at)
 VALUES(gen_random_uuid(),?,?,2550,'fulfilled',1,now(),now())`, op, first)
	exec(`INSERT INTO payments_merchants(id,operator_id,driver,definition,credentials_ciphertext,enabled,version)
 VALUES ('merchant',?,'kvoucher','{}','do-not-copy',false,1)`, op)
	exec(`INSERT INTO payments_refund_intents(merchant_id,refund_id,operator_id,order_id,fingerprint,state,refund_ciphertext,created_at,updated_at,business_refund_id)
 VALUES('merchant','attempt',?,?,'old','paid','do-not-copy',now(),now(),'refund')`, op, first)
	exec(`INSERT INTO payments_verified_facts(id,merchant_id,operator_id,order_id,kind,fingerprint,fact,valuation,state,observed_at)
 VALUES('proof','merchant',?,?,'refund','f','{}','{}','applied',now())`, op, first)
	exec("INSERT INTO payments_refund_execution_closures VALUES(?,'merchant','attempt','refund','refund-close',now())", op)
	exec("INSERT INTO payments_refund_fact_bindings VALUES('proof',?,'merchant','refund',now())", op)
	for range 2 {
		if err = db.Apply(gdb, AllMigrations()); err != nil {
			t.Fatal(err)
		}
	}
	var preserved bool
	if err := gdb.Raw(`SELECT
  EXISTS(SELECT FROM history_events WHERE kind='policy_terms' AND amount=80 AND quantity=8000 AND details->>'confirmation_seconds'='2592000')
  AND EXISTS(SELECT FROM history_events WHERE kind='notification_preference' AND details @> '{"language":"ru","marketing":true,"usage_email":false}'::jsonb)
 AND EXISTS(SELECT FROM operations_notifications WHERE business_key='old-letter' AND mail_state='accepted' AND mail_attempts=2 AND mail_accepted_at IS NOT NULL)
 AND to_regclass('operations_deliveries') IS NULL AND to_regclass('operations_preferences') IS NULL
 AND EXISTS(SELECT FROM history_events WHERE kind='qualification_balance' AND amount=41 AND quantity=4100 AND (details->>'pending_offset')::numeric=3)
  AND EXISTS(SELECT FROM history_events WHERE kind='provider_statement' AND reference='reference-1' AND details->>'coverage'='billing-period')
  AND EXISTS(SELECT FROM incentives_qualification_accounts WHERE paid_atg=4100)
  AND EXISTS(SELECT FROM incentives_policies WHERE threshold_atg=8000)
  AND EXISTS(SELECT FROM model_actual_costs WHERE amount=2.5 AND currency='JPY')
  AND NOT EXISTS(SELECT FROM information_schema.columns WHERE table_schema=current_schema()
      AND column_name IN ('threshold_money','pending_offset_money','confirmed_money','renewal','reward_validity_seconds',
        'confirmation_seconds','cash_money','paid_money','account_coverage','statement_reference','subscription_kind'))`).Row().Scan(&preserved); err != nil || !preserved {
		t.Fatal("lost evidence or retained retired columns", err)
	}
	a := &Application{DB: gdb}
	get := func(view, filter, seller, buyer string, finance bool, expected int) string {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest("GET", "/history?record="+filter, nil)
		a.historyPage(c, view, seller, buyer, finance)
		raw := w.Body.String()
		if w.Code != expected || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("%s %d %s", view, w.Code, raw)
		}
		return raw
	}
	check := func(raw string, need ...string) {
		t.Helper()
		for _, part := range need {
			if !strings.Contains(raw, part) {
				t.Fatalf("missing %q in %s", part, raw)
			}
		}
	}
	public := get("orders", first, "", customer, false, 200)
	check(public, "Old month", "terms-1", "allocation", "refund_leg", "refund_payment", `"amount":"25"`, `"quantity":"2550"`, `"currency":"USD"`)
	for _, secret := range []string{other, second, "bank-ref", "proof-1", "private", "refund-close", "channel_refund_link", "refund-document", `"amount":"50"`} {
		if strings.Contains(public, secret) {
			t.Fatalf("leaked to buyer: %s", public)
		}
	}
	get("orders", second, "", customer, false, 404)
	get("orders", first, uuid.NewString(), "", true, 404)
	get("orders", first, op, "", false, 200)
	check(get("orders", first, op, "", true, 200), "channel_refund_closure", "channel_refund_link", "refund-close", "stock_commitment", "bank-ref", "proof-1", "refund-document", `"amount":"50"`, `"fee":"1"`)
	check(get("commissions", "", "", other, false, 200), `"basis":"25"`, `"amount":"3"`, `"currency":"USD"`, source)
	check(get("payouts", "", "", other, false, 200), `"currency":"CNY"`, `"amount":"18"`)
	check(get("payouts", "", op, "", true, 200), "payout-document")
	check(get("events", first, op, "", true, 200), leg, "refund_payment")
	check(get("events", receipt, op, "", true, 200), "sale_audit", "invoice_source", invoice, "audit-trail")
	var copied bool
	if err := gdb.Raw("SELECT EXISTS(SELECT FROM history_events h WHERE to_jsonb(h)::text LIKE '%do-not-copy%')").Scan(&copied).Error; err != nil || copied {
		t.Fatal("sensitive payload persisted", err)
	}
	check(get("receipts", receipt, op, "", true, 200), "bank-ref", "confirmed")
	t.Log("USD 50 with 1 fee shared by two USD 25 orders, USD 2 refund, USD 3 commission paid as CNY 18; scopes isolated")
}
