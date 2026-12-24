package portal

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

func TestPostgresOperationsJobRecovery(t *testing.T) {
	f, p := setupOperations(t)
	base := time.Now().UTC().Add(-time.Hour)
	failed := f.taskFixture(t, "portal-maintenance", "retention", "retention:target:1", "dead", true, base, `{"private":"canary"}`)
	f.taskScheduleFixture(t, "target", failed, `{}`)
	another := f.taskFixture(t, "portal-incentive-notifications", "incentive_notification", "unrelated", "dead", true, base.Add(-time.Minute), `{}`)
	f.opsSQL(t, "UPDATE durable_jobs SET max_attempts=100 WHERE id=?", another.ID)
	page := p.ok(t, "job.list", gin.H{"limit": 1})
	opsFind(t, page, "job_id", failed.ID)
	opsFind(t, p.ok(t, "job.list", gin.H{"limit": 1, "cursor": page["next_cursor"]}), "job_id", another.ID)
	p.call(t, "job.redrive", gin.H{"job_id": another.ID}, 409)
	arg := gin.H{"job_id": failed.ID}
	detail := p.ok(t, "job.get", arg)
	if bytes.Contains(opJSON(detail), []byte("canary")) || detail["job"].(map[string]any)["can_redrive"] != true {
		t.Fatal("exception projection")
	}
	k := uuid.NewString()
	for range 2 {
		p.call(t, "job.redrive", arg, 200, k)
	}
	p.call(t, "job.redrive", arg, 409)
	var n int64
	opsCheck(t, f.a.DB.Table("durable_jobs").Where("id=? AND business_key=? AND max_attempts=15 AND status='pending'", failed.ID, failed.BusinessKey).Count(&n).Error)
	if n != 1 {
		t.Fatal("new task or multiple recoveries")
	}
	f.opsSQL(t, "UPDATE durable_jobs SET status='completed',completed_at=now() WHERE id=?", failed.ID)
	p.call(t, "job.get", arg, 404)
}

