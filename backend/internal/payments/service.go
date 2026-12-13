package payments

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"sort"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/paymentmethods"
	platformcrypto "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

//go:embed schema.sql
var schema string

//go:embed schema.sql zz_refund_executions.sql zz_refund_fact_bindings.sql zz_supported_assets.sql zz_refund_closures.sql zzz_receipt_valuations.sql zzzz_receipt_fact_recovery.sql zzzzz_native_settlement.sql zzzzzz_payment_quotes.sql zzzzzzz_shared_payment_methods.sql zzzzzzzz_method_catalog.sql zzzzzzzzz_method_capabilities.sql zzzzzzzzzz_simple_withdrawals.sql zzzzzzzzzzz_fx_refresh_interval.sql
//go:embed zzzzzzzzzzzz_order_payment_indexes.sql
//go:embed zzzzzzzzzzzzz_refund_callback_recovery.sql
//go:embed zzzzzzzzzzzzzz_kvoucher_checkout_claim.sql
//go:embed zzzzzzzzzzzzzzz_kvoucher_terminal_status.sql
//go:embed zzzzzzzzzzzzzzzz_kvoucher_review.sql
//go:embed zzzzzzzzzzzzzzzzz_order_receipt_verification.sql
//go:embed zzzzzzzzzzzzzzzzzz_kvoucher_order_no.sql
var migrationFS embed.FS

//go:embed zz_refund_executions.sql
var refundExecutionSchema string

//go:embed zz_refund_fact_bindings.sql
var refundFactBindingSchema string

//go:embed zz_supported_assets.sql
var supportedAssetSchema string

//go:embed zz_refund_closures.sql
var refundClosureSchema string

//go:embed zzz_receipt_valuations.sql
var receiptValuationSchema string

//go:embed zzzz_receipt_fact_recovery.sql
var receiptRecoverySchema string

//go:embed zzzzz_native_settlement.sql
var nativeSettlementSchema string

//go:embed zzzzzz_payment_quotes.sql
var paymentQuoteSchema string

//go:embed zzzzzzz_shared_payment_methods.sql
var sharedMethodsSchema string

//go:embed zzzzzzzz_method_catalog.sql
var methodCatalogSchema string

//go:embed zzzzzzzzz_method_capabilities.sql
var methodCapabilitiesSchema string

//go:embed zzzzzzzzzz_simple_withdrawals.sql
var simpleWithdrawalsSchema string

//go:embed zzzzzzzzzzz_fx_refresh_interval.sql
var fxRefreshIntervalSchema string

//go:embed zzzzzzzzzzzz_order_payment_indexes.sql
var orderPaymentIndexesSchema string

//go:embed zzzzzzzzzzzzz_refund_callback_recovery.sql
var refundCallbackRecoverySchema string

//go:embed zzzzzzzzzzzzzz_kvoucher_checkout_claim.sql
var kvoucherCheckoutClaimSchema string

//go:embed zzzzzzzzzzzzzzz_kvoucher_terminal_status.sql
var kvoucherTerminalSchema string

//go:embed zzzzzzzzzzzzzzzz_kvoucher_review.sql
var kvoucherReviewSchema string

//go:embed zzzzzzzzzzzzzzzzz_order_receipt_verification.sql
var receiptVerificationSchema string

//go:embed zzzzzzzzzzzzzzzzzz_kvoucher_order_no.sql
var kvoucherOrderNoSchema string

func Migrations() (string, fs.FS) { return "payments", migrationFS }

func Schema() string {
	return schema + "\n" + refundExecutionSchema + "\n" + refundFactBindingSchema + "\n" + supportedAssetSchema + "\n" + refundClosureSchema + "\n" + receiptValuationSchema + "\n" + receiptRecoverySchema + "\n" + nativeSettlementSchema + "\n" + paymentQuoteSchema + "\n" + sharedMethodsSchema + "\n" + methodCatalogSchema + "\n" + methodCapabilitiesSchema + "\n" + simpleWithdrawalsSchema + "\n" + fxRefreshIntervalSchema + "\n" + orderPaymentIndexesSchema + "\n" + refundCallbackRecoverySchema + "\n" + kvoucherCheckoutClaimSchema + "\n" + kvoucherTerminalSchema + "\n" + kvoucherReviewSchema + "\n" + receiptVerificationSchema + "\n" + kvoucherOrderNoSchema
}

type Authorizer interface {
	RequirePermission(context.Context, *gorm.DB, string, string, string) error
}
type ReceiptSink interface {
	RecordVerifiedReceipt(context.Context, *gorm.DB, Merchant, Order, Fact, MoneyValue) (string, error)
}
type CheckoutAcceptance interface {
	RequireOpenCheckout(context.Context, *gorm.DB, Order) error
}
type PaymentClosureSink interface {
	CloseUnpaidOrderAfterPayment(context.Context, *gorm.DB, Order) error
}
type ReceiptFeeSink interface {
	ConfirmVerifiedReceiptFee(context.Context, *gorm.DB, string, Fact) error
}
type ReceiptCorrectionSink interface {
	ConfirmVerifiedPaymentTime(context.Context, *gorm.DB, string, Fact) error
}
type ReceiptObservationSink interface {
	ConfirmVerifiedReceiptObservation(context.Context, *gorm.DB, string, time.Time, Fact) error
}
type ReceiptReadinessSink interface {
	ConfirmVerifiedReceiptReadiness(context.Context, *gorm.DB, string, Fact) error
}
type RefundApproval interface {
	RequireApprovedRefund(context.Context, *gorm.DB, string, Refund) error
}
type Service struct {
	FXTransport    *Transport
	FXBaseURL      string
	DB             *gorm.DB
	EncryptionKey  string
	Authorize      Authorizer
	Drivers        map[string]Driver
	Sink           ReceiptSink
	RefundApproval RefundApproval
	RefundSink     RefundFactSink
}

