package payments

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

const kvoucherOfficialBase = "https://kvoucher.com/api/kv/merchant/v1"

// KVoucher collects MYR. Order pricing is fixed before creation by the payment
// quote service. A verified receipt always retains its actual MYR denomination.
type KVoucher struct{ HTTP *Transport }

func (KVoucher) Name() string { return "kvoucher" }
func (KVoucher) Validate(m Merchant) []string {
	missing := required(m, "kvoucher_api_key", "kvoucher_api_secret")
	return missing
}
func (k KVoucher) QuotePayment(ctx context.Context, m Merchant, o Order) (PaymentQuote, error) {
	if o.Settlement().Currency != "USD" || o.Money.Currency != "MYR" {
		return PaymentQuote{}, ErrUnsupported
	}
	usdPerMYR, err := k.usdPerMYR(ctx, m)
	if err != nil {
		return PaymentQuote{}, err
	}
	ratio := new(big.Rat).Inv(usdPerMYR.Rat())
	origin, err := k.origin(m)
	if err != nil {
		return PaymentQuote{}, err
	}
	return quoteMoneyRat(o, ratio, "KVoucher", origin+"/api/exchange-rates?base=MYR", time.Now().UTC())
}
func (k KVoucher) Create(ctx context.Context, m Merchant, o Order) (Checkout, error) {
	return k.create(ctx, m, o, nil)
}

func (k KVoucher) create(ctx context.Context, m Merchant, o Order, saveOrder func(Checkout, string) error) (Checkout, error) {
	if e := ready(m, k); e != nil {
		return Checkout{}, e
	}
	if o.Validate(m) != nil {
		return Checkout{}, ErrInvalid
	}
	settlement := o.Settlement()
	if o.Money.Currency != "MYR" || o.Money.Validate() != nil {
		return Checkout{}, ErrInvalid
	}
	if _, err := o.Money.Minor(2); err != nil {
		return Checkout{}, ErrUnsupported
	}
	face := o.Money.Amount.String()
	instructions := "请在 Gkash 付款页确认金额并完成付款，付款后返回核实原订单。"
	created, e := k.order(ctx, m, http.MethodPost, "/orders", map[string]any{
		"custom_items":    []map[string]any{{"denomination": json.Number(face), "quantity": 1, "description": "Order " + o.ID}},
		"currency":        o.Money.Currency,
		"metadata":        map[string]string{"order_ref": o.ID},
		"idempotency_key": "tokpath:" + o.ID,
	})
	if e != nil {
		return Checkout{}, e
	}
	var order struct {
		ID      json.Number `json:"id"`
		OrderNo string      `json:"order_no"`
	}
	if json.Unmarshal(created, &order) != nil || order.ID == "" {
		return Checkout{}, ErrProvider
	}
	checkout := Checkout{ProviderID: order.ID.String(), State: "pending", Instructions: instructions, SettlementMoney: &settlement}
	if saveOrder != nil {
		if e = saveOrder(checkout, order.OrderNo); e != nil {
			return checkout, e
		}
	}
	form, e := k.gkashCheckout(ctx, m, checkout.ProviderID)
	if e != nil {
		return checkout, ErrOutcomeUnknown
	}
	if form.Money == nil || form.Money.Currency != "MYR" || form.Money.Validate() != nil {
		return checkoutMismatch(ctx, k.Name(), o, order.ID.String(), form.Money)
	}
	checkout.URL, checkout.FormFields, checkout.PayMoney = form.Action, form.Fields, form.Money
	return checkout, nil
}

// Persist only the signed payment information needed to cross-check the
// independent order lookup. A generic receipt hint is insufficient.
type kvoucherVerification struct {
	Event          string `json:"event"`
	Amount         string `json:"amount,omitempty"`
	PaymentRefHash string `json:"payment_ref_hash,omitempty"`
}

