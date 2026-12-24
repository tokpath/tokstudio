package atg

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/paymentmethods"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
	"gorm.io/gorm"
)

var amt = ledger.MustDecimal
var tiers = []Tier{{amt("10000"), amt("0.9")}, {amt("50000"), amt("0.8")}}

func TestMarginalPricingBothDirections(t *testing.T) {
	cases := []struct{ q, amount, paid string }{
		{"10000", "100", "10000"}, {"50000", "460", "46000"}, {"80000", "700", "70000"},
	}
	for _, tc := range cases {
		for _, byCash := range []bool{false, true} {
			var qty, cash Amount
			if byCash {
				cash = amt(tc.amount)
			} else {
				qty = amt(tc.q)
			}
			p, err := calculate(tiers, Conversion{Currency: "USD", Rate: amt("1")}, qty, cash, ledger.Zero())
			if err != nil || p.PaidATG.String() != tc.paid || p.Quantity.String() != tc.q || p.Amount.String() != tc.amount {
				t.Fatal(tc, p, err)
			}
		}
	}
	p, err := calculate(tiers, Conversion{Currency: "CNY", Rate: amt("7.2")}, amt("80000"), ledger.Zero(), amt("0.01"))
	if err != nil || p.PaidATG.String() != "69300" || p.Amount.String() != "4989.6" {
		t.Fatal(p, err)
	}
	p, err = calculate(nil, Conversion{Currency: "JPY", Rate: amt("150")}, amt("101"), ledger.Zero(), ledger.Zero())
	if err != nil || p.Amount.String() != "152" || p.PaidATG.String() != "101" {
		t.Fatal(p, err)
	}
	if validateTiers([]Tier{{amt("1"), amt("0")}}) || validateTiers([]Tier{{amt("5"), amt("0.9")}, {amt("4"), amt("0.8")}}) {
		t.Fatal("invalid tiers accepted")
	}
}

type fixedRates struct {
	value        string
	referenceDay time.Time
}

func (r *fixedRates) LatestRate(_ context.Context, currency string) (payments.MarketRate, error) {
	if r.value == "" {
		return payments.MarketRate{}, ErrRate
	}
	now := time.Now().UTC()
	if !r.referenceDay.IsZero() {
		return payments.MarketRate{Source: payments.ReferenceSource, Currency: currency, Rate: amt(r.value), QuotedAt: r.referenceDay, FetchedAt: now}, nil
	}
	return payments.MarketRate{Source: "test", Currency: currency, Rate: amt(r.value), QuotedAt: now, FetchedAt: now}, nil
}