func TestPostgresOperationsChargeCorrectionAndLedger(t *testing.T) {
	f, p := setupOperations(t)
	op := createPartnerChannel(t, f)
	c := f.issueOps(t, op)
	foreign := f.issueOps(t, createPartnerChannel(t, f))
	ctx := t.Context()
	partner := managerKeyForPartnerTest(t, f, op)
	p.ok(t, "supply.register", opsFunds(op, "200", "fund"))
	for _, view := range []string{"orders", "incoming", "events", "commissions", "payouts", "receipts"} {
		if got := c.ok(t, "history.list", gin.H{"view": view}); len(got["items"].([]any)) != 0 {
			t.Fatal(view)
		}
	}
	f.opsSQL(t, "INSERT INTO history_events (kind,source_key,operator_id,created_at,currency,amount) VALUES ('withdrawal','shared',?,now()-interval '1 day','CNY',1),('commission','shared',?,now()-interval '1 day','USD',2)", op, op)
	first := c.ok(t, "history.list", gin.H{"view": "events", "limit": 1})
	next := c.ok(t, "history.list", gin.H{"view": "events", "limit": 1, "cursor": first["next_cursor"]})
	if len(next["items"].([]any)) != 1 || next["next_cursor"] != nil {
		t.Fatal(first, next)
	}
	for _, fund := range []struct{ name, ordinary, external, returnedOrdinary, returnedExternal, status string }{
		{"ordinary", "8", "0", "1", "0", "completed"}, {"external", "0", "8", "0", "1", "failed"}, {"mixed", "4", "4", "0.5", "0.5", "completed"},
	} {
		customer := partnerTestCall(t, f, partner, "customer.create", uuid.NewString(), gin.H{"external_user_id": fund.name}, 200)["customer"].(map[string]any)["customer_id"].(string)
		if fund.external != "0" {
			partnerTestCall(t, f, partner, "wallet.credit", "", gin.H{"customer_id": customer, "transaction_id": uuid.NewString(), "amount_atg": fund.external}, 200)
		}
		if fund.ordinary != "0" {
			c.ok(t, "gift.issue", gin.H{"customer_id": customer, "kind": "compensation", "quantity": fund.ordinary, "reason": "test"})
		}
		key, e := f.a.Usage.CreateKey(ctx, customer, uuid.NewString(), usage.KeyInput{Name: "Example", Period: ledger.Month, Timezone: "UTC"})
		opsCheck(t, e)
		id := uuid.NewString()
		var at time.Time
		opsCheck(t, f.a.DB.Raw("SELECT clock_timestamp()").Row().Scan(&at))
		amount := ledger.MustDecimal("10")
		opsCheck(t, f.a.DB.Transaction(func(tx *gorm.DB) error {
			charge, e := f.a.Ledger.SettleUnreservedCredits(ctx, tx, op, customer, "usage:"+id, amount, at)
			if e != nil {
				return e
			}
			if external := charge.ExternalDebited; external != nil {
				entry, e := f.a.Ledger.RecordExternalModelUsage(ctx, tx, op, customer, id, *charge.JournalID, *external, at)
				if e != nil {
					return e
				}
				charge.ExternalEntryID = &entry.EntryID
			}
			raw, e := json.Marshal(usage.Settlement{Customer: charge})
			if e != nil {
				return e
			}
			return tx.Create(&usage.Request{ID: id, CustomerID: customer, OperatorID: op, BrandID: f.a.Installation.BrandID, OwnershipVersion: 1, KeyID: key.Key.ID, Source: usage.SourceAPI, BusinessKey: uuid.NewString(), Fingerprint: "fake", ModelID: "one", Operation: modelruntime.Chat, Status: fund.status, AcceptedAt: at, CompletedAt: &at, UsageDeadline: at.Add(time.Minute), WindowStart: at, PriceSnapshot: json.RawMessage(`{}`), Candidates: json.RawMessage(`[]`), ActualATG: amount, ChargedATG: charge.Debited, MerchantShortfall: charge.Shortfall, Settlement: raw}).Error
		}))
		budget := func(want string) {
			t.Helper()
			b, e := f.a.Usage.KeyBudget(ctx, nil, key.Key, at)
			opsCheck(t, e)
			if b.SpentATG.String() != want || b.HeldATG.Sign() != 0 {
				t.Fatal(b)
			}
		}
		budget("10")
		selector := gin.H{"request_id": id}
		args := gin.H{"request_id": id, "amount_atg": "3", "evidence": "verified statement"}
		p.call(t, "request.correctCharge", args, 403)
		foreign.call(t, "request.get", selector, 404)
		foreign.call(t, "request.correctCharge", args, 404)
		view := c.ok(t, "request.get", selector)["request"].(map[string]any)
		if _, ok := view["unmeasured"].([]any); !ok {
			t.Fatal("expected an array for omitted components")
		}
		if view["charged_atg"] != "8" || view["merchant_shortfall"] != "2" || view["estimate_atg"] != nil {
			t.Fatal(view)
		}
		lookup := gin.H{"customer_id": customer, "model_id": "one"}
		if fund.status == "failed" {
			lookup["status"] = "billed_failure"
		}
		opsFind(t, p.ok(t, "request.list", lookup), "id", id)
		opsFind(t, c.ok(t, "customer.get", gin.H{"customer_id": customer, "section": "requests"}), "id", id)
		noticeCount := func() int64 {
			var count int64
			opsCheck(t, f.a.DB.Table("operations_notifications").Where("operator_id=?", op).Count(&count).Error)
			return count
		}
		before := noticeCount()
		args["dry_run"] = true
		c.ok(t, "request.correctCharge", args)
		budget("10")
		delete(args, "dry_run")
		command := uuid.NewString()
		for range 2 {
			v := c.call(t, "request.correctCharge", args, 200, command)
			if v["returned_atg"] != "1" || v["net_charged_atg"] != "7" || v["merchant_shortfall"] != "0" {
				t.Fatal(v)
			}
		}
		budget("7")
		args["amount_atg"] = "8"
		c.call(t, "request.correctCharge", args, 409)
		journal := c.ok(t, "ledger.journals", gin.H{"source_id": id, "owner_id": customer})
		wantRows := 2 // original settlement and its reversal
		if fund.name == "mixed" {
			wantRows++ // return the two sources separately
		}
		var corrections int64
		opsCheck(t, f.a.DB.Model(&usage.ChargeCorrection{}).Where("request_id=?", id).Count(&corrections).Error)
		if n := len(journal["items"].([]any)); n != wantRows || corrections != 1 || noticeCount() != before {
			t.Fatalf("%s: got %d journals and %d corrections, notification delta %d", fund.name, n, corrections, noticeCount()-before)
		}
		t.Logf("%s: one correction, %d journals, returned 1, net 7, held 0, no new notifications", fund.name, wantRows)
		accounts := c.ok(t, "ledger.accounts", gin.H{"owner_id": customer})
		if fund.ordinary != "0" && opsFind(t, accounts, "purpose", ledger.OrdinaryATGAccountPurpose)["available"] != fund.returnedOrdinary {
			t.Fatal(accounts)
		}
		if fund.external != "0" && opsFind(t, accounts, "purpose", ledger.ExternalATGAccountPurpose)["available"] != fund.returnedExternal {
			t.Fatal(accounts)
		}
		for _, section := range []string{"orders", "assets", "promotion", "payouts"} {
			c.ok(t, "customer.get", gin.H{"customer_id": customer, "section": section})
		}
	}
	c.stock(t, "176", "0")
	c.checkCSV(t, "requests", "ledger", "financial")
}