type kvoucherOrder struct {
	Subtotal   json.Number                `json:"subtotal"`
	Fees       json.Number                `json:"total_fees"`
	Total      json.Number                `json:"total_amount"`
	PaymentRef string                     `json:"payment_ref"`
	ID         json.Number                `json:"id"`
	OrderNo    string                     `json:"order_no"`
	Status     string                     `json:"status"`
	Currency   string                     `json:"currency"`
	Metadata   map[string]json.RawMessage `json:"metadata"`
	Timeline   json.RawMessage            `json:"status_timeline"`
	Items      []struct {
		Custom       bool        `json:"custom"`
		Denomination json.Number `json:"denomination"`
		Qty          int         `json:"qty"`
	} `json:"items"`
}

// Voucher order status can close the channel lookup while leaving the payment
// and refund facts to be verified separately.
type kvoucherTerminalStatus struct {
	status          string
	paymentObserved bool
}

func (status kvoucherTerminalStatus) Error() string { return "KVoucher order " + status.status }
func (status kvoucherTerminalStatus) Unwrap() error { return ErrProvider }
func (status kvoucherTerminalStatus) Is(target error) bool {
	return target == ErrOutcomeUnknown
}

func (k KVoucher) readOrder(ctx context.Context, m Merchant, providerID string) (kvoucherOrder, error) {
	var order kvoucherOrder
	if providerID == "" {
		return order, ErrNotFinal
	}
	raw, e := k.order(ctx, m, http.MethodGet, "/orders/"+url.PathEscape(providerID), nil)
	if e != nil {
		return order, e
	}
	if json.Unmarshal(raw, &order) != nil || order.Status == "" {
		return order, ErrProvider
	}
	if order.ID.String() != providerID {
		return order, ErrConflict
	}
	return order, nil
}

func (order kvoucherOrder) denominationFor(o Order) (ledger.Decimal, error) {
	if len(order.Items) != 1 || order.Items[0].Qty != 1 || order.Items[0].Denomination == "" {
		return ledger.Decimal{}, ErrProvider
	}
	amount, e := ledger.ParseDecimal(order.Items[0].Denomination.String())
	if e != nil || o.Money.Currency != "MYR" || amount.Cmp(o.Money.Amount) != 0 {
		return ledger.Decimal{}, ErrConflict
	}
	return amount, nil
}

func (order kvoucherOrder) validateReference(o Order) error {
	if o.kvoucherOrderNo != "" && o.kvoucherOrderNo != order.OrderNo {
		return ErrConflict
	}
	if ref, exists := order.Metadata["order_ref"]; exists {
		var orderRef string
		if json.Unmarshal(ref, &orderRef) != nil || orderRef != o.ID {
			return ErrConflict
		}
	}
	if order.Currency != "" && order.Currency != o.Money.Currency {
		return ErrConflict
	}
	return nil
}

func (order kvoucherOrder) terminalOutcome() error {
	switch order.Status {
	case "expired", "rejected", "refunded":
		terminal := kvoucherTerminalStatus{status: order.Status, paymentObserved: order.Status == "refunded"}
		var timeline []struct{ Status string }
		if json.Unmarshal(order.Timeline, &timeline) == nil {
			for _, entry := range timeline {
				switch entry.Status {
				case "payment_verified", "pins_loaded", "completed", "refunded":
					terminal.paymentObserved = true
				}
			}
		}
		return terminal
	}
	return nil
}

func (order kvoucherOrder) firstPaymentVerification(o Order) time.Time {
	var timeline []struct {
		Status string `json:"status"`
		At     string `json:"at"`
	}
	if json.Unmarshal(order.Timeline, &timeline) != nil {
		return time.Time{}
	}
	var first time.Time
	now := time.Now()
	for _, entry := range timeline {
		if entry.Status != "payment_verified" {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, entry.At)
		if err == nil && !at.Before(o.AcceptedAt) && !at.After(now) && (first.IsZero() || at.Before(first)) {
			first = at.UTC()
		}
	}
	return first
}

