package atg

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func TestThresholdCompleteDaysAndReopening(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "35000")
	user := f.register(t, "stock@example.test", "").Customer.ID
	grant, err := f.Gift(ctx, nil, f.op, f.owner, uuid.NewString(), user, "gift", "new user", amt("28000"))
	check(t, err)
	day := grant.CreatedAt.UTC().Truncate(24*time.Hour).AddDate(0, 0, 28)
	calls := 0
	expect := func(available string, low bool, count int) {
		t.Helper()
		rows, err := f.Stocks(ctx, nil, []string{f.op}, day)
		check(t, err)
		if len(rows) != 1 || rows[0].Available.String() != available || rows[0].Low != low || rows[0].Days != 28 || rows[0].Threshold.String() != "7000" || rows[0].Outflow.String() != "28000" {
			t.Fatal(rows)
		}
		check(t, f.checkStockAt(ctx, day, func(*gorm.DB, Stock) error { calls++; return nil }))
		if calls != count {
			t.Fatalf("want %d alerts got %d", count, calls)
		}
	}
	expect("7000", false, 0)
	q, err := f.Preview(ctx, f.op, user, QuoteInput{Quantity: amt("1"), Currency: "USD"})
	check(t, err)
	reserve := func() Order {
		o, err := f.Accept(ctx, nil, f.op, user, uuid.NewString(), q.Token)
		check(t, err)
		return o
	}
	order := reserve()
	expect("6999", true, 1)
	expect("6999", true, 1)
	_, err = f.Close(ctx, nil, f.op, user, order.ID)
	check(t, err)
	expect("7000", false, 1)
	reserve()
	expect("6999", true, 2)
	ql, _, err := f.Incentives.PromotionStatus(ctx, nil, f.op, user, time.Now())
	check(t, err)
	if !ql.PaidATG.IsZero() || ql.AcquiredAt != nil {
		t.Fatal("gift increased qualification")
	}
	t.Log("28,000 / 28 x 7 = 7,000, level/alerts: 7000/0, 6999/1, 6999/1, 7000/1, 6999/2")
}