type fixture struct {
	*Service
	owner, platform, op, brand string
	rates                      *fixedRates
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func setup(t *testing.T) fixture {
	t.Helper()
	db := dbtest.New(t)
	apply := func(_ string, files fs.FS) {
		entries, err := fs.ReadDir(files, ".")
		check(t, err)
		for _, e := range entries {
			raw, err := fs.ReadFile(files, e.Name())
			check(t, err)
			if err = db.Exec(string(raw)).Error; err != nil {
				t.Fatal(e.Name(), err)
			}
		}
	}
	apply(organization.Migrations())
	apply(ledger.Migrations())
	apply(commerce.Migrations())
	apply(paymentmethods.Migrations())
	apply(incentives.Migrations())
	apply(operations.Migrations())
	apply(Migrations())
	ctx := t.Context()
	f := fixture{Service: &Service{DB: db, Ledger: ledger.New(db), Organization: organization.New(db), Incentives: incentives.New(db), Secret: "test-secret-atg"}, owner: uuid.NewString(), rates: &fixedRates{value: "7.2"}}
	f.Rates = f.rates
	f.Incentives.SetRegistrationCoverage(f.Service)
	p, err := f.Organization.BootstrapPlatform(ctx, nil, organization.BootstrapInput{OwnerStaffID: f.owner, BrandName: "Platform", OperatorName: "Platform"})
	check(t, err)
	f.platform = p.Operator.ID
	o, err := f.Organization.CreateOperator(ctx, nil, organization.CreateOperatorInput{ActorStaffID: f.owner, ParentOperatorID: f.platform, Kind: organization.OEM, Name: "Retail", BrandName: "Retail"})
	check(t, err)
	f.op, f.brand = o.Operator.ID, o.Brand.ID
	invitation, err := f.Organization.InviteFirstOwner(ctx, nil, f.owner, f.op, "owner@example.test")
	check(t, err)
	_, err = f.Organization.AcceptStaffInvitation(ctx, nil, invitation.Token, organization.VerifiedStaff{ID: f.owner, Email: "owner@example.test", EmailVerified: true})
	check(t, err)
	check(t, db.Exec("UPDATE organization_operators SET lifecycle='active' WHERE id=?", f.op).Error)
	check(t, db.Exec("UPDATE organization_operator_statuses SET registration=true,activity=true,new_purchase=true WHERE operator_id=?", f.op).Error)
	_, err = f.SaveSettings(ctx, nil, f.op, f.owner, Settings{Tiers: tiers, Currencies: []string{"USD", "CNY", "JPY"}, Methods: []PaymentMethod{{Name: "Bank", Enabled: true, Instructions: "Transfer to test account", Currencies: []string{"USD", "CNY", "JPY"}}}})
	check(t, err)
	return f
}
func (f fixture) register(t *testing.T, email, invite string) organization.RegistrationResult {
	t.Helper()
	ctx := t.Context()
	intent, err := f.Organization.BeginRegistration(ctx, nil, organization.RegistrationIntentRequest{BrandID: f.brand, Email: email, InviteCode: invite, Password: "test-only-strong-password"})
	check(t, err)
	_, err = f.Incentives.PrepareRegistrationPromise(ctx, nil, intent.Intent)
	check(t, err)
	_, err = f.Organization.VerifyEmail(ctx, nil, intent.Intent.ID, intent.VerificationToken)
	check(t, err)
	r, err := f.Organization.CompleteRegistration(ctx, nil, organization.CompleteRegistrationInput{IntentID: intent.Intent.ID, VerificationToken: intent.VerificationToken}, f.Incentives)
	check(t, err)
	return r
}
func (f fixture) fund(t *testing.T, n string) Supply {
	t.Helper()
	in := SupplyInput{BuyerID: f.op, Amount: amt("8000"), Currency: "CNY", Quantity: amt(n), Reference: "bank-1"}
	r, err := f.Supply(t.Context(), nil, f.platform, f.owner, in)
	check(t, err)
	again, err := f.Supply(t.Context(), nil, f.platform, f.owner, in)
	check(t, err)
	if again.ID != r.ID {
		t.Fatal("duplicated incoming transfer")
	}
	return r
}
func (f fixture) stock(t *testing.T, balance, held string) {
	t.Helper()
	r, err := f.Stock(t.Context(), nil, f.op)
	check(t, err)
	if r.Balance.String() != balance || r.Held.String() != held {
		t.Fatal("stock", r, "expected", balance, held)
	}
}
func TestPurchaseAllocatesStockAndCommissionExactlyOnce(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	supply := f.fund(t, "100000")
	sponsor := f.register(t, "promoter@example.test", "")
	_, err := f.Incentives.GrantQualification(ctx, nil, f.owner, f.op, sponsor.Customer.ID, "seed promoter")
	check(t, err)
	_, err = f.Incentives.SetPolicy(ctx, nil, f.owner, f.op, incentives.PolicyInput{ThresholdATG: amt("70000"), DirectRate: amt("0.05")})
	check(t, err)
	customer := f.register(t, "paid@example.test", sponsor.InviteCode).Customer.ID
	preview, err := f.Preview(ctx, f.op, customer, QuoteInput{Quantity: amt("80000"), Currency: "CNY"})
	check(t, err)
	f.stock(t, "100000", "0")
	f.rates.value = "6"
	o, err := f.Accept(ctx, nil, f.op, customer, "buy", preview.Token)
	check(t, err)
	if o.Amount.String() != "5040" || o.PaidATG.String() != "70000" || o.CommissionATG.String() != "3500" {
		t.Fatal(o)
	}
	f.stock(t, "100000", "83500")
	if _, err = f.ReverseSupply(ctx, nil, f.platform, f.owner, supply.ID, "wrong"); !errors.Is(err, ErrStock) {
		t.Fatal(err)
	}
	if _, err = f.Accept(ctx, nil, f.op, customer, "another", preview.Token); !errors.Is(err, ErrPendingOrder) {
		t.Fatal(err)
	}
	// A different buyer still hits the actual stock boundary.
	extra, err := f.Preview(ctx, f.op, sponsor.Customer.ID, QuoteInput{Quantity: amt("80000"), Currency: "CNY"})
	check(t, err)
	if _, err = f.Accept(ctx, nil, f.op, sponsor.Customer.ID, "overstock", extra.Token); !errors.Is(err, ErrStock) {
		t.Fatal(err)
	}
	if _, err = f.Accept(ctx, nil, f.op, customer, "tamper", preview.Token+"a"); !errors.Is(err, ErrQuote) {
		t.Fatal(err)
	}
	for range 2 {
		receipt, err := f.Receive(ctx, nil, f.op, f.owner, Receipt{PaidAt: o.CreatedAt, OrderID: o.ID, Currency: "CNY", Amount: amt("5040"), Reference: "order-1"})
		check(t, err)
		if receipt.Order.Status != "completed" || receipt.Exception != nil {
			t.Fatal(receipt)
		}
	}
	f.stock(t, "16500", "0")
	q, _, err := f.Incentives.PromotionStatus(ctx, nil, f.op, customer, time.Now())
	check(t, err)
	if q.PaidATG.String() != "70000" || q.AcquiredAt == nil {
		t.Fatal(q)
	}
	wallet, err := f.Ledger.FindAccount(ctx, nil, f.op, customer, ledger.OrdinaryATGAccountPurpose)
	check(t, err)
	if wallet.Balance.String() != "80000" {
		t.Fatal(wallet)
	}
	balance, err := f.CommissionBalance(ctx, f.op, sponsor.Customer.ID)
	check(t, err)
	if balance.Available.String() != "3500" {
		t.Fatal(balance)
	}
	for range 2 {
		p, err := f.Redeem(ctx, nil, f.op, sponsor.Customer.ID, Redemption{BusinessKey: "transfer", Quantity: amt("500")})
		check(t, err)
		if p.Status != "converted" {
			t.Fatal(p)
		}
	}
	assets, err := f.Ledger.CustomerAssetSummary(ctx, nil, f.op, sponsor.Customer.ID, time.Time{})
	check(t, err)
	if !assets.ExternalRemainingATG.IsZero() || assets.OrdinaryRemainingATG.String() != "500" || assets.AvailableATG.String() != "500" {
		t.Fatal(assets)
	}
	f.rates.referenceDay = time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -2)
	cash, err := f.QuotePayout(ctx, f.op, sponsor.Customer.ID, "CNY", amt("3000"))
	check(t, err)
	if cash.Amount.String() != "180" {
		t.Fatal(cash)
	}
	f.rates.value = ""
	payout, err := f.Redeem(ctx, nil, f.op, sponsor.Customer.ID, Redemption{BusinessKey: "withdraw", Quantity: amt("3000"), Token: cash.Token, Destination: "masked test payout"})
	check(t, err)
	if payout.QuotedAt != nil || payout.FetchedAt == nil || !payout.RateDate.Equal(f.rates.referenceDay) || payout.RateSource != payments.ReferenceSource || payout.Amount.Cmp(cash.Amount) != 0 {
		t.Fatal("the reference day must survive without an invented quote time")
	}
	if _, err = f.Redeem(ctx, nil, f.op, sponsor.Customer.ID, Redemption{BusinessKey: "overspend", Quantity: amt("1")}); !errors.Is(err, ErrCommission) {
		t.Fatal(err)
	}
	actual, err := f.Destination(ctx, f.op, f.owner, payout.ID)
	check(t, err)
	if actual != "masked test payout" {
		t.Fatal("cannot read payment destination")
	}
	_, err = f.ResolvePayout(ctx, nil, f.op, f.owner, payout.ID, "paid", "wire-01")
	check(t, err)
	balance, err = f.CommissionBalance(ctx, f.op, sponsor.Customer.ID)
	check(t, err)
	if !balance.Balance.IsZero() || !balance.Held.IsZero() {
		t.Fatal(balance)
	}
	f.stock(t, "16500", "0")
}