// checkRetryOrder checks payment eligibility without fetching voucher stock.
func (k KVoucher) checkRetryOrder(ctx context.Context, m Merchant, o Order) error {
	order, e := k.readOrder(ctx, m, o.ProviderID)
	if e != nil {
		return e
	}
	if e = order.validateReference(o); e != nil {
		return e
	}
	if e = order.terminalOutcome(); e != nil {
		return e
	}
	if order.Status != "pending_payment" {
		return ErrNotFinal
	}
	_, e = order.denominationFor(o)
	return e
}

func (k KVoucher) Lookup(ctx context.Context, m Merchant, o Order) (Fact, error) {
	order, e := k.readOrder(ctx, m, o.ProviderID)
	if e != nil {
		return Fact{}, e
	}
	if e = order.validateReference(o); e != nil {
		return Fact{}, e
	}
	if e = order.terminalOutcome(); e != nil {
		return Fact{}, e
	}
	var sandbox bool
	switch order.Status {
	case "payment_verified", "pins_loaded", "completed":
		if len(order.Items) == 1 && order.Items[0].Custom {
			sandbox, e = k.sandbox(ctx, m)
			if e != nil {
				return Fact{}, e
			}
		}
	case "pending_payment", "payment_submitted":
		// A live Gkash payment moves the order out of these states before a code exists.
		// The sandbox never does that: it issues a dummy code without a completed payment.
		sandbox, e = k.sandbox(ctx, m)
		if e != nil {
			return Fact{}, e
		}
		if !sandbox {
			if order.Status == "pending_payment" {
				return Fact{}, ErrUnpaid
			}
			return Fact{}, ErrNotFinal
		}
	default:
		return Fact{}, ErrNotFinal
	}
	amount, e := order.denominationFor(o)
	if e != nil {
		return Fact{}, e
	}
	if order.Items[0].Custom && !sandbox {
		return order.customReceipt(m, o, amount)
	}
	pins, e := k.pins(ctx, m, o.ID, order.Items[0].Denomination.String(), order.Items[0].Qty)
	if e != nil {
		return Fact{}, e
	}
	if len(pins) == 0 {
		return Fact{}, ErrNotFinal
	}
	if len(pins) != 1 {
		return Fact{}, ErrConflict
	}
	var delivered struct {
		Denomination json.Number `json:"denomination"`
	}
	encoded, e := json.Marshal(pins[0])
	if e != nil || json.Unmarshal(encoded, &delivered) != nil {
		return Fact{}, ErrProvider
	}
	face, e := ledger.ParseDecimal(delivered.Denomination.String())
	if e != nil || face.Cmp(amount) != 0 {
		return Fact{}, ErrConflict
	}
	evidence := map[string]any{"kvoucher_order_id": order.ID.String(), "kvoucher_order_no": order.OrderNo, "status": order.Status, "pin_count": len(pins)}
	gross := Money{Currency: "MYR", Amount: amount}

	// The provider timeline proves that money had been received by the time
	// it was verified. The underlying payment may have happened earlier.
	verifiedAt := order.firstPaymentVerification(o)
	if !verifiedAt.IsZero() {
		evidence["provider_payment_verified_at"] = verifiedAt
	}
	fact, err := receiptFact(m, o, order.ID.String(), gross, nil, evidence)
	fact.verifiedObservation = verifiedAt
	// KVoucher is an agreed exception: receipt is the voucher asset itself.
	// Its later redemption is outside this system, not an inferred cash payout.
	fact.MerchantNet = &gross
	return fact, err
}