func NewService(db *gorm.DB, key string, auth Authorizer, http *Transport, sink ReceiptSink) *Service {
	return &Service{FXTransport: http, DB: db, EncryptionKey: key, Authorize: auth, Drivers: map[string]Driver{"stripe": Stripe{http}, "alipay": Alipay{http}, "wechat": Wechat{http}, "manual": Manual{}, "kvoucher": KVoucher{http}}, Sink: sink}
}

// WithDB returns a service bound to the supplied database handle.
func (s Service) WithDB(db *gorm.DB) *Service {
	s.DB = db
	return &s
}

type MerchantView struct {
	Merchant
	MissingFields []string `json:"missing_fields"`
	FieldsSet     []string `json:"fields_set"`
}
type merchantRow struct {
	ID, OperatorID, Driver string
	Definition             []byte
	CredentialsCiphertext  string
	Enabled                bool
	Version                uint64
}

func (s *Service) SaveMerchant(ctx context.Context, actor string, m Merchant, expected uint64) (MerchantView, error) {
	if s.Authorize == nil || s.EncryptionKey == "" || m.ID == "" || m.OperatorID == "" {
		return MerchantView{}, ErrForbidden
	}
	if m.PaymentMethodID == "" {
		m.PaymentMethodID = m.ID
	}
	d, ok := s.Drivers[m.Driver]
	if !ok {
		return MerchantView{}, ErrUnsupported
	}
	view := MerchantView{Merchant: m}
	e := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := s.Authorize.RequirePermission(ctx, tx, actor, m.OperatorID, "payments.manage"); e != nil {
			return e
		}
		view = MerchantView{Merchant: m, MissingFields: d.Validate(m)}
		for k, v := range m.Credentials {
			if v != "" {
				view.FieldsSet = append(view.FieldsSet, k)
			}
		}
		sort.Strings(view.FieldsSet)
		if m.Enabled && len(view.MissingFields) > 0 {
			return ErrNotConfigured
		}
		if _, e := paymentmethods.Current(ctx, tx, m.OperatorID, m.PaymentMethodID); errors.Is(e, gorm.ErrRecordNotFound) {
			if _, e = paymentmethods.Save(ctx, tx, paymentmethods.Rule{CreatedBy: actor, MethodID: m.PaymentMethodID, OperatorID: m.OperatorID, Name: m.Driver, Collection: true}, 0); e != nil {
				return e
			}
		} else if e != nil {
			return e
		}
		m.Version = expected + 1
		view.Version = m.Version
		raw, e := json.Marshal(m)
		if e != nil {
			return e
		}
		secret, e := json.Marshal(m.Credentials)
		if e != nil {
			return e
		}
		cipher, e := platformcrypto.Seal(s.EncryptionKey, string(secret))
		if e != nil {
			return e
		}
		fields := map[string]any{"id": m.ID, "operator_id": m.OperatorID, "payment_method_id": m.PaymentMethodID, "driver": m.Driver, "definition": string(raw), "credentials_ciphertext": cipher, "enabled": m.Enabled, "version": m.Version}
		if expected > 0 {
			var previous merchantRow
			if e := tx.Table("payments_merchants").Where("id=? AND operator_id=?", m.ID, m.OperatorID).Take(&previous).Error; e != nil {
				return e
			}
			old, e := s.openMerchant(previous)
			if e != nil {
				return e
			}
			if methodIdentity(old) != m.PaymentMethodID {
				return ErrForbidden
			}
			for _, key := range []string{"app_id", "seller_id", "mch_id", "account_id", "recipient_reference"} {
				if old.Credentials[key] != m.Credentials[key] {
					return ErrForbidden
				}
			}
		}
		if e := tx.Table("payments_merchant_versions").Create(map[string]any{"merchant_id": m.ID, "version": m.Version, "operator_id": m.OperatorID, "definition": string(raw), "credentials_ciphertext": cipher, "created_at": time.Now().UTC()}).Error; e != nil {
			return e
		}
		if expected == 0 {
			return tx.Table("payments_merchants").Create(fields).Error
		}
		delete(fields, "id")
		delete(fields, "operator_id")
		delete(fields, "driver")
		result := tx.Table("payments_merchants").Where("id=? AND operator_id=? AND driver=? AND version=?", m.ID, m.OperatorID, m.Driver, expected).Updates(fields)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrConflict
		}
		return nil
	})
	return view, e
}
func (s *Service) Merchant(ctx context.Context, operator, id string) (Merchant, error) {
	var row merchantRow
	if e := s.DB.WithContext(ctx).Table("payments_merchants").Where("id=? AND operator_id=?", id, operator).Take(&row).Error; e != nil {
		return Merchant{}, e
	}
	return s.openMerchant(row)
}
func (s *Service) merchantByID(ctx context.Context, id string) (Merchant, error) {
	var row merchantRow
	if e := s.DB.WithContext(ctx).Table("payments_merchants").Where("id=?", id).Take(&row).Error; e != nil {
		return Merchant{}, e
	}
	return s.openMerchant(row)
}
func (s *Service) openMerchant(row merchantRow) (Merchant, error) {
	var m Merchant
	if json.Unmarshal(row.Definition, &m) != nil {
		return m, ErrInvalid
	}
	plain, e := platformcrypto.Open(s.EncryptionKey, row.CredentialsCiphertext)
	if e != nil {
		return m, ErrNotConfigured
	}
	if json.Unmarshal([]byte(plain), &m.Credentials) != nil {
		return m, ErrNotConfigured
	}
	return m, nil
}
func (s *Service) seal(value any) (string, error) {
	raw, e := json.Marshal(value)
	if e != nil {
		return "", e
	}
	return platformcrypto.Seal(s.EncryptionKey, string(raw))
}
func (s *Service) open(raw string, value any) error {
	plain, e := platformcrypto.Open(s.EncryptionKey, raw)
	if e != nil {
		return ErrNotConfigured
	}
	if json.Unmarshal([]byte(plain), value) != nil {
		return ErrInvalid
	}
	return nil
}
func fingerprint(value any) string {
	raw, _ := json.Marshal(value)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

type intentRow struct {
	MerchantID, OrderID, OperatorID, Fingerprint, State, OrderCiphertext, CheckoutCiphertext, ProviderID string
	CreatedAt, UpdatedAt                                                                                 time.Time
	CheckoutClaimedAt, CheckoutIssueUntil                                                                *time.Time
	CheckoutGeneration                                                                                   int64
	KVoucherOrderNo                                                                                      string `gorm:"column:kvoucher_order_no"`
	KVoucherTerminalStatus                                                                               string `gorm:"column:kvoucher_terminal_status"`
	KVoucherPaymentObserved                                                                              bool   `gorm:"column:kvoucher_payment_observed"`
}

// Create durably claims the logical operation before contacting the provider.
// A timeout/crash stays outcome_unknown; duplicate callers cannot blindly create
// another payment. Verified callbacks or explicit provider lookup reconcile it.
func (s *Service) Create(ctx context.Context, operator, merchant string, o Order) (Checkout, error) {
	if o.ContextKind != "" {
		return Checkout{}, ErrInvalid
	}
	m, e := s.Merchant(ctx, operator, merchant)
	if e != nil {
		return Checkout{}, e
	}
	d, ok := s.Drivers[m.Driver]
	if !ok {
		return Checkout{}, ErrUnsupported
	}
	if e = ready(m, d); e != nil {
		return Checkout{}, e
	}
	if o.Validate(m) != nil {
		return Checkout{}, ErrInvalid
	}
	settings, e := ledger.RequireMonetary(ctx, s.DB)
	if e != nil {
		return Checkout{}, e
	}
	if o.Settlement().Currency != settings.Currency {
		return Checkout{}, ErrConflict
	}
	if supported, _ := SettlementSupport(m, settings.Currency); !supported {
		return Checkout{}, ErrUnsupported
	}
	if o.Money.Currency != merchantCurrency(m, settings.Currency) {
		return Checkout{}, ErrInvalid
	}
	o.PaymentDriver = m.Driver
	hash := fingerprint(struct {
		Order                      Order
		PaymentMethod, CustomerRef string
	}{o, o.PaymentMethod, o.CustomerRef})
	var exists int64
	if e = s.DB.WithContext(ctx).Table("payments_intents").Where("merchant_id=? AND order_id=?", merchant, o.ID).Count(&exists).Error; e != nil {
		return Checkout{}, e
	}
	var quoteErr error
	if exists == 0 {
		var quoted Order
		quoted, quoteErr = s.addCollectionFee(ctx, m, o)
		if quoteErr == nil {
			quoted, quoteErr = s.preparePaymentQuote(ctx, m, quoted)
		}
		if quoteErr == nil {
			o = quoted
		}
	}
	fresh := false
	var saved intentRow
	e = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if domain, ok := s.Sink.(CheckoutAcceptance); ok {
			if e := LockOrderPayment(tx, o.ID); e != nil {
				return e
			}
			if e := domain.RequireOpenCheckout(ctx, tx, o); e != nil {
				return e
			}
		}
		if e := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", merchant+":"+o.ID).Error; e != nil {
			return e
		}
		q := tx.Table("payments_intents").Where("merchant_id=? AND order_id=?", merchant, o.ID).Limit(1).Find(&saved)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected > 0 {
			if saved.OperatorID != operator || saved.Fingerprint != hash {
				return ErrConflict
			}
			return nil
		}
		now, e := databaseTime(ctx, tx)
		if e != nil {
			return e
		}
		if !now.Before(o.ExpiresAt) || o.AcceptedAt.After(now.Add(30*time.Second)) {
			return ErrInvalid
		}
		cipher, e := s.seal(o)
		if e != nil {
			return e
		}
		fresh = true
		return tx.Table("payments_intents").Create(map[string]any{"merchant_id": merchant, "order_id": o.ID, "operator_id": operator, "fingerprint": hash, "state": "executing", "order_ciphertext": cipher, "created_at": now, "updated_at": now}).Error
	})
	if e != nil {
		return Checkout{}, e
	}
	if !fresh {
		if saved.State == "verified" {
			return Checkout{ProviderID: saved.ProviderID, State: "verified"}, nil
		}
		if saved.State == "closed" {
			return Checkout{ProviderID: saved.ProviderID, State: "closed"}, ErrPaymentClosed
		}
		if saved.State == "failed" {
			return Checkout{ProviderID: saved.ProviderID, State: "failed"}, ErrProvider
		}
		if saved.State == "created" && saved.CheckoutCiphertext != "" {
			var checkout Checkout
			e = s.open(saved.CheckoutCiphertext, &checkout)
			if m.Driver == "kvoucher" {
				checkout = checkout.withoutForm()
			}
			return checkout, e
		}
		return Checkout{}, ErrOutcomeUnknown
	}
	var checkout Checkout
	callErr := quoteErr
	if callErr == nil {
		if k, ok := d.(KVoucher); ok {
			checkout, callErr = k.create(ctx, m, o, func(partial Checkout, orderNo string) error {
				return s.saveKVoucherOrder(ctx, o, partial, orderNo)
			})
		} else {
			checkout, callErr = d.Create(ctx, m, o)
		}
	}
	// Provider checkout includes its own payer charges and may convert currency.
	// The submitted order amount is not a promise of the final checkout amount.
	if checkout.PayMoney != nil && checkout.PayMoney.Validate() != nil {
		checkout, callErr = checkoutMismatch(ctx, m.Driver, o, checkout.ProviderID, checkout.PayMoney)
	}
	checkout.PaymentQuote = o.PaymentQuote
	checkout.FeeQuote = o.FeeQuote
	if checkout.PayMoney == nil && o.Money.Amount.Sign() > 0 {
		payment := o.Money
		checkout.PayMoney = &payment
	}

	if checkout.SettlementMoney == nil {
		settlement := o.Settlement()
		checkout.SettlementMoney = &settlement
	}
	state := "created"
	if callErr != nil {
		state = "outcome_unknown"
		// A quote failure happens before any payment creation attempt. Record
		// that proof so the customer can cancel or choose another method.
		if quoteErr != nil || errors.Is(callErr, ErrUnsupported) || errors.Is(callErr, ErrInvalid) || errors.Is(callErr, ErrProvider) || errors.Is(callErr, ErrNotConfigured) || errors.Is(callErr, ErrForbidden) {
			state = "failed"
		}
	}
	orderCipher, sealErr := s.seal(o)
	if sealErr != nil {
		return Checkout{}, sealErr
	}
	cipher, sealErr := s.seal(storedCheckout{Checkout: checkout, KVoucherSingleUse: m.Driver == "kvoucher" && callErr == nil,
		KVoucherFormPending: m.Driver == "kvoucher" && checkout.ProviderID != "" && errors.Is(callErr, ErrOutcomeUnknown)})
	if sealErr != nil {
		return Checkout{}, sealErr
	}
	if m.Driver == "kvoucher" {
		checkout = checkout.withoutForm()
	}
	persistCtx, cancelPersist := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancelPersist()
	update := s.DB.WithContext(persistCtx).Table("payments_intents").Where("merchant_id=? AND order_id=? AND state='executing'", merchant, o.ID).Updates(map[string]any{"state": state, "order_ciphertext": orderCipher, "checkout_ciphertext": cipher, "provider_id": checkout.ProviderID, "updated_at": time.Now().UTC()})
	if update.Error != nil {
		return checkout, ErrOutcomeUnknown
	}
	if update.RowsAffected == 0 {
		intent, err := s.PaymentIntent(persistCtx, operator, merchant, o.ID)
		if err == nil {
			switch intent.State {
			case "closed":
				return Checkout{ProviderID: intent.ProviderID, State: "closed"}, ErrPaymentClosed
			case "verified":
				return Checkout{ProviderID: intent.ProviderID, State: "verified"}, nil
			}
		}
		return Checkout{}, ErrOutcomeUnknown
	}
	return checkout, callErr
}
func (s *Service) loadOrder(ctx context.Context, m Merchant, id string) (Order, error) {
	var row intentRow
	if e := s.DB.WithContext(ctx).Table("payments_intents").Where("merchant_id=? AND order_id=? AND operator_id=?", m.ID, id, m.OperatorID).Take(&row).Error; e != nil {
		return Order{}, e
	}
	var o Order
	if e := s.open(row.OrderCiphertext, &o); e != nil {
		return o, e
	}
	o.ProviderID = row.ProviderID
	o.kvoucherOrderNo = row.KVoucherOrderNo
	if m.Driver == "kvoucher" && row.CheckoutCiphertext != "" {
		var c storedCheckout
		if err := s.open(row.CheckoutCiphertext, &c); err != nil {
			return o, err
		}
		if c.ProviderID == o.ProviderID && c.KVoucherSingleUse && !c.KVoucherFormPending && len(c.FormFields) > 0 {
			o.kvoucherCheckoutTotal = c.PayMoney
		}
	}
	return o, nil
}

