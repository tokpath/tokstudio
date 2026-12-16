package portal

import (
	"bytes"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func (c opsClient) upload(t *testing.T, method string, p gin.H, name, media string, data []byte, want int, key string) map[string]any {
	t.Helper()
	var b bytes.Buffer
	m := multipart.NewWriter(&b)
	if err := m.WriteField("request", string(opJSON(gin.H{"method": method, "params": p}))); err != nil {
		t.Fatal(err)
	}
	part, err := m.CreatePart(textproto.MIMEHeader{"Content-Disposition": {fmt.Sprintf(`form-data; name="file"; filename="%s"`, name)}, "Content-Type": {media}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err = m.Close(); err != nil {
		t.Fatal(err)
	}
	out := c.request(t, "", key, m.FormDataContentType(), &b, want)
	verifyOperationResponse(t, method, want, out)
	t.Logf("operations HTTP %d %s scope=%s preview=%t upload", want, method, c.scope, p["dry_run"] == true)
	return out
}

func opsCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (c opsClient) register(t *testing.T, email, invite string) organization.RegistrationResult {
	t.Helper()
	a, ctx := c.f.a, t.Context()
	op, e := a.Organization.GetOperator(ctx, nil, c.space)
	opsCheck(t, e)
	intent, e := a.Organization.BeginRegistration(ctx, nil, organization.RegistrationIntentRequest{BrandID: op.BrandID, Email: email, InviteCode: invite, Password: "test-only-strong-password"})
	opsCheck(t, e)
	_, e = a.Incentives.PrepareRegistrationPromise(ctx, nil, intent.Intent)
	opsCheck(t, e)
	_, e = a.Organization.VerifyEmail(ctx, nil, intent.Intent.ID, intent.VerificationToken)
	opsCheck(t, e)
	r, e := a.Organization.CompleteRegistration(ctx, nil, organization.CompleteRegistrationInput{IntentID: intent.Intent.ID, VerificationToken: intent.VerificationToken, DisplayName: "Synthetic user"}, a.Incentives)
	opsCheck(t, e)
	if r.Ownership.OperatorID != c.space {
		t.Fatal("customer in wrong space")
	}
	return r
}

func (c opsClient) stock(t *testing.T, balance, held string) {
	t.Helper()
	v := c.ok(t, "inventory.get", nil)
	if v["balance"] != balance || v["held"] != held {
		t.Fatalf("want stock %s held %s got %v", balance, held, v)
	}
}

func opsFunds(buyer, quantity, ref string) gin.H {
	return gin.H{"buyer_id": buyer, "quantity": quantity, "currency": "CNY", "amount": "700", "received_at": time.Now().UTC().Add(-time.Minute), "reference": ref}
}

func TestPostgresOperationsSupplyProofAndRace(t *testing.T) {
	f, p := setupOperations(t)
	ids := riskOperators(t, f)
	f.opsSQL(t, "UPDATE organization_operators SET lifecycle='active' WHERE id IN ?", []string{ids[organization.OEM], ids[organization.Channel]})
	a, c := f.issueOps(t, ids[organization.OEM]), f.issueOps(t, ids[organization.Channel])
	a.stock(t, "0", "0")
	c.stock(t, "0", "0")
	in := opsFunds(a.space, "10000", "platform-1")
	in["dry_run"] = true
	pdf, cmd := workspaceInvoicePDF(), uuid.NewString()
	send := func() map[string]any {
		return p.upload(t, "supply.register", in, "proof.pdf", "application/pdf", pdf, 200, cmd)
	}
	if send()["status"] != "preview" {
		t.Fatal("proof preview")
	}
	a.stock(t, "0", "0")
	delete(in, "dry_run")
	id := send()["supply_id"]
	if id == nil || id != send()["supply_id"] {
		t.Fatal("proof replay")
	}
	p.upload(t, "supply.register", in, "proof.pdf", "application/pdf", append(pdf, ' '), 409, cmd)
	args := gin.H{"supply_id": id}
	if got := p.ok(t, "supply.proof", args); got["mime"] != "application/pdf" || !bytes.Equal(pdf, got["bytes"].([]byte)) {
		t.Fatal("proof mismatch")
	}
	a.call(t, "supply.proof", args, 404)
	if v := opsFind(t, a.ok(t, "supply.incoming", args), "id", id); v["proof_name"] != nil || v["staff_id"] != nil || v["stock_after"] != "10000" {
		t.Fatal(v)
	}
	transfer := opsFunds(c.space, "1200", "oem-1")
	// The same bank reference can arrive from two independent actors.
	ch := make(chan int, 1)
	go func() {
		code, _, _ := f.call(t, "POST", "/v1/operators/"+a.space+"/atg/supplies", transfer, uuid.NewString())
		ch <- code
	}()
	id = a.ok(t, "supply.register", transfer)["supply_id"]
	if <-ch != 200 {
		t.Fatal("operator race")
	}
	a.stock(t, "8800", "0")
	c.stock(t, "1200", "0")
	if v := opsFind(t, a.ok(t, "supply.list", gin.H{"buyer_id": c.space}), "id", id); v["supplier_after"] != "8800" || v["stock_after"] != "1200" {
		t.Fatal(v)
	}
	a.previewAndApply(t, "supply.reverse", gin.H{"supply_id": id, "reason": "correction"})
	a.stock(t, "10000", "0")
	c.stock(t, "0", "0")
	transfer["reference"] = "oem-2"
	id = a.ok(t, "supply.register", transfer)["supply_id"]
	f.opsSQL(t, "UPDATE organization_operator_statuses SET registration=true,activity=true WHERE operator_id IN ?", []string{a.space, c.space})
	code, _, e := f.a.Organization.ChannelInvite(t.Context(), nil, f.a.Installation.OwnerStaffID, c.space)
	opsCheck(t, e)
	user := c.register(t, "recipient@supply.test", code)
	c.ok(t, "gift.issue", gin.H{"customer_id": user.Customer.ID, "quantity": "1", "kind": "gift", "reason": "new"})
	a.call(t, "supply.reverse", gin.H{"supply_id": id, "reason": "no longer available"}, 409)
	a.stock(t, "8800", "0")
	c.stock(t, "1199", "0")
}

// Call through real HTTP transports. Workers return their responses so all
// assertions, including concurrent failures, execute on the test goroutine.
func (c opsClient) race(t *testing.T, method string, params []gin.H, sameKey bool) []int {
	t.Helper()
	group := sync.WaitGroup{}
	start := make(chan struct{})
	statuses := make([]int, len(params))
	key := uuid.NewString()
	for i, param := range params {
		req, e := http.NewRequest("POST", c.f.server.URL+"/admin/v1", bytes.NewReader(opJSON(gin.H{"method": method, "params": param})))
		opsCheck(t, e)
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Content-Type", "application/json")
		if !sameKey {
			key = uuid.NewString()
		}
		req.Header.Set("Idempotency-Key", key)
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			r, e := http.DefaultClient.Do(req)
			if e == nil {
				defer r.Body.Close()
				statuses[i] = r.StatusCode
			}
		}()
	}
	close(start)
	group.Wait()
	t.Logf("concurrent %s %v", method, statuses)
	return statuses
}

func opsRetail(t *testing.T) (*testApp, opsClient, opsClient) {
	t.Helper()
	f, p := setupOperations(t)
	f.installTestStorefront(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	a := f.issueOps(t, f.a.Retail.OperatorID)
	f.opsSQL(t, "UPDATE organization_operator_statuses SET registration=true,activity=true,new_purchase=true WHERE operator_id=?", a.space)
	return f, p, a
}

func TestPostgresOperationsRetailCommissionAndPayout(t *testing.T) {
	f, p, a := opsRetail(t)
	ctx, s := t.Context(), f.a.ATG
	p.ok(t, "supply.register", opsFunds(a.space, "100000", "seed"))
	policy := gin.H{"expected_version": 0, "threshold_atg": "0", "direct_rate": "0.08", "indirect_rate": "0.01", "invitee_atg": "0", "inviter_atg": "0", "kol_cross_activity_limit": 1, "evidence": "synthetic"}
	v := a.previewAndApply(t, "promotion.setPolicy", policy)
	if v["version"] != a.ok(t, "promotion.getPolicy", nil)["version"] {
		t.Fatal("missing policy")
	}
	a.call(t, "promotion.setPolicy", policy, 409)
	tiers := []gin.H{{"after_atg": "10000", "rate": "0.9"}, {"after_atg": "50000", "rate": "0.8"}}
	settings := gin.H{"expected_version": 0, "tiers": tiers, "currencies": []string{"USD"}, "methods": []gin.H{{"name": "Wire", "provider": "offline", "instructions": "test", "enabled": true, "currencies": []string{"USD"}}}, "withdrawal_minimum": "10"}
	a.previewAndApply(t, "sales.save", settings)
	if a.ok(t, "sales.get", nil)["version"] != float64(1) {
		t.Fatal("settings version")
	}
	q := a.ok(t, "sales.quote", gin.H{"quantity": "80000", "currency": "USD"})
	if q["paid_atg"] != "70000" || q["token"] != nil || len(q["segments"].([]any)) != 3 {
		t.Fatal(q)
	}
	a.stock(t, "100000", "0")
	indirect := a.register(t, "first@example.test", "")
	direct := a.register(t, "second@example.test", indirect.InviteCode)
	for _, id := range []string{indirect.Customer.ID, direct.Customer.ID} {
		for range 2 {
			a.previewAndApply(t, "promotion.grantKOL", gin.H{"customer_id": id, "reason": "launch partner"})
		}
	}
	buyer := a.register(t, "buyer@example.test", direct.InviteCode).Customer.ID
	now := time.Now().UTC()
	offer, e := s.SaveCampaign(ctx, nil, a.space, direct.Customer.ID, atg.Campaign{Name: "Test sale", Concession: ledger.MustDecimal("0.05"), StartsAt: now.Add(-time.Hour), EndsAt: now.Add(time.Hour), Enabled: true, PerCustomer: 1, MaxUses: 1})
	opsCheck(t, e)
	opsFind(t, a.ok(t, "campaign.list", gin.H{"promoter_id": direct.Customer.ID}), "id", offer.ID)
	preview, e := s.Preview(ctx, a.space, buyer, atg.QuoteInput{CampaignID: offer.ID, Currency: "USD", Quantity: ledger.MustDecimal("80000")})
	opsCheck(t, e)
	buy := func() atg.Order {
		t.Helper()
		o, e := s.Accept(ctx, nil, a.space, buyer, uuid.NewString(), preview.Token)
		opsCheck(t, e)
		if o.ExpiresAt.Sub(o.CreatedAt) != 15*time.Minute {
			t.Fatal(o.ExpiresAt.Sub(o.CreatedAt))
		}
		return o
	}
	abandoned := buy()
	a.stock(t, "100000", "82660")
	f.opsSQL(t, "UPDATE atg_orders SET expires_at=clock_timestamp() WHERE id=?", abandoned.ID)
	_, e = s.Expire(ctx, 5)
	opsCheck(t, e)
	a.stock(t, "100000", "0")
	order := buy()
	opsFind(t, a.ok(t, "order.list", gin.H{"customer_id": buyer, "status": "pending", "payment_status": "offline_pending"}), "id", order.ID)
	receipt := gin.H{"currency": "USD", "order_id": order.ID, "paid_at": order.CreatedAt, "amount": "665", "reference": "paid-1"}
	for range 2 {
		if out := a.previewAndApply(t, "receipt.register", receipt); out["delivery_status"] != "delivered" {
			t.Fatal(out)
		}
	}
	a.stock(t, "17340", "0")
	detail := a.ok(t, "order.get", gin.H{"order_id": order.ID})["order"].(map[string]any)
	if detail["paid_atg"] != "66500" || detail["quantity"] != "80000" || len(detail["receipts"].([]any)) != 1 {
		t.Fatal(detail)
	}
	sales := f.issueOps(t, a.space, "order.get")
	if sales.ok(t, "order.get", gin.H{"order_id": order.ID})["order"].(map[string]any)["receipts"] != nil {
		t.Fatal("private receipts")
	}
	comm := a.ok(t, "commission.list", gin.H{"order_id": order.ID})
	if len(comm["items"].([]any)) != 2 || opsFind(t, comm, "customer_id", direct.Customer.ID)["amount"] != "1995" || opsFind(t, comm, "customer_id", indirect.Customer.ID)["amount"] != "665" {
		t.Fatal(comm)
	}
	qual, _, e := f.a.Incentives.PromotionStatus(ctx, nil, a.space, buyer, time.Now())
	opsCheck(t, e)
	if qual.AcquiredAt != nil || qual.PaidATG.String() != "66500" {
		t.Fatal(qual)
	}
	issue := gin.H{"customer_id": buyer, "kind": "gift", "reason": "launch", "quantity": "10"}
	a.ok(t, "gift.issue", gin.H{"customer_id": buyer, "kind": "gift", "reason": "launch", "quantity": "10", "dry_run": true})
	a.stock(t, "17340", "0")
	for _, code := range a.race(t, "gift.issue", []gin.H{issue, issue, issue, issue, issue, issue, issue, issue, issue, issue}, true) {
		if code != 200 {
			t.Fatal("concurrent issue", code)
		}
	}
	issue["kind"] = "compensation"
	a.ok(t, "gift.issue", issue)
	a.stock(t, "17320", "0")
	gifts := a.ok(t, "gift.list", gin.H{"customer_id": buyer})
	if len(gifts["items"].([]any)) != 2 {
		t.Fatal(gifts)
	}
	qual, _, e = f.a.Incentives.PromotionStatus(ctx, nil, a.space, buyer, time.Now())
	opsCheck(t, e)
	if qual.AcquiredAt != nil || qual.PaidATG.String() != "66500" || len(a.ok(t, "commission.list", nil)["items"].([]any)) != 2 {
		t.Fatal("gift changed marketing")
	}
	qty := ledger.MustDecimal("1000")
	quote, e := s.QuotePayout(ctx, a.space, direct.Customer.ID, "USD", qty)
	opsCheck(t, e)
	dest := "private-payout-synthetic"
	pay, e := s.Redeem(ctx, nil, a.space, direct.Customer.ID, atg.Redemption{Token: quote.Token, Quantity: qty, Destination: dest, BusinessKey: uuid.NewString()})
	opsCheck(t, e)
	key := gin.H{"payout_id": pay.ID}
	if a.ok(t, "payout.destination", key)["destination"] != dest {
		t.Fatal("destination")
	}
	if bytes.Contains(opJSON(a.ok(t, "payout.list", nil)), []byte(dest)) {
		t.Fatal("list leaked")
	}
	decide := func(status string) gin.H { return gin.H{"status": status, "payout_id": pay.ID, "note": "test"} }
	codes := a.race(t, "payout.decide", []gin.H{decide("paid"), decide("declined")}, false)
	if !(codes[0] == 200 && codes[1] == 409 || codes[1] == 200 && codes[0] == 409) {
		t.Fatal(codes)
	}
	state := opsFind(t, a.ok(t, "payout.list", key), "id", pay.ID)["status"]
	if state == "pending" {
		t.Fatal(state)
	}
	a.call(t, "payout.destination", key, 404)
	balance, e := s.CommissionBalance(ctx, a.space, direct.Customer.ID)
	opsCheck(t, e)
	if balance.Held.Sign() != 0 || state == "paid" && balance.Available.String() != "995" || state == "declined" && balance.Available.String() != "1995" {
		t.Fatal(balance)
	}
	quote, e = s.QuotePayout(ctx, a.space, direct.Customer.ID, "USD", ledger.MustDecimal("100"))
	opsCheck(t, e)
	pay, e = s.Redeem(ctx, nil, a.space, direct.Customer.ID, atg.Redemption{Token: quote.Token, Quantity: ledger.MustDecimal("100"), Destination: dest, BusinessKey: uuid.NewString()})
	opsCheck(t, e)
	a.previewAndApply(t, "payout.decide", decide("declined"))
	for _, status := range []string{"suspended", "active", "terminated"} {
		a.previewAndApply(t, "promotion.setStatus", gin.H{"customer_id": direct.Customer.ID, "status": status, "release_blocked": false, "evidence": "test"})
	}
	a.checkCSV(t, "orders", "payments", "procurement", "financial")
}

func TestPostgresOperationsExceptionRecovery(t *testing.T) {
	f, customer, orders := pooledInvoiceFixture(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	a := f.issueOps(t, orders[0].OperatorID)
	ctx, s := t.Context(), f.a.ATG
	for i := range 2 {
		price, e := s.Preview(ctx, a.space, customer, atg.QuoteInput{Currency: "USD", Quantity: ledger.MustDecimal("100")})
		opsCheck(t, e)
		order, e := s.Accept(ctx, nil, a.space, customer, uuid.NewString(), price.Token)
		opsCheck(t, e)
		_, e = s.Close(ctx, nil, a.space, customer, order.ID)
		opsCheck(t, e)
		cur := "USD"
		if i == 1 {
			cur = "CNY"
		}
		rec := a.ok(t, "receipt.register", gin.H{"order_id": order.ID, "currency": cur, "paid_at": order.CreatedAt, "reference": uuid.NewString(), "amount": order.Amount})
		id := rec["receipt_id"]
		item := opsFind(t, a.ok(t, "receipt.exceptions", gin.H{"order_id": order.ID, "status": "pending"}), "id", id)
		if item["can_supplement"] != (i == 0) {
			t.Fatal(item)
		}
		delta := ledger.Zero()
		before, _ := s.Stock(ctx, nil, a.space)
		arg := gin.H{"receipt_id": id, "reason": "checked bank statement"}
		if i == 0 {
			a.previewAndApply(t, "receipt.supplement", arg)
			delta = order.Quantity
		} else {
			a.call(t, "receipt.supplement", arg, 409)
			a.previewAndApply(t, "receipt.resolve", arg)
			a.call(t, "receipt.supplement", arg, 409)
		}
		after, _ := s.Stock(ctx, nil, a.space)
		if before.Available.Sub(after.Available).Cmp(delta) != 0 || !after.Held.IsZero() {
			t.Fatal(before, after)
		}
		opsFind(t, a.ok(t, "receipt.exceptions", gin.H{"status": "resolved"}), "id", id)
	}
}