// Live custom GKash orders have no PIN. Match the face value to the order
// and the fee-inclusive total to the signed checkout. Neither is a payout.
func (order kvoucherOrder) customReceipt(m Merchant, o Order, amount ledger.Decimal) (Fact, error) {
	v := o.kvoucherVerification
	if v == nil || v.Event != "order.payment_verified" || (order.Status != "payment_verified" && order.Status != "completed") {
		return Fact{}, ErrNotFinal
	}
	if o.kvoucherOrderNo == "" || order.Metadata["order_ref"] == nil || order.Currency != "MYR" || strings.TrimSpace(order.PaymentRef) == "" ||
		(v.PaymentRefHash != "" && fingerprint(order.PaymentRef) != v.PaymentRefHash) {
		return Fact{}, ErrConflict
	}
	subtotal, e1 := ledger.ParseDecimal(order.Subtotal.String())
	fees, e2 := ledger.ParseDecimal(order.Fees.String())
	total, e3 := ledger.ParseDecimal(order.Total.String())
	checkout := o.kvoucherCheckoutTotal
	if e1 != nil || e2 != nil || e3 != nil || fees.Sign() < 0 || subtotal.Cmp(amount) != 0 || subtotal.Add(fees).Cmp(total) != 0 ||
		checkout == nil || checkout.Currency != "MYR" || checkout.Amount.Cmp(total) != 0 || (v.Amount != "" && v.Amount != total.String()) {
		return Fact{}, ErrConflict
	}
	if _, err := checkout.Minor(2); err != nil {
		return Fact{}, ErrConflict
	}
	evidence := map[string]any{"kvoucher_order_id": order.ID.String(), "kvoucher_order_no": order.OrderNo, "status": order.Status,
		"event": v.Event, "custom": true, "payer_total_myr": total.String(), "payer_fees_myr": fees.String(), "subtotal_myr": subtotal.String()}
	verifiedAt := order.firstPaymentVerification(o)
	if !verifiedAt.IsZero() {
		evidence["provider_payment_verified_at"] = verifiedAt
	}
	fact, err := receiptFact(m, o, order.ID.String(), Money{Currency: "MYR", Amount: amount}, nil, evidence)
	fact.verifiedObservation = verifiedAt
	return fact, err
}

// The voucher stock endpoint can issue a PIN. Use the same nonblocking lock
// for background, manual, and callback verification of a provider order.
func (s *Service) withKVoucherLookup(ctx context.Context, m Merchant, o Order, verify func(*Service) (Fact, error)) (Fact, error) {
	if m.Driver != "kvoucher" || o.ProviderID == "" {
		return verify(s)
	}
	var fact Fact
	var outcome error
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var claimed bool
		if err := tx.Raw("SELECT pg_try_advisory_xact_lock(hashtextextended(?,0))", "kvoucher-lookup:"+m.ID+":"+o.ProviderID).Row().Scan(&claimed); err != nil {
			return err
		}
		if !claimed {
			return ErrNotFinal
		}
		fact, outcome = verify(s.WithDB(tx))
		return nil
	})
	if err != nil {
		return Fact{}, err
	}
	return fact, outcome
}