// ReceiveWebhook authenticates first, then records a durable minimal hint. It
// does not require the provider query to succeed in the HTTP callback window.
func (s *Service) ReceiveWebhook(ctx context.Context, merchant string, w Webhook) (Hint, error) {
	m, e := s.merchantByID(ctx, merchant)
	if e != nil {
		return Hint{}, e
	}
	d := s.Drivers[m.Driver]
	if d == nil {
		return Hint{}, ErrUnsupported
	}
	hint, e := d.VerifyWebhook(ctx, m, w)
	if e != nil && m.Driver == "kvoucher" {
		return Hint{}, e
	}
	if e != nil || !hint.SignatureVerified {
		return Hint{}, ErrSignature
	}
	if hint.Kind == "test" {
		return hint, nil
	}
	if m.Driver == "kvoucher" && hint.ReferenceID != "" {
		if e = s.resolveKVoucherWebhook(ctx, m, &hint); e != nil {
			return Hint{}, e
		}
	}
	if hint.OrderID == "" {
		return Hint{}, ErrInvalid
	}
	order, e := s.loadOrder(ctx, m, hint.OrderID)
	if e != nil {
		return Hint{}, e
	}
	// An unmatched KVoucher hint must not block expiry or trigger a review.
	if m.Driver == "kvoucher" && order.ProviderID != "" && order.ProviderID != hint.ProviderID {
		return Hint{}, ErrConflict
	}
	if w.ReceivedAt.IsZero() {
		w.ReceivedAt = time.Now().UTC()
	}
	hash := fingerprint(json.RawMessage(w.Body))
	raw, _ := json.Marshal(hint)
	e = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if hint.Kind == "receipt" || hint.PaymentObserved {
			if err := LockOrderPayment(tx, hint.OrderID); err != nil {
				return err
			}
		}
		receivedAt := w.ReceivedAt
		if m.Driver == "kvoucher" && hint.PaymentObserved {
			var err error
			receivedAt, err = databaseTime(ctx, tx)
			if err != nil {
				return err
			}
		}
		fields := map[string]any{"merchant_id": m.ID, "event_id": hint.EventID, "body_digest": hash, "hint": string(raw), "state": "pending", "received_at": receivedAt}
		result := tx.Table("payments_webhook_inbox").Clauses(clause.OnConflict{DoNothing: true}).Create(fields)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 0 {
			var old struct{ BodyDigest string }
			if e := tx.Table("payments_webhook_inbox").Where("merchant_id=? AND event_id=?", m.ID, hint.EventID).Take(&old).Error; e != nil {
				return e
			}
			if old.BodyDigest != hash {
				return ErrConflict
			}
		}
		return nil
	})
	return hint, e
}
func (s *Service) Reconcile(ctx context.Context, operator, merchant, orderID string) (Fact, error) {
	_, fact, err := s.reconcile(ctx, operator, merchant, orderID)
	return fact, err
}

