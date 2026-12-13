package usage

import (
	"errors"
	"io/fs"
	"sync"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/paymentmethods"
	"gorm.io/gorm"
)

func correctionFixture(t *testing.T, withExternal ...bool) (fixture, *incentives.Service, Request) {
	t.Helper()
	f := setupWithMonetaryRatio(t, "0.01", nil, "0.00625")
	_, methods := paymentmethods.Migrations()
	files, _ := fs.ReadDir(methods, ".")
	for _, file := range files {
		b, _ := fs.ReadFile(methods, file.Name())
		if err := f.db.Exec(string(b)).Error; err != nil {
			t.Fatal(err)
		}
	}
	_, migrations := incentives.Migrations()
	entries, e := fs.ReadDir(migrations, ".")
	if e != nil {
		t.Fatal(e)
	}
	for _, entry := range entries {
		body, e := fs.ReadFile(migrations, entry.Name())
		if e != nil {
			t.Fatal(e)
		}
		if e = f.db.Exec(string(body)).Error; e != nil {
			t.Fatal(e)
		}
	}
	// Exhaust the fixture's opening grant before connecting the real observer:
	// the tested consumption must originate solely from an actual paid order.
	if e = f.db.Transaction(func(tx *gorm.DB) error {
		var at time.Time
		if e := tx.Raw("SELECT clock_timestamp()").Scan(&at).Error; e != nil {
			return e
		}
		h, e := f.l.ReserveCredits(f.ctx, tx, ledger.CreditReservation{OperatorID: f.operator, CustomerID: f.customer, BusinessKey: "drain-fixture", Estimate: d("0.01"), At: at, ExpiresAt: at.Add(time.Hour)})
		if e != nil {
			return e
		}
		_, e = f.l.SettleCredits(f.ctx, tx, f.operator, f.customer, h.ID, "drain-fixture", d("0.01"), at)
		return e
	}); e != nil {
		t.Fatal("opening grant", e)
	}
	for _, feature := range []organization.BusinessFeature{organization.NewPurchase, organization.Activity} {
		st, e := f.org.GetBusinessStatus(f.ctx, nil, f.operator)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = f.org.SetBusinessStatus(f.ctx, nil, organization.SetBusinessStatusInput{ActorStaffID: f.owner, OperatorID: f.operator, Feature: feature, Enabled: true, ExpectedVersion: st.Version, EvidenceReference: "correction fixture"}, ready{}); e != nil {
			t.Fatal(e)
		}
	}
	inc := incentives.New(f.db)
	if _, e = inc.SetPolicy(f.ctx, nil, f.owner, f.operator, incentives.PolicyInput{ThresholdATG: d("50"), KOLCrossActivityLimit: 1}); e != nil {
		t.Fatal(e)
	}
	if err := f.db.Transaction(func(tx *gorm.DB) error {
		var at time.Time
		if err := tx.Raw("SELECT clock_timestamp()").Scan(&at).Error; err != nil {
			return err
		}
		if _, err := f.l.IssueGrant(f.ctx, tx, ledger.GrantInput{OperatorID: f.operator, CustomerID: f.customer, OrderID: "paid-order", BusinessKey: "correction-grant", ActorID: f.owner, Reason: "paid", PaidMoney: d("80"), EffectiveAt: at, Sources: []ledger.GrantSource{{Kind: "paid", Amount: d("0.7")}}}); err != nil {
			return err
		}
		return inc.RecordPurchase(f.ctx, tx, f.operator, f.customer, d("80"), at)
	}); err != nil {
		t.Fatal(err)
	}
	expectedCharged := d("0.7")
	if len(withExternal) > 0 && withExternal[0] {
		expectedCharged = d("0.8")
		if e := f.db.Transaction(func(tx *gorm.DB) error {
			if _, err := f.l.MoveStock(f.ctx, tx, f.operator, f.owner, "seed", "supply_in", f.customer, "", d("1")); err != nil {
				return err
			}
			// Use the same database clock as partner credit and settlement.
			at, err := f.s.businessTime(tx)
			if err != nil {
				return err
			}
			_, err = f.l.ChangeExternalWallet(f.ctx, tx, ledger.ExternalWalletChange{
				OperatorID: f.operator, CustomerID: f.customer, ActorID: f.owner, TransactionID: "external-for-correction",
				Fingerprint: "external-for-correction", Delta: d("0.1"), At: at,
			})
			return err
		}); e != nil {
			t.Fatal(e)
		}
	}
	req, _, e := f.s.Admit(f.ctx, f.key.Key, "actual-usage", request(t, false))
	if e != nil {
		t.Fatal("admission", e)
	}
	req, e = f.s.Settle(f.ctx, nil, req.ID, measured("400", "400"))
	if e != nil {
		t.Fatal("settlement", e)
	}
	if req.ActualATG.Cmp(d("0.8")) != 0 || req.ChargedATG.Cmp(expectedCharged) != 0 {
		t.Fatalf("unexpected charge %+v", req)
	}
	return f, inc, req
}