func (s *Service) lookupPayment(ctx context.Context, d Driver, m Merchant, o Order) (Fact, error) {
	k, ok := d.(KVoucher)
	if !ok || o.ProviderID == "" {
		return d.Lookup(ctx, m, o)
	}
	var saved struct{ Fact []byte }
	q := s.DB.WithContext(ctx).Table("payments_verified_facts").Select("fact").
		Where("kind='receipt' AND id=? AND merchant_id=? AND operator_id=? AND order_id=?", m.Driver+":"+m.ID+":receipt:"+o.ProviderID, m.ID, m.OperatorID, o.ID).
		Limit(1).Find(&saved)
	if q.Error != nil {
		return Fact{}, q.Error
	}
	if q.RowsAffected == 0 {
		return d.Lookup(ctx, m, o)
	}
	var fact Fact
	if json.Unmarshal(saved.Fact, &fact) != nil {
		return Fact{}, ErrInvalid
	}
	fact.proof = true
	// The original voucher has already been retrieved. If the provider can
	// establish earlier payment evidence, a read of the order is sufficient.
	if fact.OccurredAt == nil && fact.ObservedAt.After(kvoucherCheckoutDeadline(o)) {
		if order, err := k.readOrder(ctx, m, o.ProviderID); err == nil && order.validateReference(o) == nil {
			if at := order.firstPaymentVerification(o); !at.IsZero() && at.Before(fact.ObservedAt) {
				fact.verifiedObservation = at
				fact.Evidence, _ = json.Marshal(map[string]any{"original": fact.Evidence, "provider_payment_verified_at": at})
			}
		}
	}
	return fact, nil
}
func (KVoucher) Refund(context.Context, Merchant, Refund) (RefundStatus, error) {
	return RefundStatus{}, ErrUnsupported
}
func (KVoucher) LookupRefund(context.Context, Merchant, Refund) (RefundStatus, error) {
	return RefundStatus{}, ErrUnsupported
}
func (KVoucher) VerifyWebhook(_ context.Context, m Merchant, w Webhook) (Hint, error) {
	secret := strings.TrimSpace(m.Credentials["webhook_secret"])
	if secret == "" {
		return Hint{}, ErrNotConfigured
	}
	if !kvoucherSignature(secret, w.Body, w.Headers.Get("X-KVoucher-Signature")) {
		return Hint{}, ErrSignature
	}
	var event struct {
		EventID string `json:"event_id"`
		Event   string `json:"event"`
		Data    struct {
			Amount     json.Number `json:"amount"`
			PaymentRef string      `json:"payment_ref"`
			ID         json.Number `json:"id"`
			OrderNo    string      `json:"order_no"`
			Currency   string      `json:"currency"`
			Metadata   struct {
				OrderRef string `json:"order_ref"`
			} `json:"metadata"`
		} `json:"data"`
	}
	if json.Unmarshal(w.Body, &event) != nil || event.EventID == "" || event.Event == "" {
		return Hint{}, ErrInvalid
	}
	hint := Hint{EventID: event.EventID, ProviderID: event.Data.ID.String(), SignatureVerified: true}
	switch event.Event {
	case "order.payment_verified", "order.pins_loaded", "order.completed":
		hint.Kind, hint.Final = "receipt", true
		hint.PaymentObserved = true
	case "order.expired", "order.rejected", "order.refunded":
		hint.Kind = "kvoucher_terminal"
		hint.PaymentObserved = event.Event == "order.refunded"
	default:
		// An order creation event only means the order exists. The sandbox may
		// already return a code before the payer sees the amount.
		hint.Kind = "test"
		return hint, nil
	}
	// KVoucher sends the public order number and the payer total (including
	// fees). The worker verifies the original order before booking a receipt.
	hint.ReferenceID = event.Data.OrderNo
	hint.OrderID = event.Data.Metadata.OrderRef
	if event.Data.Currency != "" && event.Data.Currency != "MYR" {
		return Hint{}, ErrConflict
	}
	if hint.ReferenceID == "" && (hint.ProviderID == "" || hint.OrderID == "") {
		return Hint{}, ErrInvalid
	}
	if event.Event == "order.payment_verified" {
		v := &kvoucherVerification{Event: event.Event}
		if event.Data.Amount != "" {
			amount, err := ledger.ParseDecimal(event.Data.Amount.String())
			if err != nil || amount.Sign() <= 0 || event.Data.Currency != "MYR" {
				return Hint{}, ErrInvalid
			}
			v.Amount = amount.String()
		}
		if event.Data.PaymentRef != "" {
			v.PaymentRefHash = fingerprint(event.Data.PaymentRef)
		}
		hint.KVoucherVerification = v
	}
	return hint, nil
}

// The public B2B number is scoped to a merchant. Never infer an order from
// the payer amount, payment reference, or the most recent checkout.
func (s *Service) resolveKVoucherWebhook(ctx context.Context, m Merchant, hint *Hint) error {
	var row struct{ OrderID, ProviderID string }
	err := s.DB.WithContext(ctx).Table("payments_intents").
		Select("order_id, provider_id").
		Where("operator_id=? AND merchant_id=? AND kvoucher_order_no=?", m.OperatorID, m.ID, hint.ReferenceID).
		Take(&row).Error
	if err != nil {
		return err
	}
	if row.ProviderID == "" || (hint.ProviderID != "" && hint.ProviderID != row.ProviderID) ||
		(hint.OrderID != "" && hint.OrderID != row.OrderID) {
		return ErrConflict
	}
	hint.OrderID, hint.ProviderID = row.OrderID, row.ProviderID
	return nil
}