// ReconcileKVoucher checks the original payment and returns the deadline that
// was saved with its checkout, including attempts replaced by another method.
func (s *Service) ReconcileKVoucher(ctx context.Context, operator, merchant, orderID string) (time.Time, error) {
	order, _, err := s.reconcile(ctx, operator, merchant, orderID)
	return kvoucherCheckoutDeadline(order), err
}

func (s *Service) reconcile(ctx context.Context, operator, merchant, orderID string) (Order, Fact, error) {
	m, e := s.Merchant(ctx, operator, merchant)
	if e != nil {
		return Order{}, Fact{}, e
	}
	o, e := s.loadOrder(ctx, m, orderID)
	if e != nil {
		return Order{}, Fact{}, e
	}
	m, e = s.historicalMerchant(ctx, m, o)
	if e != nil {
		return o, Fact{}, e
	}
	d := s.Drivers[m.Driver]
	if d == nil {
		return o, Fact{}, ErrUnsupported
	}
	fact, e := s.withKVoucherLookup(ctx, m, o, func(s *Service) (Fact, error) {
		fact, err := s.lookupPayment(ctx, d, m, o)
		if err != nil {
			return Fact{}, s.recordLookupOutcome(ctx, m, o, err)
		}
		return fact, s.RecordFact(ctx, m, o, fact)
	})
	return o, fact, e
}