func TestPostgresChargeCorrectionConservesActualFundingAndOriginalKeyBudget(t *testing.T) {
	f, inc, req := correctionFixture(t)
	q, _, e := inc.PromotionStatus(f.ctx, nil, f.operator, f.customer, time.Now())
	if e != nil || q.PaidATG.Cmp(d("80")) != 0 || q.AcquiredAt == nil {
		t.Fatalf("qualification before correction=%+v %v", q, e)
	}
	reset, e := f.s.ResetKey(f.ctx, f.customer, f.key.Key.ID, "rotate-before-correction", 1)
	if e != nil {
		t.Fatal(e)
	}
	input := ChargeCorrectionInput{OperatorID: f.operator, RequestID: req.ID, BusinessKey: "shortfall-only", ActorID: f.owner, Evidence: "verified retail mischarge", AmountATG: d("0.05")}
	first, e := f.s.CorrectCustomerCharge(f.ctx, nil, input)
	if e != nil || !first.ReturnedATG.IsZero() || !first.PaidMoney.IsZero() {
		t.Fatalf("merchant shortfall refunded customer=%+v %v", first, e)
	}
	input.BusinessKey, input.AmountATG = "partial-return", d("0.15")
	partial, e := f.s.CorrectCustomerCharge(f.ctx, nil, input)
	if e != nil || partial.ReturnedATG.Cmp(d("0.1")) != 0 {
		t.Fatalf("actual customer return=%+v %v", partial, e)
	}
	again, e := f.s.CorrectCustomerCharge(f.ctx, nil, input)
	if e != nil || again.ID != partial.ID {
		t.Fatalf("duplicate correction=%+v %v", again, e)
	}
	input.AmountATG = d("0.14")
	if _, e = f.s.CorrectCustomerCharge(f.ctx, nil, input); !errors.Is(e, ErrConflict) {
		t.Fatalf("changed duplicate accepted: %v", e)
	}
	input.BusinessKey, input.AmountATG = "final-return", d("0.6")
	last, e := f.s.CorrectCustomerCharge(f.ctx, nil, input)
	if e != nil || last.ReturnedATG.Cmp(d("0.6")) != 0 || partial.PaidMoney.Add(last.PaidMoney).Cmp(d("80")) != 0 {
		t.Fatalf("paid discount attribution lost=%+v / %+v %v", partial, last, e)
	}
	q, _, e = inc.PromotionStatus(f.ctx, nil, f.operator, f.customer, time.Now())
	if e != nil || q.PaidATG.String() != "80" || q.AcquiredAt == nil {
		t.Fatalf("usage correction changed the purchase=%+v %v", q, e)
	}
	b, e := f.s.KeyBudget(f.ctx, nil, reset.Key, time.Now())
	if e != nil || !b.SpentATG.IsZero() {
		t.Fatalf("rotated key original usage budget=%+v %v", b, e)
	}
	grants, e := f.l.CustomerGrants(f.ctx, nil, f.operator, f.customer)
	if e != nil {
		t.Fatal(e)
	}
	var available ledger.Decimal
	for _, g := range grants {
		a, e := f.l.AccountInTransaction(f.ctx, nil, g.AccountID)
		if e != nil {
			t.Fatal(e)
		}
		available = available.Add(a.Available())
	}
	if available.Cmp(d("0.7")) != 0 {
		t.Fatalf("customer rights minted/lost=%s", available)
	}
}