func (s *Service) EnsureKVoucherWebhook(ctx context.Context, m Merchant, publicBase string) (Merchant, error) {
	if m.Driver != "kvoucher" || !m.Enabled {
		return m, nil
	}
	m.Credentials = maps.Clone(m.Credentials)
	if m.Credentials == nil {
		m.Credentials = map[string]string{}
	}
	if strings.TrimSpace(m.Credentials["webhook_secret"]) == "" {
		buf := make([]byte, 32)
		if _, e := rand.Read(buf); e != nil {
			return m, e
		}
		m.Credentials["webhook_secret"] = hex.EncodeToString(buf)
	}
	base := strings.TrimRight(publicBase, "/")
	if base == "" {
		return m, ErrNotConfigured
	}
	target := base + "/v1/payments/webhooks/kvoucher/" + m.OperatorID
	body := map[string]any{"url": target, "secret": m.Credentials["webhook_secret"], "events": []string{"order.payment_verified", "order.pins_loaded", "order.completed", "order.rejected", "order.refunded"}, "description": "Tokpath " + m.OperatorID}
	k := KVoucher{HTTP: s.driverTransport()}
	id := strings.TrimSpace(m.Credentials["webhook_id"])
	var err error
	if id == "" {
		// Older saves could register a webhook without retaining its ID.
		id, err = k.findWebhook(ctx, m, target)
		if err != nil {
			return m, err
		}
	}
	method, path := http.MethodPost, "/webhooks"
	if id != "" {
		body["is_active"] = true
		method, path = http.MethodPut, "/webhooks/"+url.PathEscape(id)
	}
	raw, err := k.order(ctx, m, method, path, body)
	if err != nil {
		return m, err
	}
	var saved struct {
		ID json.Number `json:"id"`
	}
	if json.Unmarshal(raw, &saved) != nil || (id == "" && saved.ID == "") {
		return m, ErrProvider
	}
	if id != "" && saved.ID != "" && saved.ID.String() != id {
		return m, ErrConflict
	}
	if id == "" {
		id = saved.ID.String()
	}
	m.Credentials["webhook_id"] = id
	return m, nil
}

func (k KVoucher) findWebhook(ctx context.Context, m Merchant, target string) (string, error) {
	type endpoint struct {
		ID  json.Number `json:"id"`
		URL string      `json:"url"`
	}
	for page := 1; page <= 10; page++ {
		raw, err := k.order(ctx, m, http.MethodGet, "/webhooks?page="+strconv.Itoa(page)+"&per_page=100", nil)
		if err != nil {
			return "", err
		}
		var rows []endpoint
		if json.Unmarshal(raw, &rows) != nil {
			var list struct {
				Webhooks []endpoint `json:"webhooks"`
				Items    []endpoint `json:"items"`
			}
			if json.Unmarshal(raw, &list) != nil || (list.Webhooks == nil && list.Items == nil) {
				return "", ErrProvider
			}
			rows = append(list.Webhooks, list.Items...)
		}
		for _, row := range rows {
			if row.URL == target {
				if row.ID == "" {
					return "", ErrProvider
				}
				return row.ID.String(), nil
			}
		}
		if len(rows) < 100 {
			return "", nil
		}
	}
	return "", ErrProvider
}