func TestAbandonedOfferRestoresSlotAndLatePaymentIsAnException(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "10000")
	_, err := f.Incentives.SetPolicy(ctx, nil, f.owner, f.op, incentives.PolicyInput{DirectRate: amt("0.05"), InviteeATG: amt("10"), InviterATG: amt("3")})
	check(t, err)
	promoter := f.register(t, "promoter@example.test", "")
	_, err = f.Incentives.GrantQualification(ctx, nil, f.owner, f.op, promoter.Customer.ID, "promotion")
	check(t, err)
	user := f.register(t, "new@example.test", promoter.InviteCode).Customer.ID
	f.stock(t, "9980", "0")
	offer, err := f.SaveCampaign(ctx, nil, f.op, promoter.Customer.ID, Campaign{Name: "Test", Concession: amt("0.01"), StartsAt: time.Now().Add(-time.Hour), EndsAt: time.Now().Add(time.Hour), Enabled: true, PerCustomer: 1})
	check(t, err)
	preview, err := f.Preview(ctx, f.op, user, QuoteInput{Quantity: amt("1000"), Currency: "USD", CampaignID: offer.ID})
	check(t, err)
	order, err := f.Accept(ctx, nil, f.op, user, "one", preview.Token)
	check(t, err)
	f.stock(t, "9980", "1039.6")
	if _, err = f.Accept(ctx, nil, f.op, user, "two", preview.Token); !errors.Is(err, ErrCampaign) {
		t.Fatal(err)
	}
	var hold ledger.Hold
	check(t, f.DB.Take(&hold, "id=?", order.HoldID).Error)
	if order.ExpiresAt.Sub(order.CreatedAt) != 15*time.Minute || !hold.ExpiresAt.Equal(order.ExpiresAt) {
		t.Fatalf("payment and stock must expire together after 15 minutes: order %v–%v hold %v", order.CreatedAt, order.ExpiresAt, hold.ExpiresAt)
	}
	check(t, f.DB.Exec("UPDATE atg_orders SET expires_at=clock_timestamp()+interval '1 minute' WHERE id=?", order.ID).Error)
	early, err := f.Expire(ctx, 10)
	check(t, err)
	if early != 0 {
		t.Fatal("order released before payment deadline")
	}
	f.stock(t, "9980", "1039.6")
	check(t, f.DB.Exec("UPDATE atg_orders SET expires_at=clock_timestamp() WHERE id=?", order.ID).Error)
	n, err := f.Expire(ctx, 10)
	check(t, err)
	if n != 1 {
		t.Fatal(n)
	}
	f.stock(t, "9980", "0")
	late, err := f.Receive(ctx, nil, f.op, f.owner, Receipt{PaidAt: time.Now().UTC(), OrderID: order.ID, Reference: "late", Amount: order.Amount, Currency: order.Currency})
	check(t, err)
	if late.Exception == nil || late.Order.Status != "expired" {
		t.Fatal(late)
	}
	order, err = f.Accept(ctx, nil, f.op, user, "two", preview.Token)
	check(t, err)
	_, err = f.Receive(ctx, nil, f.op, f.owner, Receipt{PaidAt: order.CreatedAt, OrderID: order.ID, Reference: "ok", Amount: order.Amount, Currency: order.Currency})
	check(t, err)
	if _, err = f.Accept(ctx, nil, f.op, user, "three", preview.Token); !errors.Is(err, ErrCampaign) {
		t.Fatal(err)
	}
	q, _, err := f.Incentives.PromotionStatus(ctx, nil, f.op, user, time.Now())
	check(t, err)
	if q.AcquiredAt != nil || q.PaidATG.String() != "990" {
		t.Fatal(q)
	}
	f.stock(t, "8940.4", "0")
}
func TestOnlyStockTransitionsNotify(t *testing.T) {
	f := setup(t)
	calls := 0
	notify := func(tx *gorm.DB, s Stock) error { calls++; return nil }
	for range 2 {
		check(t, f.CheckStock(t.Context(), notify))
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	r := f.fund(t, "100")
	check(t, f.CheckStock(t.Context(), notify))
	_, err := f.ReverseSupply(t.Context(), nil, f.platform, f.owner, r.ID, "registration error")
	check(t, err)
	check(t, f.CheckStock(t.Context(), notify))
	if calls != 2 {
		t.Fatal(calls)
	}
}

func TestConcurrentLastStockAndSevenDayWarning(t *testing.T) {
	f := setup(t)
	f.fund(t, "125")
	ctx := t.Context()
	type admission struct {
		order Order
		err   error
	}
	start := make(chan struct{})
	orders := make(chan admission, 2)
	for _, email := range []string{"a@example.test", "b@example.test"} {
		id := f.register(t, email, "").Customer.ID
		q, err := f.Preview(ctx, f.op, id, QuoteInput{Quantity: amt("100"), Currency: "USD"})
		check(t, err)
		go func() {
			<-start
			order, err := f.Accept(ctx, nil, f.op, id, "last", q.Token)
			orders <- admission{order, err}
		}()
	}
	close(start)
	var winner Order
	var outOfStock int
	for range 2 {
		result := <-orders
		if errors.Is(result.err, ErrStock) {
			outOfStock++
			continue
		}
		check(t, result.err)
		winner = result.order
	}
	if outOfStock != 1 || winner.ID == "" {
		t.Fatal("two customers oversold the last stock")
	}
	f.stock(t, "125", "100")
	receipts := make(chan error, 4)
	for range 4 {
		go func() {
			_, err := f.Receive(ctx, nil, f.op, f.owner, Receipt{PaidAt: winner.CreatedAt, OrderID: winner.ID, Currency: "USD", Amount: amt("1"), Reference: "bank-confirmed"})
			receipts <- err
		}()
	}
	for range 4 {
		check(t, <-receipts)
	}
	f.stock(t, "25", "0")
	wallet, err := f.Ledger.FindAccount(ctx, nil, f.op, winner.CustomerID, ledger.OrdinaryATGAccountPurpose)
	check(t, err)
	if wallet.Balance.String() != "100" {
		t.Fatal("duplicate customer allocation", wallet)
	}
	// Evaluate the same outflow at different UTC day boundaries without mutating
	// immutable ledger entries. Exact coverage of seven days is still adequate.
	day := winner.CreatedAt.UTC().Truncate(24 * time.Hour)
	expect := func(n int, value string, low bool) {
		t.Helper()
		rows, err := f.Stocks(ctx, nil, []string{f.op}, day.AddDate(0, 0, n))
		check(t, err)
		if len(rows) != 1 || rows[0].Threshold.String() != value || rows[0].Low != low {
			t.Fatalf("day %d, got %+v", n, rows)
		}
	}
	expect(0, "0", false)
	expect(7, "100", true)
	expect(28, "25", false)
	expect(29, "0", false)
	reservation, err := f.Preview(ctx, f.op, winner.CustomerID, QuoteInput{Quantity: amt("1"), Currency: "USD"})
	check(t, err)
	_, err = f.Accept(ctx, nil, f.op, winner.CustomerID, "next", reservation.Token)
	check(t, err)
	expect(28, "25", true)
}