func TestPostgresConcurrentChargeCorrectionsCannotOverReturn(t *testing.T) {
	f, _, req := correctionFixture(t)
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for _, key := range []string{"correction-a", "correction-b"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			_, e := f.s.CorrectCustomerCharge(f.ctx, nil, ChargeCorrectionInput{OperatorID: f.operator, RequestID: req.ID, BusinessKey: key, ActorID: f.owner, Evidence: "independent concurrent correction", AmountATG: d("0.6")})
			errs <- e
		}(key)
	}
	wg.Wait()
	close(errs)
	ok, conflict := 0, 0
	for e := range errs {
		if e == nil {
			ok++
		} else if errors.Is(e, ErrConflict) {
			conflict++
		} else {
			t.Fatal(e)
		}
	}
	if ok != 1 || conflict != 1 {
		t.Fatalf("concurrent results successes=%d conflicts=%d", ok, conflict)
	}
	var final Request
	if e := f.db.First(&final, "id=?", req.ID).Error; e != nil {
		t.Fatal(e)
	}
	if final.CorrectedATG.Cmp(d("0.6")) != 0 || final.CorrectedChargedATG.Cmp(d("0.5")) != 0 {
		t.Fatalf("concurrent over-return=%+v", final)
	}
}

func TestPostgresMixedUsageCorrectionReturnsExternalAllocationOnce(t *testing.T) {
	f, _, req := correctionFixture(t, true)
	from, to := req.AcceptedAt.Add(-time.Minute), time.Now().Add(time.Minute)
	rows, err := f.l.ListExternalWalletEntries(f.ctx, f.operator, f.customer, from, to, time.Time{}, "", 10)
	if err != nil || len(rows) != 2 || rows[0].Type != "model_usage" || rows[0].AmountATG.String() != "-0.1" || rows[0].ModelRequestID == nil || *rows[0].ModelRequestID != req.ID {
		t.Fatalf("model settlement wallet projection: %+v, %v", rows, err)
	}
	in := ChargeCorrectionInput{
		OperatorID: f.operator, RequestID: req.ID, BusinessKey: "mixed-overcharge", ActorID: f.owner,
		Evidence: "verified half of the original charge", AmountATG: d("0.4"),
	}
	correction, err := f.s.CorrectCustomerCharge(f.ctx, nil, in)
	if err != nil || correction.ReturnedATG.String() != "0.4" || correction.PaidMoney.String() != "40" {
		t.Fatalf("mixed charge reversal: %+v, %v", correction, err)
	}
	if replay, err := f.s.CorrectCustomerCharge(f.ctx, nil, in); err != nil || replay.ID != correction.ID {
		t.Fatalf("correction replay: %+v, %v", replay, err)
	}
	rows, err = f.l.ListExternalWalletEntries(f.ctx, f.operator, f.customer, from, to, time.Time{}, "", 10)
	if err != nil || len(rows) != 3 || rows[0].Type != "correction" || rows[0].AmountATG.String() != "0.05" || rows[0].After.AvailableATG.String() != "0.05" || rows[0].ModelRequestID == nil || *rows[0].ModelRequestID != req.ID {
		t.Fatalf("wallet correction was duplicated or refunded the wrong source: %+v, %v", rows, err)
	}
}