// ReceiveKVoucherWebhook matches the signature and original checkout within
// the operator's configured connections, including retired connections.
func (s *Service) ReceiveKVoucherWebhook(ctx context.Context, operator string, webhook Webhook) (Hint, error) {
	var merchantIDs []string
	if err := s.DB.WithContext(ctx).Table("payments_merchants").Where("operator_id=? AND driver='kvoucher'", operator).Pluck("id", &merchantIDs).Error; err != nil {
		return Hint{}, err
	}
	// Another connection may own this order. Keep the failure from a
	// matching signature even if a later connection has a different key.
	var matchedErr error
	var failure error = ErrNotConfigured
	for _, merchant := range merchantIDs {
		hint, err := s.ReceiveWebhook(ctx, merchant, webhook)
		switch {
		case err == nil:
			return hint, nil
		case errors.Is(err, ErrSignature):
			failure = ErrSignature
		case errors.Is(err, ErrNotConfigured):
			continue
		default:
			matchedErr = err
		}
	}
	if matchedErr != nil {
		return Hint{}, matchedErr
	}
	return Hint{}, failure
}
func (s *Service) driverTransport() *Transport {
	for _, d := range s.Drivers {
		if k, ok := d.(KVoucher); ok {
			return k.HTTP
		}
	}
	return nil
}