func (s *Service) recordLookupOutcome(ctx context.Context, m Merchant, o Order, lookupErr error) error {
	if m.Driver == "kvoucher" && errors.Is(lookupErr, ErrUnpaid) {
		if err := s.recoverKVoucherCheckout(ctx, m, o); err != nil {
			return err
		}
	}
	if errors.Is(lookupErr, ErrPaymentClosed) {
		if err := s.recordClosedPayment(ctx, m, o); err != nil {
			return err
		}
	}
	var terminal kvoucherTerminalStatus
	if m.Driver == "kvoucher" && errors.As(lookupErr, &terminal) {
		closed, err := s.recordKVoucherTerminal(ctx, m, o, terminal)
		if err != nil {
			return err
		}
		if closed {
			return ErrPaymentClosed
		}
	}
	return lookupErr
}

func (s *Service) recordClosedPayment(ctx context.Context, m Merchant, o Order) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := s.lockReceiptAcceptance(ctx, tx, m.OperatorID, o.ID); err != nil {
			return err
		}
		claimed, err := hasReceiptClaim(ctx, tx, m.ID, o.ID)
		if err != nil {
			return err
		}
		if claimed {
			return ErrConflict
		}
		_, err = s.closeUnpaidPaymentTx(ctx, tx, m, o)
		return err
	})
}