func TestRegistrationRewardExpiryAndCoverage(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "50")
	sponsor := f.register(t, "friend@example.test", "")
	_, err := f.Incentives.SetPolicy(ctx, nil, f.owner, f.op, incentives.PolicyInput{InviteeATG: amt("7"), InviterATG: amt("3")})
	check(t, err)
	intent, err := f.Organization.BeginRegistration(ctx, nil, organization.RegistrationIntentRequest{BrandID: f.brand, Email: "stale@example.test", InviteCode: sponsor.InviteCode, Password: "test-only-strong-password"})
	check(t, err)
	_, err = f.Incentives.PrepareRegistrationPromise(ctx, nil, intent.Intent)
	check(t, err)
	f.stock(t, "50", "10")
	check(t, f.DB.Exec("UPDATE incentives_registration_promises SET expires_at=now() WHERE intent_id=?", intent.Intent.ID).Error)
	n, err := f.Incentives.ReleaseExpiredRegistrationPromises(ctx, nil, 10)
	check(t, err)
	if n != 1 {
		t.Fatal(n)
	}
	f.stock(t, "50", "0")
	recipient := f.register(t, "gift@example.test", sponsor.InviteCode)
	f.stock(t, "40", "0")
	for id, want := range map[string]string{recipient.Customer.ID: "7", sponsor.Customer.ID: "3"} {
		wallet, err := f.Ledger.FindAccount(ctx, nil, f.op, id, ledger.OrdinaryATGAccountPurpose)
		check(t, err)
		if wallet.Balance.String() != want {
			t.Fatal(wallet)
		}
	}
	for _, kind := range []string{"gift", "compensation"} {
		_, err = f.Gift(ctx, nil, f.op, f.owner, uuid.NewString(), recipient.Customer.ID, kind, "assistance", amt("20"))
		check(t, err)
	}
	f.stock(t, "0", "0")
	if _, err = f.Gift(ctx, nil, f.op, f.owner, uuid.NewString(), recipient.Customer.ID, "gift", "no more", amt("1")); !errors.Is(err, ErrStock) {
		t.Fatal(err)
	}
	q, _, err := f.Incentives.PromotionStatus(ctx, nil, f.op, recipient.Customer.ID, time.Now())
	check(t, err)
	if q.AcquiredAt != nil || q.PaidATG.Sign() != 0 {
		t.Fatal(q)
	}
}
func TestCommissionCampaignAndCashoutRace(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "10000")
	cfg, err := f.Settings(ctx, nil, f.op)
	check(t, err)
	cfg.WithdrawalMinimum = amt("10")
	_, err = f.SaveSettings(ctx, nil, f.op, f.owner, cfg)
	check(t, err)
	_, err = f.Incentives.SetPolicy(ctx, nil, f.owner, f.op, incentives.PolicyInput{DirectRate: amt("0.05"), IndirectRate: amt("0.02"), KOLCrossActivityLimit: 1})
	check(t, err)
	indirect := f.register(t, "indirect@example.test", "")
	direct := f.register(t, "direct@example.test", indirect.InviteCode)
	for _, customer := range []string{indirect.Customer.ID, direct.Customer.ID} {
		_, err = f.Incentives.GrantQualification(ctx, nil, f.owner, f.op, customer, "onboard")
		check(t, err)
	}
	user := f.register(t, "purchaser@example.test", direct.InviteCode).Customer.ID
	other := f.register(t, "other@example.test", direct.InviteCode).Customer.ID
	now := time.Now()
	create := func(name string, start time.Time) Campaign {
		c, err := f.SaveCampaign(ctx, nil, f.op, direct.Customer.ID, Campaign{Name: name, Concession: amt("0.01"), StartsAt: start, EndsAt: now.Add(time.Minute), Enabled: true, PerCustomer: 1, MaxUses: 1})
		check(t, err)
		return c
	}
	a, b, later := create("A", now.Add(-time.Hour)), create("B", now.Add(-time.Hour)), create("Later", now.Add(30*time.Second))
	quote := func(user, campaign string) (Preview, error) {
		return f.Preview(ctx, f.op, user, QuoteInput{CampaignID: campaign, Currency: "USD", Quantity: amt("1000")})
	}
	if _, err = quote(user, later.ID); !errors.Is(err, ErrCampaign) {
		t.Fatal("future campaign", err)
	}
	q, err := quote(user, a.ID)
	check(t, err)
	if q.ValidUntil.After(a.EndsAt) {
		t.Fatal("offer outlives campaign")
	}
	o, err := f.Accept(ctx, nil, f.op, user, "first", q.Token)
	check(t, err)
	f.stock(t, "10000", "1059.4")
	if _, err = quote(user, b.ID); !errors.Is(err, ErrCampaign) {
		t.Fatal("cross limit", err)
	}
	if _, err = quote(other, a.ID); !errors.Is(err, ErrCampaign) {
		t.Fatal("global limit", err)
	}
	_, err = f.Close(ctx, nil, f.op, user, o.ID)
	check(t, err)
	late, err := f.Receive(ctx, nil, f.op, f.owner, bankProof(o))
	check(t, err)
	again, err := f.Accept(ctx, nil, f.op, user, "replacement", q.Token)
	check(t, err)
	if _, err = f.Supplement(ctx, nil, f.op, f.owner, late.Payment.ID, "slot taken"); !errors.Is(err, ErrCampaign) {
		t.Fatal("stole slot", err)
	}
	for range 2 {
		_, err = f.Receive(ctx, nil, f.op, f.owner, bankProof(again))
		check(t, err)
	}
	balance := func(id, want, held, settled string) {
		t.Helper()
		v, err := f.CommissionBalance(ctx, f.op, id)
		check(t, err)
		if v.Available.String() != want || v.Held.String() != held || v.Settled.String() != settled {
			t.Fatal(v)
		}
	}
	balance(direct.Customer.ID, "39.6", "0", "0")
	balance(indirect.Customer.ID, "19.8", "0", "0")
	regular, err := quote(user, "")
	check(t, err)
	r, err := f.Accept(ctx, nil, f.op, user, "regular", regular.Token)
	check(t, err)
	_, err = f.Receive(ctx, nil, f.op, f.owner, bankProof(r))
	check(t, err)
	balance(direct.Customer.ID, "89.6", "0", "0")
	balance(indirect.Customer.ID, "39.8", "0", "0")
	f.stock(t, "7870.6", "0")
	if _, err = f.QuotePayout(ctx, f.op, direct.Customer.ID, "CNY", amt("9")); !errors.Is(err, ErrInvalid) {
		t.Fatal("below minimum", err)
	}
	cash, err := f.QuotePayout(ctx, f.op, direct.Customer.ID, "CNY", amt("89.6"))
	check(t, err)
	f.rates.value = "150"
	yen, err := f.QuotePayout(ctx, f.op, direct.Customer.ID, "JPY", amt("10"))
	check(t, err)
	if yen.Amount.String() != "15" || yen.RateSource != "test" {
		t.Fatal("yen quote", yen.Amount)
	}
	f.rates.value = ""
	if _, err = f.QuotePayout(ctx, f.op, direct.Customer.ID, "JPY", amt("89.6")); !errors.Is(err, ErrRate) {
		t.Fatal("no quote", err)
	}
	if _, err = f.QuotePayout(ctx, f.op, direct.Customer.ID, "USD", amt("89.6")); err != nil {
		t.Fatal(err)
	}
	in := Redemption{BusinessKey: "withdraw", Quantity: amt("89.6"), Token: cash.Token, Destination: "test"}
	request, err := f.Redeem(ctx, nil, f.op, direct.Customer.ID, in)
	check(t, err)
	if request.Amount.String() != "6.45" || request.Rate.String() != "7.2" || request.RateSource == "" || request.QuotedAt == nil || request.FetchedAt == nil {
		t.Fatal("locked FX", request)
	}
	balance(direct.Customer.ID, "0", "89.6", "0")
	_, err = f.ResolvePayout(ctx, nil, f.op, f.owner, request.ID, "declined", "name mismatch")
	check(t, err)
	balance(direct.Customer.ID, "89.6", "0", "0")
	in.BusinessKey = "retry"
	type result struct {
		p   Payout
		err error
	}
	out := make(chan result, 2)
	for _, operation := range []Redemption{in, {BusinessKey: "transfer", Quantity: in.Quantity}} {
		go func() { p, err := f.Redeem(ctx, nil, f.op, direct.Customer.ID, operation); out <- result{p, err} }()
	}
	success := 0
	for range 2 {
		v := <-out
		if errors.Is(v.err, ErrCommission) {
			continue
		}
		check(t, v.err)
		success++
		if v.p.Status == "pending" {
			for range 2 {
				_, err = f.ResolvePayout(ctx, nil, f.op, f.owner, v.p.ID, "paid", "wire-2")
				check(t, err)
			}
		}
	}
	if success != 1 {
		t.Fatal("double spend", success)
	}
	balance(direct.Customer.ID, "0", "0", "89.6")
	f.stock(t, "7870.6", "0")
	ql, _, err := f.Incentives.PromotionStatus(ctx, nil, f.op, direct.Customer.ID, time.Now())
	check(t, err)
	if ql.PaidATG.Sign() != 0 {
		t.Fatal("commission became qualifying purchase")
	}
	t.Log("paid bases 990 and 1000, direct 39.6 + 50, indirect 19.8 + 20, cash/transfer race settled once")
}