func (k KVoucher) sandbox(ctx context.Context, m Merchant) (bool, error) {
	raw, e := k.order(ctx, m, http.MethodGet, "/account", nil)
	if e != nil {
		return false, e
	}
	var account struct {
		Test *bool `json:"is_test_mode"`
	}
	if json.Unmarshal(raw, &account) != nil || account.Test == nil {
		return false, ErrProvider
	}
	return *account.Test, nil
}
func (k KVoucher) usdPerMYR(ctx context.Context, m Merchant) (ledger.Decimal, error) {
	origin, e := k.origin(m)
	if e != nil {
		return ledger.Decimal{}, e
	}
	raw, _, e := k.HTTP.do(ctx, http.MethodGet, origin+"/api/exchange-rates?base=MYR", nil, http.Header{"Accept": []string{"application/json"}, "User-Agent": []string{"Tokpath"}})
	if e != nil {
		return ledger.Decimal{}, e
	}
	var rates struct {
		Rates map[string]json.Number `json:"rates"`
	}
	if json.Unmarshal(raw, &rates) != nil || rates.Rates["USD"] == "" {
		return ledger.Decimal{}, ErrProvider
	}
	rate, e := ledger.ParseDecimal(rates.Rates["USD"].String())
	if e != nil || rate.Sign() <= 0 {
		return ledger.Decimal{}, ErrProvider
	}
	return rate, nil
}
func (k KVoucher) pins(ctx context.Context, m Merchant, reference, denomination string, quantity int) ([]map[string]any, error) {
	if found, e := k.redeemed(ctx, m, reference); e != nil || len(found) > 0 {
		return found, e
	}
	raw, e := k.order(ctx, m, http.MethodPost, "/stock/retrieve", map[string]any{"denomination": json.Number(denomination), "quantity": quantity, "reference": reference})
	if e != nil {
		if e == ErrProvider {
			return nil, ErrNotFinal
		}
		return nil, e
	}
	var out struct {
		Retrieved []map[string]any `json:"retrieved"`
	}
	if json.Unmarshal(raw, &out) != nil {
		return nil, ErrProvider
	}
	return out.Retrieved, nil
}
func (k KVoucher) redeemed(ctx context.Context, m Merchant, reference string) ([]map[string]any, error) {
	raw, e := k.order(ctx, m, http.MethodGet, "/stock/redeemed?page=1&per_page=100", nil)
	if e != nil {
		return nil, nil
	}
	var out struct {
		Items []map[string]any `json:"items"`
		Rows  []map[string]any `json:"redeemed"`
	}
	if json.Unmarshal(raw, &out) != nil {
		return nil, nil
	}
	rows := append(out.Items, out.Rows...)
	matched := []map[string]any{}
	for _, row := range rows {
		if ref, _ := row["reference"].(string); ref == reference {
			matched = append(matched, row)
		}
	}
	return matched, nil
}
func (k KVoucher) order(ctx context.Context, m Merchant, method, rel string, payload any) ([]byte, error) {
	base, e := k.HTTP.endpoint(m, kvoucherOfficialBase)
	if e != nil {
		return nil, e
	}
	var body []byte
	if payload != nil {
		body, e = json.Marshal(payload)
		if e != nil {
			return nil, ErrInvalid
		}
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	sum := sha256.Sum256([]byte(m.Credentials["kvoucher_api_secret"]))
	secretHash := hex.EncodeToString(sum[:])
	path := "/api/kv/merchant/v1" + rel
	mac := hmac.New(sha256.New, []byte(secretHash))
	mac.Write([]byte(ts + method + path + string(body)))
	headers := http.Header{"Accept": []string{"application/json"}, "Content-Type": []string{"application/json"}, "User-Agent": []string{"Tokpath"}, "X-API-Key": []string{m.Credentials["kvoucher_api_key"]}, "X-Timestamp": []string{ts}, "X-Signature": []string{hex.EncodeToString(mac.Sum(nil))}}
	raw, _, e := k.HTTP.do(ctx, method, base+rel, body, headers)
	if e != nil {
		return nil, e
	}
	var wrapped struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &wrapped) != nil || !wrapped.OK {
		return nil, ErrProvider
	}
	if len(wrapped.Data) == 0 || string(wrapped.Data) == "null" {
		return raw, nil
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(wrapped.Data, &object) != nil {
		return wrapped.Data, nil
	}
	for _, key := range []string{"order", "webhook", "payment"} {
		if object[key] != nil {
			return object[key], nil
		}
	}
	return wrapped.Data, nil
}
func (k KVoucher) origin(m Merchant) (string, error) {
	base, e := k.HTTP.endpoint(m, kvoucherOfficialBase)
	if e != nil {
		return "", e
	}
	u, e := url.Parse(base)
	if e != nil {
		return "", ErrInvalid
	}
	return u.Scheme + "://" + u.Host, nil
}

type gkashCheckout struct {
	Action string
	Fields map[string]string
	Money  *Money
}

func (k KVoucher) gkashCheckout(ctx context.Context, m Merchant, providerID string) (gkashCheckout, error) {
	raw, e := k.order(ctx, m, http.MethodPost, "/orders/"+url.PathEscape(providerID)+"/gkash-pay", nil)
	if e != nil {
		return gkashCheckout{}, e
	}
	return gkashForm(raw)
}

func gkashForm(raw []byte) (gkashCheckout, error) {
	var payment struct {
		Action string                     `json:"action"`
		Method string                     `json:"method"`
		Fields map[string]json.RawMessage `json:"fields"`
	}
	if json.Unmarshal(raw, &payment) != nil || payment.Action == "" || payment.Method != "POST" || len(payment.Fields) == 0 {
		return gkashCheckout{}, ErrProvider
	}
	fields := map[string]string{}
	for key, value := range payment.Fields {
		var text string
		if json.Unmarshal(value, &text) != nil {
			var number json.Number
			if json.Unmarshal(value, &number) != nil {
				return gkashCheckout{}, ErrProvider
			}
			text = number.String()
		}
		if text == "" {
			return gkashCheckout{}, ErrProvider
		}
		fields[key] = text
	}
	out := gkashCheckout{Action: payment.Action, Fields: fields}
	if fields["v_amount"] != "" && fields["v_currency"] != "" {
		amount, e := ledger.ParseDecimal(fields["v_amount"])
		if e != nil {
			return gkashCheckout{}, ErrProvider
		}
		out.Money = &Money{Currency: fields["v_currency"], Amount: amount}
	}
	return out, nil
}
func kvoucherSignature(secret string, body []byte, header string) bool {
	sum := sha256.Sum256([]byte(secret))
	mac := hmac.New(sha256.New, []byte(hex.EncodeToString(sum[:])))
	mac.Write(body)
	expect := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return subtle.ConstantTimeCompare([]byte(expect), []byte(strings.TrimSpace(header))) == 1
}
