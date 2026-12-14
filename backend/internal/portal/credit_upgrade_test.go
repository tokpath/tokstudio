package portal

import (
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
)

func TestCustomerWalletUpgradePreservesFacts(t *testing.T) {
	gdb := dbtest.New(t)
	if err := db.Apply(gdb, migrationsBefore(t, nil)); err != nil {
		t.Fatal(err)
	}
	// A historical debit covered two batches. Remaining amounts are 90 + 80
	// and a third 100 has already expired but its worker has not run.
	if err := gdb.Exec(`DO $$
 DECLARE op uuid:=gen_random_uuid(); beneficiary uuid:=gen_random_uuid(); ctrl uuid:=gen_random_uuid();
   h uuid:=gen_random_uuid(); prior uuid:=gen_random_uuid(); take uuid:=gen_random_uuid(); source uuid; a uuid; j uuid; used int; reserved int;
   issued timestamptz:=now()-interval '3 days';
 BEGIN
 INSERT INTO ledger_accounts(id,operator_id,owner_id,purpose,unit,allow_negative,balance)
 VALUES(ctrl,op,op,'control:issue','ATG',true,-270);
 INSERT INTO ledger_holds(id,operator_id,business_key,fingerprint,purpose,status,expires_at) VALUES(h,op,'reserve','reserved','model','active',now()+interval '1 hour');
 INSERT INTO ledger_journals(id,operator_id,business_key,kind,source_id,fingerprint,actor_id,reason,created_at)
 VALUES(take,op,'usage','usage','request','usage','meter','test',now()-interval '2 days');
 INSERT INTO ledger_holds(id,operator_id,business_key,fingerprint,purpose,status,expires_at,resolution_key,journal_id,resolved_at)
 VALUES(prior,op,'old-reserve','spent','model','captured',now(),'usage',take,now());
 INSERT INTO ledger_credit_results(hold_id,fingerprint,result)
 VALUES(prior,'legacy','{"requested":"30","debited":"30","shortfall":"0"}');
 FOR i IN 1..3 LOOP
 a:=gen_random_uuid(); source:=gen_random_uuid(); j:=gen_random_uuid();
 used:=case when i<3 then i*10 else 0 end; reserved:=case when i<3 then i else 0 end;
 INSERT INTO ledger_accounts(id,operator_id,owner_id,purpose,unit,balance,held,created_at)
 VALUES(a,op,beneficiary,'customer:atg:'||source,'ATG',100-used,reserved,issued);
 INSERT INTO ledger_grants(id,operator_id,customer_id,account_id,order_id,business_key,fingerprint,paid_money,total,consumed,effective_at,expires_at,original_operator_id)
 VALUES(source,op,beneficiary,a,'order-'||i,'issued-'||i,'issue',0,100,used,issued,case when i=3 then now()-interval '1 day' end,op);
 INSERT INTO ledger_grant_sources(grant_id,kind,quantity,consumed) VALUES(source,'manual_gift',100,used);
 INSERT INTO ledger_journals(id,operator_id,business_key,kind,source_id,fingerprint,actor_id,reason,created_at)
 VALUES(j,op,'grant-'||i,'grant',source::text,'issue','manager','test',issued);
 INSERT INTO ledger_entries(id,journal_id,account_id,unit,amount,balance_after,created_at) VALUES
 (gen_random_uuid(),j,a,'ATG',100,100,issued),(gen_random_uuid(),j,ctrl,'ATG',-100,-100*i,issued);
 IF i<3 THEN
 INSERT INTO ledger_entries(id,journal_id,account_id,unit,amount,balance_after,created_at)
 VALUES(gen_random_uuid(),take,a,'ATG',-used,100-used,now()-interval '2 days');
 INSERT INTO ledger_grant_events(id,grant_id,business_key,kind,amount,paid_money,sources,journal_id,created_at)
 VALUES(gen_random_uuid(),source,'usage','usage',used,0,'[]',take,now()-interval '2 days');
 INSERT INTO ledger_hold_allocations(hold_id,account_id,amount,hold_created_at) VALUES(h,a,reserved,now()),(prior,a,used,now());
 END IF;
 END LOOP;
 INSERT INTO ledger_entries(id,journal_id,account_id,unit,amount,balance_after,created_at)
 VALUES(gen_random_uuid(),take,ctrl,'ATG',30,-270,now()-interval '2 days');
 END $$;`).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Exec("UPDATE ledger_accounts SET balance=balance+1 WHERE held=1").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Apply(gdb, AllMigrations()); err == nil {
		t.Fatal("broken ledger migrated")
	}
	var n int64
	if err := gdb.Table("ledger_grants").Count(&n).Error; err != nil || n != 3 {
		t.Fatal(n, err)
	}
	if err := gdb.Exec("UPDATE ledger_accounts SET balance=balance-1 WHERE held=1").Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.Apply(gdb, AllMigrations()); err != nil {
			t.Fatal(err)
		}
		var accounts []ledger.Account
		if err := gdb.Where("purpose LIKE 'customer:atg:%'").Find(&accounts).Error; err != nil || len(accounts) != 1 {
			t.Fatal(accounts, err)
		}
		a := accounts[0]
		if a.Balance.String() != "170" || a.Held.String() != "3" || a.Purpose != ledger.OrdinaryATGAccountPurpose {
			t.Fatal(a)
		}
		if err := ledger.New(gdb).Reconcile(t.Context(), nil, a.ID); err != nil {
			t.Fatal(err)
		}
		var ok bool
		if err := gdb.Raw(`SELECT to_regclass('ledger_grants') IS NULL
 AND (SELECT count(*) FROM ledger_entries WHERE legacy_credit->>'kind'='manual_gift')=3
 AND (SELECT sum(amount) FROM ledger_entries WHERE legacy_credit->>'kind'='usage')=-30
 AND (SELECT count(*) FROM ledger_hold_allocations WHERE amount=3)=1
 AND (SELECT count(*) FROM ledger_journals WHERE kind='expiry')=1`).Row().Scan(&ok); err != nil || !ok {
			t.Fatal("incorrect historical postings", err)
		}
		var past ledger.Hold
		if err := gdb.Where("business_key='old-reserve'").Take(&past).Error; err != nil {
			t.Fatal(err)
		}
		got, err := ledger.New(gdb).SettleCredits(t.Context(), nil, a.OperatorID, a.OwnerID, past.ID, "usage", ledger.FromInt64(30), time.Now())
		if err != nil || got.Debited.String() != "30" || got.JournalID == nil || *got.JournalID != *past.JournalID {
			t.Fatal("cannot replay multi-source debit after cutover", got, err)
		}
		t.Logf("ordinary=%s held=%s available=167, historical charges=30, expired=100", a.Balance, a.Held)
	}
	var live ledger.Hold
	var account ledger.Account
	if err := gdb.Where("business_key='reserve'").Take(&live).Error; err != nil {
		t.Fatal(err)
	}
	if err := gdb.Where("purpose=?", ledger.OrdinaryATGAccountPurpose).Take(&account).Error; err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := ledger.New(gdb).SettleCredits(t.Context(), nil, account.OperatorID, account.OwnerID, live.ID, "finish", ledger.FromInt64(4), time.Now())
		if err != nil || got.Debited.String() != "4" {
			t.Fatal("cannot capture old reservation", got, err)
		}
	}
	if err := gdb.Take(&account, "id=?", account.ID).Error; err != nil || account.Balance.String() != "166" || !account.Held.IsZero() {
		t.Fatal(account, err)
	}
	t.Log("replayed historical debit of 30, settled held 3 for 4 twice, ordinary=166 held=0")
}