func TestMarginalBoundariesNeverOverdeliver(t *testing.T) {
	usd := Conversion{Currency: "USD", Rate: amt("1")}
	for _, x := range []struct{ units, cost string }{{"9999", "99.99"}, {"10000", "100"}, {"10001", "100.01"}, {"49999", "460"}, {"50000", "460"}, {"50001", "460.01"}, {"80000", "700"}} {
		p, err := calculate(tiers, usd, amt(x.units), ledger.Zero(), ledger.Zero())
		check(t, err)
		if p.Amount.String() != x.cost {
			t.Fatal(x, p)
		}
	}
	for _, money := range []string{"0", "-1", "0.001"} {
		if _, err := calculate(tiers, usd, ledger.Zero(), amt(money), ledger.Zero()); !errors.Is(err, ErrInvalid) {
			t.Fatal("money", money, err)
		}
	}
	for _, money := range []string{"0.01", "100.01", "459.99", "460.01", "700"} {
		p, err := calculate(tiers, usd, ledger.Zero(), amt(money), ledger.Zero())
		check(t, err)
		back, err := calculate(tiers, usd, p.Quantity, ledger.Zero(), ledger.Zero())
		check(t, err)
		if back.Amount.Cmp(amt(money)) > 0 {
			t.Fatal("over-delivery", p, back)
		}
	}
}