func hasReceiptClaim(ctx context.Context, tx *gorm.DB, merchant, order string) (bool, error) {
	var found bool
	err := tx.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM payments_verified_facts
 WHERE merchant_id=? AND order_id=? AND kind='receipt') OR EXISTS (SELECT 1 FROM payments_webhook_inbox
		WHERE merchant_id=? AND hint->>'order_id'=? AND (hint->>'kind'='receipt' OR hint->>'payment_observed'='true'))`, merchant, order, merchant, order).Scan(&found).Error
	return found, err
}

// The provider checks and domain closure are serialized with receipt ingress for the original order.
func (s *Service) closeUnpaidPaymentTx(ctx context.Context, tx *gorm.DB, m Merchant, o Order) (bool, error) {
	q := tx.Table("payments_intents").Where("merchant_id=? AND operator_id=? AND order_id=?", m.ID, m.OperatorID, o.ID).
		Where("state IN ('executing','outcome_unknown','created','closed') AND (COALESCE(provider_id,'')='' OR provider_id=?)", o.ProviderID)
	if m.Driver == "kvoucher" {
		q = q.Where("NOT kvoucher_payment_observed AND kvoucher_terminal_status IN ('expired','rejected')")
	}
	result := q.Updates(map[string]any{"state": "closed", "provider_id": o.ProviderID, "updated_at": gorm.Expr("clock_timestamp()")})
	if result.Error != nil {
		return false, result.Error
	}
	if result.RowsAffected == 0 {
		if m.Driver != "kvoucher" {
			return false, ErrConflict
		}
		return false, nil
	}
	if sink, ok := s.Sink.(PaymentClosureSink); ok {
		return true, sink.CloseUnpaidOrderAfterPayment(ctx, tx, o)
	}
	return true, nil
}
func (s *Service) ProcessInbox(ctx context.Context, merchant, eventID string) (Fact, error) {
	m, e := s.merchantByID(ctx, merchant)
	if e != nil {
		return Fact{}, e
	}
	var inbox struct {
		Hint       []byte
		State      string
		ReceivedAt time.Time
	}
	if e = s.DB.WithContext(ctx).Table("payments_webhook_inbox").Where("merchant_id=? AND event_id=?", merchant, eventID).Take(&inbox).Error; e != nil {
		return Fact{}, e
	}
	if inbox.State == "processed" {
		return Fact{}, nil
	}
	var hint Hint
	if json.Unmarshal(inbox.Hint, &hint) != nil {
		return Fact{}, ErrUnsupported
	}
	if hint.Kind == "refund" {
		id := hint.ReferenceID
		if id == "" {
			var row struct{ RefundID string }
			if e := s.DB.WithContext(ctx).Table("payments_refund_intents").Where("merchant_id=? AND order_id=? AND provider_id=?", m.ID, hint.OrderID, hint.ProviderID).Take(&row).Error; e != nil {
				return Fact{}, e
			}
			id = row.RefundID
		}
		result, e := s.QueryRefund(ctx, m.OperatorID, m.ID, id)
		if e != nil {
			return Fact{}, e
		}
		if result.Fact == nil {
			switch result.State {
			case "closed", "failed", "cancelled", "canceled":
				if result.ProviderID == "" || result.ProviderID != hint.ProviderID {
					return Fact{}, ErrConflict
				}
				return Fact{}, s.finishPaymentInbox(ctx, merchant, eventID)
			}
			return Fact{}, ErrNotFinal
		}
		if result.Fact.ProviderID != hint.ProviderID {
			return Fact{}, ErrConflict
		}
		return *result.Fact, s.finishPaymentInbox(ctx, merchant, eventID)
	}
	if hint.Kind != "receipt" && hint.Kind != "payment_closed" && (m.Driver != "kvoucher" || hint.Kind != "kvoucher_terminal") {
		return Fact{}, ErrUnsupported
	}
	o, e := s.loadOrder(ctx, m, hint.OrderID)
	if e != nil {
		return Fact{}, e
	}
	if o.ProviderID == "" {
		o.ProviderID = hint.ProviderID
	}
	if (hint.Kind == "payment_closed" || m.Driver == "kvoucher") && o.ProviderID != hint.ProviderID {
		return Fact{}, ErrConflict
	}
	m, e = s.historicalMerchant(ctx, m, o)
	if e != nil {
		return Fact{}, e
	}
	d := s.Drivers[m.Driver]
	if d == nil {
		return Fact{}, ErrUnsupported
	}
	return s.withKVoucherLookup(ctx, m, o, func(s *Service) (Fact, error) {
		// Only authenticated inbox events may authorize a voucherless checkout.
		if m.Driver == "kvoucher" && hint.Kind == "receipt" && hint.Final && hint.PaymentObserved &&
			hint.EventID == eventID && hint.ReferenceID != "" && hint.ReferenceID == o.kvoucherOrderNo {
			o.kvoucherVerification = hint.KVoucherVerification
		}
		return s.processPaymentHint(ctx, d, m, o, hint, inbox.ReceivedAt)
	})
}

func (s *Service) processPaymentHint(ctx context.Context, d Driver, m Merchant, o Order, hint Hint, receivedAt time.Time) (Fact, error) {
	if hint.Kind == "kvoucher_terminal" {
		return Fact{}, s.processKVoucherTerminalHint(ctx, d, m, o, hint.EventID)
	}
	fact, e := s.lookupPayment(ctx, d, m, o)
	if errors.Is(e, ErrPaymentClosed) && hint.Kind == "payment_closed" {
		if e = s.recordClosedPayment(ctx, m, o); e != nil {
			return Fact{}, e
		}
		return Fact{}, s.finishPaymentInbox(ctx, m.ID, hint.EventID)
	}
	if e != nil {
		if m.Driver == "kvoucher" {
			e = s.recordLookupOutcome(ctx, m, o, e)
			var terminal kvoucherTerminalStatus
			if errors.As(e, &terminal) {
				// The signed hint and the channel's terminal status are both
				// retained for review. New events and manual queries still run.
				return Fact{}, s.finishPaymentInbox(ctx, m.ID, hint.EventID)
			}
		}
		return Fact{}, e
	}
	if hint.Kind == "payment_closed" {
		return Fact{}, ErrConflict
	}
	if fact.ProviderID != hint.ProviderID {
		return Fact{}, ErrConflict
	}
	if fact.OccurredAt == nil && hint.OccurredAt != nil {
		fact.OccurredAt = hint.OccurredAt
		fact.Evidence, _ = json.Marshal(map[string]any{"query": fact.Evidence, "authenticated_event": map[string]any{"event_id": hint.EventID, "occurred_at": hint.OccurredAt, "signature_verified": true}})
	}
	if hint.Final && receivedAt.Before(fact.ObservedAt) {
		fact.ObservedAt = receivedAt
		if m.Driver == "kvoucher" && hint.PaymentObserved && (fact.verifiedObservation.IsZero() || receivedAt.Before(fact.verifiedObservation)) {
			fact.verifiedObservation = receivedAt
			fact.Evidence, _ = json.Marshal(map[string]any{"query": fact.Evidence, "authenticated_event": map[string]any{"event_id": hint.EventID, "received_at": receivedAt, "signature_verified": true}})
		}
	}
	e = s.RecordFact(ctx, m, o, fact)
	if e != nil {
		return fact, e
	}
	return fact, s.finishPaymentInbox(ctx, m.ID, hint.EventID)
}

func (s *Service) finishPaymentInbox(ctx context.Context, merchant, eventID string) error {
	return s.DB.WithContext(ctx).Table("payments_webhook_inbox").Where("merchant_id=? AND event_id=?", merchant, eventID).
		Updates(map[string]any{"state": "processed", "processed_at": gorm.Expr("clock_timestamp()"), "error_code": nil, "lease_until": nil, "exhausted_at": nil}).Error
}
func (s *Service) RecordFact(ctx context.Context, m Merchant, o Order, incoming Fact) error {
	if !incoming.Verified() || incoming.MerchantID != m.ID || incoming.OperatorID != m.OperatorID || incoming.OrderID != o.ID || o.Validate(m) != nil {
		return ErrInvalid
	}
	if incoming.Kind != "receipt" && (incoming.Kind != "refund" || incoming.ExecutionValue == nil || !incoming.ExecutionValue.Amount.Valid() || incoming.ExecutionValue.Currency != o.Settlement().Currency) {
		return ErrInvalid
	}
	hash := fingerprint(struct {
		Kind, Operator, Merchant, Order, Provider string
		Money                                     Money
	}{incoming.Kind, incoming.OperatorID, incoming.MerchantID, incoming.OrderID, incoming.ProviderID, incoming.Money})
	var pendingErr error
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if incoming.Kind == "receipt" {
			if e := s.lockReceiptAcceptance(ctx, tx, m.OperatorID, o.ID); e != nil {
				return e
			}
		}
		if e := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", incoming.ID).Error; e != nil {
			return e
		}
		var row receiptFactRow
		q := tx.Table("payments_verified_facts").Where("id=?", incoming.ID).Limit(1).Find(&row)
		if q.Error != nil {
			return q.Error
		}
		f := incoming
		if q.RowsAffected > 0 {
			if row.Fingerprint != hash {
				return ErrConflict
			}
			// Decode into fresh storage. A shallow copy of incoming shares its
			// RawMessage backing array; JSONB normalization can expand evidence
			// and otherwise overwrite the caller's shorter JSON value on replay.
			var stored Fact
			if json.Unmarshal(row.Fact, &stored) != nil {
				return ErrInvalid
			}
			f = stored
			f.proof = true
			f.FirstVerifiedAt = row.FirstVerifiedAt
			f.AllocationReadyAt = row.AllocationReadyAt
			observedAt := recordFactObservation(o, incoming, f.ObservedAt)
			if observedAt.Before(f.ObservedAt) && f.OccurredAt == nil {
				previous := f.ObservedAt
				f.ObservedAt, f.Evidence = observedAt, incoming.Evidence
				raw, _ := json.Marshal(f)
				if e := tx.Table("payments_verified_facts").Where("id=?", f.ID).Updates(map[string]any{"observed_at": observedAt, "fact": string(raw)}).Error; e != nil {
					return e
				}
				if row.ReceiptID != "" {
					if sink, ok := s.Sink.(ReceiptObservationSink); ok {
						if e := sink.ConfirmVerifiedReceiptObservation(ctx, tx, row.ReceiptID, previous, f); e != nil {
							return e
						}
					}
				}
			}
			if incoming.ExecutionValue != nil && f.ExecutionValue == nil && row.ValuationVersion == 0 {
				if _, reason := receiptExecutionValue(o, incoming); reason != "" {
					return ErrInvalid
				}
				f.ExecutionValue = incoming.ExecutionValue
				f.Evidence = incoming.Evidence
				raw, _ := json.Marshal(f)
				if e := tx.Table("payments_verified_facts").Where("id=?", f.ID).Update("fact", string(raw)).Error; e != nil {
					return e
				}
			}
			if f.OccurredAt == nil && incoming.OccurredAt != nil {
				f.OccurredAt = incoming.OccurredAt
				f.Evidence = incoming.Evidence
				raw, _ := json.Marshal(f)
				if e := tx.Table("payments_verified_facts").Where("id=?", f.ID).Update("fact", string(raw)).Error; e != nil {
					return e
				}
				if row.ReceiptID != "" {
					if corrector, ok := s.Sink.(ReceiptCorrectionSink); ok {
						if e := corrector.ConfirmVerifiedPaymentTime(ctx, tx, row.ReceiptID, f); e != nil {
							return e
						}
					}
				}
			}
			if incoming.MerchantFee != nil || incoming.MerchantNet != nil {
				if incoming.MerchantFee != nil && f.MerchantFee != nil && (f.MerchantFee.Currency != incoming.MerchantFee.Currency || f.MerchantFee.Amount.Cmp(incoming.MerchantFee.Amount) != 0) {
					return ErrConflict
				}
				if incoming.MerchantFee != nil {
					f.MerchantFee = incoming.MerchantFee
				}
				if incoming.MerchantNet != nil {
					if f.MerchantNet != nil && (f.MerchantNet.Currency != incoming.MerchantNet.Currency || f.MerchantNet.Amount.Cmp(incoming.MerchantNet.Amount) != 0) {
						return ErrConflict
					}
					f.MerchantNet = incoming.MerchantNet
				}
				if f.Driver != "kvoucher" {
					f.Evidence = incoming.Evidence
				}
				raw, _ := json.Marshal(f)
				if e := tx.Table("payments_verified_facts").Where("id=?", f.ID).Update("fact", string(raw)).Error; e != nil {
					return e
				}
				if row.ReceiptID != "" {
					if sink, ok := s.Sink.(ReceiptFeeSink); ok {
						if e := sink.ConfirmVerifiedReceiptFee(ctx, tx, row.ReceiptID, f); e != nil {
							return e
						}
					}
				}
			}
			if string(row.Valuation) != "null" && len(row.Valuation) > 0 {
				var original MoneyValue
				if json.Unmarshal(row.Valuation, &original) != nil {
					return ErrInvalid
				}
				if row.ReceiptID != "" {
					if err := recordReceiptReadiness(ctx, tx, o, &f, original); err != nil {
						return err
					}
					if sink, ok := s.Sink.(ReceiptReadinessSink); ok && row.AllocationReadyAt == nil && f.AllocationReadyAt != nil {
						return sink.ConfirmVerifiedReceiptReadiness(ctx, tx, row.ReceiptID, f)
					}
					return nil
				}
				if incoming.ExecutionValue != nil && (incoming.ExecutionValue.Currency != original.Currency || incoming.ExecutionValue.Amount.Cmp(original.Amount) != 0) {
					return ErrConflict
				}
				pendingErr = s.attachReceiptDurably(ctx, tx, m, o, f, original)
				return nil
			}
			if row.ReceiptID != "" {
				return nil
			}
		} else {
			now, e := databaseTime(ctx, tx)
			if e != nil {
				return e
			}
			f.ObservedAt = recordFactObservation(o, incoming, now)
			f.FirstVerifiedAt = now
			f.initialVerification = true
			raw, _ := json.Marshal(f)
			if e := tx.Table("payments_verified_facts").Create(map[string]any{"id": f.ID, "merchant_id": m.ID, "operator_id": m.OperatorID, "order_id": o.ID, "kind": f.Kind, "fingerprint": hash, "fact": string(raw), "valuation": "null", "state": "awaiting_settlement", "observed_at": f.ObservedAt, "first_verified_at": now}).Error; e != nil {
				return e
			}
			if f.Kind == "receipt" && m.Driver == "kvoucher" {
				if e := clearDisprovedKVoucherTerminal(tx, m, o); e != nil {
					return e
				}
			}
		}
		if f.Kind == "refund" {
			value := *f.ExecutionValue
			raw, _ := json.Marshal(value)
			if e := tx.Table("payments_verified_facts").Where("id=?", f.ID).Updates(map[string]any{"valuation": string(raw), "state": "verified"}).Error; e != nil {
				return e
			}
			return nil
		}
		value, reason := receiptExecutionValue(o, f)
		if reason != "" {
			if e := tx.Table("payments_verified_facts").Where("id=?", f.ID).Updates(map[string]any{"state": "awaiting_settlement", "valuation_reason": reason}).Error; e != nil {
				return e
			}
			if e := tx.Table("payments_intents").Where("merchant_id=? AND order_id=?", m.ID, o.ID).Updates(map[string]any{"state": "awaiting_settlement", "provider_id": f.ProviderID, "updated_at": gorm.Expr("clock_timestamp()")}).Error; e != nil {
				return e
			}
			pendingErr = ErrAwaitingValuation
			return nil
		}
		var timeEvidence string
		if f.OccurredAt != nil {
			timeEvidence = "provider-confirmed payment time"
		}
		if e := s.recordReceiptValuation(ctx, tx, m, o, f, value, "automatic:"+f.ID, hash, timeEvidence, value.EvidenceReference, "adapter:"+m.Driver); e != nil {
			return e
		}
		pendingErr = s.attachReceiptDurably(ctx, tx, m, o, f, value)
		return nil
	})
	if err != nil {
		return err
	}
	return pendingErr
}

func recordFactObservation(o Order, f Fact, observedAt time.Time) time.Time {
	at := f.verifiedObservation
	if !at.IsZero() && !at.Before(o.AcceptedAt) && at.Before(observedAt) {
		return at.UTC().Truncate(time.Microsecond)
	}
	return observedAt
}

func (s *Service) attachReceipt(ctx context.Context, tx *gorm.DB, m Merchant, o Order, f Fact, v MoneyValue) error {
	if f.Kind == "receipt" {
		if e := tx.Table("payments_intents").Where("merchant_id=? AND order_id=?", m.ID, o.ID).Updates(map[string]any{"state": "verified", "provider_id": f.ProviderID, "updated_at": time.Now().UTC()}).Error; e != nil {
			return e
		}
	}
	if s.Sink == nil || f.Kind != "receipt" || v.Amount.Sign() <= 0 {
		return nil
	}
	id, e := s.Sink.RecordVerifiedReceipt(ctx, tx, m, o, f, v)
	if e != nil {
		return e
	}
	return tx.Table("payments_verified_facts").Where("id=?", f.ID).Updates(map[string]any{"receipt_id": id, "state": "recorded"}).Error
}

// Existing payments remain queryable after an operator stops accepting new payments.
func (s *Service) historicalMerchant(_ context.Context, m Merchant, _ Order) (Merchant, error) {
	if s.Drivers[m.Driver] == nil {
		return m, ErrUnsupported
	}
	m.Enabled = true
	return m, nil
}