func TestCombinedTierCampaignAndCommission(t *testing.T) {
	f := setup(t)
	ctx := t.Context()
	f.fund(t, "100000")
	_, err := f.Incentives.SetPolicy(ctx, nil, f.owner, f.op, incentives.PolicyInput{DirectRate: amt("0.08"), IndirectRate: amt("0.01")})
	check(t, err)
	up := f.register(t, "indirect@example.test", "")
	mid := f.register(t, "direct@example.test", up.InviteCode)
	for _, c := range []string{up.Customer.ID, mid.Customer.ID} {
		_, err := f.Incentives.GrantQualification(ctx, nil, f.owner, f.op, c, "launch")
		check(t, err)
	}
	buyer := f.register(t, "buyer@example.test", mid.InviteCode).Customer.ID
	now := time.Now().UTC()
	c, err := f.SaveCampaign(ctx, nil, f.op, mid.Customer.ID, Campaign{Name: "Referral", Concession: amt("0.05"), StartsAt: now.Add(-time.Hour), EndsAt: now.Add(time.Hour), Enabled: true, PerCustomer: 1})
	check(t, err)
	request := QuoteInput{CampaignID: c.ID, Currency: "USD", Quantity: amt("80000")}
	q, err := f.Preview(ctx, f.op, buyer, request)
	check(t, err)
	o, err := f.Accept(ctx, nil, f.op, buyer, "offer", q.Token)
	check(t, err)
	// $700 after tiers, $665 paid. Only the direct rate gives up 5 pp.
	if o.Amount.String() != "665" || o.PaidATG.String() != "66500" || o.CommissionATG.String() != "2660" || o.ExpiresAt.Sub(o.CreatedAt) != 15*time.Minute {
		t.Fatal("price, commissions or deadline", o.Amount, o.PaidATG, o.CommissionATG, o.ExpiresAt.Sub(o.CreatedAt))
	}
	f.stock(t, "100000", "82660")
	for range 2 {
		_, err := f.Receive(ctx, nil, f.op, f.owner, bankProof(o))
		check(t, err)
	}
	f.stock(t, "17340", "0")
	for id, expected := range map[string]string{mid.Customer.ID: "1995", up.Customer.ID: "665"} {
		commission, err := f.CommissionBalance(ctx, f.op, id)
		check(t, err)
		if commission.Available.String() != expected {
			t.Fatal(commission)
		}
	}
	qual, _, err := f.Incentives.PromotionStatus(ctx, nil, f.op, buyer, time.Now())
	check(t, err)
	if qual.PaidATG.String() != "66500" || qual.AcquiredAt != nil {
		t.Fatal("zero threshold should not give automatic qualification", qual.PaidATG, qual.AcquiredAt)
	}
	if _, err = f.Preview(ctx, f.op, buyer, request); !errors.Is(err, ErrCampaign) {
		t.Fatal("repeated participation after purchase", err)
	}
	t.Log("80000 ATG, USD 665, paid progress 66500, 1995 direct and 665 indirect, 82660 stock used once, 17340 left")
}
