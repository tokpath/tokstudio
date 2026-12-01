package portal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/paymentmethods"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
	"gorm.io/gorm"
)

type quoteRow struct {
	ID, CustomerID, OperatorID, PackageID, QuoteID, TermsVersion string
	Selection, Preview                                           json.RawMessage
	ExpiresAt, CreatedAt                                         time.Time
}

const packagePurchaseOutOfDateMessage = "套餐购买额度需要按当前基础比例重新发布，请联系经营方。"

func (quoteRow) TableName() string { return "portal_order_quotes" }

type checkoutRow struct {
	FeeQuote                   json.RawMessage `gorm:"type:jsonb"`
	OrderID, CustomerID        string
	MerchantID                 *string
	AutoRenew, AllowCommission bool
	Action                     json.RawMessage
	PaymentOrder               json.RawMessage `gorm:"type:jsonb"`
	CreatedAt                  time.Time
}

func (checkoutRow) TableName() string { return "portal_order_checkout" }

func (a *Application) offers(c *gin.Context) {
	id := subject(c)
	rows, e := a.Incentives.EligibleActivities(c.Request.Context(), nil, id.Customer.Ownership.OperatorID, id.Customer.Customer.ID, c.Param("id"))
	if e != nil {
		handleError(c, e)
		return
	}
	items := []any{}
	for _, o := range rows {
		if !o.Eligible {
			continue
		}
		kind := "operator"
		if o.Kind == "kol" {
			kind = "kol"
		}
		items = append(items, gin.H{"id": o.ID, "name": o.Name, "kind": kind, "description": activityOfferDescription(o, httpx.RequestLocale(c.Request)), "allow_combination": o.AllowCombination, "compatible_campaign_ids": o.CompatibleCampaignIDs})
	}
	c.JSON(200, gin.H{"items": items})
}
func (a *Application) quote(c *gin.Context) {
	var in struct {
		PlanID             string `json:"plan_id"`
		OperatorActivityID string `json:"operator_activity_id"`
		KOLActivityID      string `json:"kol_activity_id"`
	}
	if !body(c, &in) {
		return
	}
	id := subject(c)
	ctx := c.Request.Context()
	raw, e := a.command(c, "quote:"+id.Customer.Customer.ID, in, func(tx *gorm.DB) (any, error) {
		if e := a.Organization.RequireBusiness(ctx, tx, id.Customer.Ownership.OperatorID, organization.NewPurchase); e != nil {
			return nil, e
		}
		if e := a.Organization.RequireCustomerAction(ctx, tx, id.Customer.Customer.ID, id.Customer.Ownership.OperatorID, "new_purchase"); e != nil {
			return nil, e
		}
		p, e := a.Commerce.GetPackage(ctx, tx, id.Customer.Ownership.OperatorID, in.PlanID)
		if e != nil {
			return nil, e
		}
		if !p.NewPurchaseEnabled || p.CurrentQuoteID == nil {
			return nil, commerce.ErrOrderState
		}
		q, e := a.Commerce.GetQuote(ctx, tx, *p.CurrentQuoteID)
		if e != nil {
			return nil, e
		}
		base, e := ledger.RequireMonetary(ctx, tx)
		if e != nil {
			return nil, e
		}
		if !q.PurchaseAmountMatches(base.Snapshot()) {
			return nil, commerce.ErrPackagePurchaseOutOfDate
		}
		selection, _ := json.Marshal(incentives.ActivitySelection{MerchantCampaignID: in.OperatorActivityID, KOLCampaignID: in.KOLActivityID})
		m, e := a.Incentives.PreviewQuote(ctx, tx, id.Customer.Customer.ID, id.Customer.Ownership.OperatorID, q.ID, selection)
		if e != nil {
			return nil, e
		}
		op, e := a.Organization.GetOperator(ctx, tx, q.OperatorID)
		if e != nil {
			return nil, e
		}
		now := time.Now().UTC()
		terms := fmt.Sprintf("%s:%d", q.ID, q.Version)
		qid := uuid.NewString()
		dto := gin.H{"id": qid, "plan_id": p.ID, "plan_name": p.Name, "operator_name": op.Name, "amount_money": m.FinalMoney, "purchase_atg": q.PaidATG, "plan_gift_atg": q.GiftATG, "operator_gift_atg": m.MerchantGiftATG, "kol_gift_atg": m.KOLGiftATG, "total_atg": q.PaidATG.Add(q.GiftATG).Add(m.MerchantGiftATG).Add(m.KOLGiftATG), "validity": validity(q.Period), "terms_version": terms, "terms_summary": commerce.PackageTermsSummary(q), "expires_at": now.Add(15 * time.Minute), "warnings": []string{"报价预览不会预留活动名额；提交时将重新验证资格及覆盖"}}
		preview, _ := json.Marshal(dto)
		e = tx.Create(&quoteRow{ID: qid, CustomerID: id.Customer.Customer.ID, OperatorID: q.OperatorID, PackageID: p.ID, QuoteID: q.ID, TermsVersion: terms, Selection: selection, Preview: preview, ExpiresAt: now.Add(15 * time.Minute), CreatedAt: now}).Error
		return dto, e
	})
	jsonResponse(c, raw, e)
}
func (a *Application) createOrder(c *gin.Context) {
	var in struct {
		QuoteID      string `json:"quote_id"`
		TermsVersion string `json:"terms_version"`
		Funding      struct {
			MoneyBalance     ledger.Decimal `json:"money_balance"`
			CommissionMoney  ledger.Decimal `json:"commission_money"`
			ExternalMethodID string         `json:"external_method_id"`
			FeeRuleID        string         `json:"fee_rule_id"`
		} `json:"funding"`
		AutoRenew       bool `json:"auto_renew"`
		AllowCommission bool `json:"allow_commission"`
	}
	if !body(c, &in) {
		return
	}
	id := subject(c)
	ctx := c.Request.Context()
	businessKey, _ := key(c)
	raw, e := a.command(c, "order:"+id.Customer.Customer.ID, in, func(tx *gorm.DB) (any, error) {
		var qr quoteRow
		if e := tx.First(&qr, "id=? AND customer_id=? AND operator_id=? AND expires_at>?", in.QuoteID, id.Customer.Customer.ID, id.Customer.Ownership.OperatorID, time.Now()).Error; e != nil {
			return nil, e
		}
		if qr.TermsVersion != in.TermsVersion {
			return nil, commerce.ErrConflict
		}
		p, e := a.Commerce.GetPackage(ctx, tx, qr.OperatorID, qr.PackageID)
		if e != nil {
			return nil, e
		}
		if p.CurrentQuoteID == nil || *p.CurrentQuoteID != qr.QuoteID {
			return nil, commerce.ErrConflict
		}
		var expected struct {
			Amount       ledger.Decimal `json:"amount_money"`
			MerchantGift ledger.Decimal `json:"operator_gift_atg"`
			KOLGift      ledger.Decimal `json:"kol_gift_atg"`
		}
		if e = json.Unmarshal(qr.Preview, &expected); e != nil {
			return nil, e
		}
		order, e := a.Commerce.CreateOrder(ctx, tx, commerce.CreateOrderInput{CustomerID: id.Customer.Customer.ID, OperatorID: qr.OperatorID, QuoteID: qr.QuoteID, BusinessKey: businessKey, ExpectedOwnershipVersion: id.Customer.Ownership.Version, InternalMoney: in.Funding.MoneyBalance, CommissionMoney: in.Funding.CommissionMoney, ActivitySelection: qr.Selection, Validity: commerce.UnpaidPaymentWindow})
		if e != nil {
			return nil, e
		}
		if order.DueMoney.Cmp(expected.Amount) != 0 || order.MerchantGiftATG.Cmp(expected.MerchantGift) != 0 || order.KOLGiftATG.Cmp(expected.KOLGift) != 0 {
			return nil, commerce.ErrConflict
		}
		ext := order.DueMoney.Sub(order.InternalMoney).Sub(order.CommissionMoney)
		var merchant *string
		var feeQuote json.RawMessage
		if ext.Sign() > 0 {
			if in.Funding.ExternalMethodID == "" {
				return nil, commerce.ErrNotPaid
			}
			m, e := a.Payments.WithDB(tx).Merchant(ctx, order.OperatorID, in.Funding.ExternalMethodID)
			if e != nil {
				return nil, e
			}
			if !m.Enabled {
				return nil, payments.ErrNotConfigured
			}
			settings, e := ledger.RequireMonetary(ctx, tx)
			if e != nil {
				return nil, e
			}
			if supported, _ := payments.SettlementSupport(m, settings.Currency); !supported {
				return nil, payments.ErrUnsupported
			}
			fee, e := payments.CollectionFee(ctx, tx, order.OperatorID, m.ID, in.Funding.FeeRuleID, ext, settings.Currency)
			if e != nil {
				return nil, e
			}
			feeQuote, _ = json.Marshal(fee)
			merchant = &m.ID
		}
		cr := checkoutRow{FeeQuote: feeQuote, OrderID: order.ID, CustomerID: order.CustomerID, MerchantID: merchant, AutoRenew: in.AutoRenew, AllowCommission: in.AllowCommission, CreatedAt: time.Now()}
		if e = tx.Create(&cr).Error; e != nil {
			return nil, e
		}
		if ext.Sign() == 0 {
			if e = a.fulfillCustomerOrder(ctx, tx, order, "customer:"+order.CustomerID); e != nil {
				return nil, e
			}
		}
		return gin.H{"id": order.ID}, nil
	})
	if e != nil {
		handleError(c, e)
		return
	}
	var out struct{ ID string }
	_ = json.Unmarshal(raw, &out)
	order, e := a.Commerce.GetOrder(ctx, nil, id.Customer.Customer.ID, out.ID)
	if e != nil {
		handleError(c, e)
		return
	}
	dto, e := a.customerCheckoutDTO(ctx, order)
	if e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, dto)
}
func (a *Application) fulfillCustomerOrder(ctx context.Context, tx *gorm.DB, o commerce.Order, actor string) error {
	if _, err := a.Commerce.Fulfill(ctx, tx, o.ID, actor); err != nil {
		return err
	}
	if o.Kind != "package" || o.Period == ledger.Lifetime {
		return nil
	}
	var cr checkoutRow
	q := tx.Where("order_id=? AND customer_id=?", o.ID, o.CustomerID).Limit(1).Find(&cr)
	if q.Error != nil || !cr.AutoRenew {
		return q.Error
	}
	_, e := a.Commerce.EnableCheckoutAutoRenewal(ctx, tx, o.CustomerID, o.ID, "customer explicit order consent:"+o.BusinessKey, cr.AllowCommission)
	return e
}
func paymentValue(ctx context.Context, tx *gorm.DB, currency string, due ledger.Decimal) (payments.Money, payments.Valuation, error) {
	settings, e := ledger.GetMonetary(ctx, tx)
	if e != nil {
		return payments.Money{}, payments.Valuation{}, e
	}
	money := payments.Money{Currency: currency}
	if currency == settings.Currency {
		money.Amount = due
	}
	return money, payments.Valuation{Currency: settings.Currency}, nil
}
func (a *Application) ensureCheckout(ctx context.Context, o commerce.Order) error {
	if o.Status != "pending" {
		return nil
	}
	var cr checkoutRow
	var paymentOrder payments.Order
	reuse := false
	e := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if e := payments.LockOrderPayment(tx, o.ID); e != nil {
			return e
		}
		current, err := a.Commerce.GetOrder(ctx, tx, o.CustomerID, o.ID)
		if err != nil {
			return err
		}
		if err := requireOpenCustomerOrder(ctx, tx, current); err != nil {
			return err
		}
		o = current
		if e := tx.First(&cr, "order_id=? AND customer_id=?", o.ID, o.CustomerID).Error; e != nil {
			return e
		}
		if cr.MerchantID == nil {
			return nil
		}
		if received, err := payments.HasOrderReceipt(ctx, tx, o.OperatorID, o.ID); err != nil || received {
			reuse = received
			return err
		}
		// Returning to a previously selected method reuses its original
		// checkout, amount and quote rather than issuing another payment.
		svc := a.Payments.WithDB(tx)
		if _, err := svc.PaymentIntent(ctx, o.OperatorID, *cr.MerchantID, o.ID); err == nil {
			reuse = true
			return nil
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		if len(cr.PaymentOrder) > 0 {
			return json.Unmarshal(cr.PaymentOrder, &paymentOrder)
		}
		methods, e := svc.PublicMethods(ctx, o.OperatorID)
		if e != nil {
			return e
		}
		currency := ""
		for _, m := range methods {
			if m.ID == *cr.MerchantID {
				currency = m.Currency
			}
		}
		if currency == "" {
			return payments.ErrNotConfigured
		}
		due := o.DueMoney.Sub(o.InternalMoney).Sub(o.CommissionMoney)
		money, value, e := paymentValue(ctx, tx, currency, due)
		if e != nil {
			return e
		}
		paymentOrder = payments.Order{ID: o.ID, OperatorID: o.OperatorID, MerchantID: *cr.MerchantID, Money: money, SettlementMoney: payments.Money{Currency: value.Currency, Amount: due}, AcceptedAt: o.CreatedAt, ExpiresAt: o.ExpiresAt, NotifyURL: a.Config.PublicBaseURL + "/v1/payments/webhooks/" + *cr.MerchantID, Description: "TokenHub order " + o.ID}
		if len(cr.FeeQuote) > 0 {
			if e = json.Unmarshal(cr.FeeQuote, &paymentOrder.FeeQuote); e != nil {
				return e
			}
		}
		raw, e := json.Marshal(paymentOrder)
		if e != nil {
			return e
		}
		return tx.Model(&checkoutRow{}).Where("order_id=?", o.ID).Update("payment_order", raw).Error
	})
	if e != nil {
		return e
	}
	if cr.MerchantID == nil || reuse {
		return nil
	}
	_, e = a.Payments.Create(ctx, o.OperatorID, *cr.MerchantID, paymentOrder)
	return e
}
func (a *Application) orderDTO(ctx context.Context, o commerce.Order) (gin.H, error) {
	paymentByOrder, e := a.customerOrderPayments(ctx, o.CustomerID, []commerce.Order{o})
	if e != nil {
		return nil, e
	}
	return a.customerOrderDTO(ctx, o, paymentByOrder[o.ID])
}

func (a *Application) customerOrderDTO(ctx context.Context, o commerce.Order, payment customerOrderPayment) (gin.H, error) {
	op, e := a.Organization.GetOperator(ctx, nil, o.OperatorID)
	if e != nil {
		return nil, e
	}
	dto := gin.H{
		"id": o.ID, "status": payment.Status, "kind": o.Kind, "operator_name": op.Name,
		"amount_money": o.DueMoney, "paid_money": o.ExternalAllocatedMoney,
		"delivered_at": o.CompletedAt, "created_at": o.CreatedAt, "expires_at": o.ExpiresAt,
		"purchase_atg": o.PaidATG, "gift_atg": o.PackageGiftATG.Add(o.MerchantGiftATG).Add(o.KOLGiftATG),
		"has_verified_receipt": payment.HasVerifiedReceipt, "can_reconcile_payment": payment.canReconcile(),
		"cancel_allowed": false, "method_change_allowed": false,
	}
	if o.MonetarySnapshot.Version > 0 {
		dto["monetary_snapshot"] = o.MonetarySnapshot
	}
	if o.InternalStatus == "captured" {
		dto["paid_money"] = o.ExternalAllocatedMoney.Add(o.InternalMoney).Add(o.CommissionMoney)
	}
	if o.QuoteID != nil {
		q, e := a.Commerce.GetQuote(ctx, nil, *o.QuoteID)
		if e == nil {
			p, e := a.Commerce.GetPackage(ctx, nil, o.OperatorID, q.PackageID)
			if e == nil {
				dto["plan_name"] = p.Name
			}
		}
	}
	var cr checkoutRow
	e = a.DB.WithContext(ctx).First(&cr, "order_id=? AND customer_id=?", o.ID, o.CustomerID).Error
	if e != nil && !errors.Is(e, gorm.ErrRecordNotFound) {
		return nil, e
	}
	if len(cr.FeeQuote) > 0 {
		var q paymentmethods.Quote
		if err := json.Unmarshal(cr.FeeQuote, &q); err != nil {
			return nil, err
		}
		dto["fee_quote"] = q
	}
	if payment.PaymentState != "" && payment.Status != "completed" {
		dto["payment_state"] = payment.PaymentState
	}
	if payment.PaymentState == "awaiting_settlement" && payment.Status != "completed" {
		dto["payment_notice"] = "原币实际款已保留，等待收款方核实本笔交易对应的订单清算金额，请勿重复付款。"
	} else if payment.HasVerifiedReceipt && (payment.Status == "pending" || payment.Status == "expired") {
		dto["payment_notice"] = "通道已确认收到款项，系统正在核实并关联原订单。请勿重复付款。"
	}
	if payment.Status != "pending" || payment.DeadlinePassed || payment.HasVerifiedReceipt || !o.ExternalAllocatedMoney.IsZero() || o.InternalStatus == "captured" {
		return dto, nil
	}
	dto["cancel_allowed"], e = a.customerOrderMayCancel(ctx, a.DB, o)
	if e != nil {
		return nil, e
	}
	if cr.MerchantID == nil || payment.PaymentState == "" {
		return dto, nil
	}
	intent, e := a.Payments.PaymentIntent(ctx, o.OperatorID, *cr.MerchantID, o.ID)
	if errors.Is(e, gorm.ErrRecordNotFound) {
		return dto, nil
	}
	if e != nil {
		return nil, e
	}
	dto["method_change_allowed"] = intent.AllowsMethodChange()
	switch {
	case intent.Problem == payments.CheckoutAmountMismatch:
		dto["payment_notice"] = "支付通道返回的币种或金额与本单报价不一致，付款已暂停。请保留原订单并联系经营方核实。"
	case intent.State == "closed":
		dto["payment_notice"] = "原通道已关闭本次付款，未收到款项。"
	case intent.State == "executing" || intent.State == "outcome_unknown" || intent.State == "failed":
		dto["payment_notice"] = "订单已建立，但付款指引暂时不可用。请保留原订单并联系经营方核实。"
	}
	if ch := intent.Checkout; ch != nil {
		action := checkoutPaymentAction(intent, *ch)
		if err := a.simplifyOfflineAction(ctx, o.OperatorID, intent.Driver, ch.FeeQuote, action); err != nil {
			return nil, err
		}
		dto["payment_action"] = action
	}
	return dto, nil
}

// The business order is already committed. A durable checkout failure must
// return that order so the caller keeps its identity instead of creating a new
// order after an apparent creation failure. Unexpected persistence errors still
// fail normally, and no unverified payment form is returned.
func (a *Application) customerCheckoutDTO(ctx context.Context, o commerce.Order) (gin.H, error) {
	checkoutErr := a.ensureCheckout(ctx, o)
	current, err := a.Commerce.GetOrder(ctx, nil, o.CustomerID, o.ID)
	if err != nil {
		return nil, err
	}
	dto, err := a.orderDTO(ctx, current)
	if err != nil {
		return nil, err
	}
	if checkoutErr != nil {
		if errors.Is(checkoutErr, commerce.ErrOrderState) || errors.Is(checkoutErr, commerce.ErrOrderExpired) {
			return dto, nil
		}
		if !errors.Is(checkoutErr, payments.ErrCheckoutMismatch) && !errors.Is(checkoutErr, payments.ErrOutcomeUnknown) && !errors.Is(checkoutErr, payments.ErrProvider) && !errors.Is(checkoutErr, payments.ErrPaymentClosed) && !errors.Is(checkoutErr, payments.ErrQuoteUnavailable) {
			return nil, checkoutErr
		}
		state, _ := dto["payment_state"].(string)
		if state != "executing" && state != "outcome_unknown" && state != "failed" && state != "closed" {
			return nil, checkoutErr
		}
	}
	return dto, nil
}
func (a *Application) orders(c *gin.Context) {
	ctx, customerID := c.Request.Context(), subject(c).Customer.Customer.ID
	query := a.DB
	if search := c.Query("q"); search != "" {
		term := "%" + search + "%"
		query = query.Where("(id::text ILIKE ? OR kind ILIKE ? OR ("+customerOrderStatusSQL+") ILIKE ?)", term, term, term)
	}
	rows, e := a.Commerce.ListCustomerPurchaseOrdersPage(ctx, query, customerID, c.Query("cursor"), "", 51)
	if e != nil {
		handleError(c, e)
		return
	}
	next := ""
	if len(rows) > 50 {
		rows = rows[:50]
		next = commerce.NextOrderCursor(rows[len(rows)-1])
	}
	paymentByOrder, e := a.customerOrderPayments(ctx, customerID, rows)
	if e != nil {
		handleError(c, e)
		return
	}
	items := []any{}
	for _, o := range rows {
		dto, e := a.customerOrderDTO(ctx, o, paymentByOrder[o.ID])
		if e != nil {
			handleError(c, e)
			return
		}
		items = append(items, dto)
	}
	c.JSON(200, gin.H{"items": items, "next_cursor": next})
}
func (a *Application) order(c *gin.Context) {
	ctx, identity := c.Request.Context(), subject(c)
	o, e := a.Commerce.GetOrder(ctx, nil, identity.Customer.Customer.ID, c.Param("id"))
	if e != nil {
		handleError(c, e)
		return
	}
	dto, e := a.orderDTO(ctx, o)
	if e != nil {
		handleError(c, e)
		return
	}
	dto["receipt_voucher_available"] = o.ExternalAllocatedMoney.Sign() > 0
	refunds, e := a.Remediation.CustomerCasesForOrder(ctx, o.CustomerID, identity.Customer.Customer.BrandID, o.ID)
	if e != nil {
		handleError(c, e)
		return
	}
	if len(refunds) > 0 {
		items := make([]gin.H, 0, len(refunds))
		for _, record := range refunds {
			items = append(items, customerRefundRecord(record))
		}
		dto["refunds"] = items
	}
	c.JSON(200, dto)
}
func (a *Application) replacePaymentMethod(c *gin.Context) {
	var in struct {
		Method    string `json:"external_method_id"`
		FeeRuleID string `json:"fee_rule_id"`
	}
	if !body(c, &in) {
		return
	}
	id := subject(c)
	ctx := c.Request.Context()
	// Query an existing open payment before replacing its instructions. Keep
	// the original intent for callbacks and late receipts; never mark it failed.
	var unpaidCheckout payments.IntentView
	previous, err := a.Commerce.GetOrder(ctx, nil, id.Customer.Customer.ID, c.Param("id"))
	if err != nil {
		handleError(c, err)
		return
	}
	if err = requireOpenCustomerOrder(ctx, a.DB, previous); err != nil {
		handleError(c, err)
		return
	}
	var previousCheckout checkoutRow
	if err = a.DB.WithContext(ctx).First(&previousCheckout, "order_id=? AND customer_id=?", previous.ID, previous.CustomerID).Error; err != nil {
		handleError(c, err)
		return
	}
	if previousCheckout.MerchantID != nil && *previousCheckout.MerchantID != in.Method {
		intent, intentErr := a.Payments.PaymentIntent(ctx, previous.OperatorID, *previousCheckout.MerchantID, previous.ID)
		if intentErr == nil && intent.State == "created" {
			if _, checkErr := a.Payments.Reconcile(ctx, previous.OperatorID, *previousCheckout.MerchantID, previous.ID); errors.Is(checkErr, payments.ErrUnpaid) {
				unpaidCheckout = intent
			} else if !errors.Is(checkErr, payments.ErrPaymentClosed) {
				handleError(c, commerce.ErrPaymentUnknown)
				return
			}
		}
	}
	raw, e := a.command(c, "payment-method:"+c.Param("id"), in, func(tx *gorm.DB) (any, error) {
		if e := payments.LockOrderPayment(tx, previous.ID); e != nil {
			return nil, e
		}
		o, e := a.Commerce.GetOrder(ctx, tx, id.Customer.Customer.ID, c.Param("id"))
		if e != nil {
			return nil, e
		}
		due := o.DueMoney.Sub(o.InternalMoney).Sub(o.CommissionMoney)
		if e = requireOpenCustomerOrder(ctx, tx, o); e != nil {
			return nil, e
		}
		if due.Sign() <= 0 {
			return nil, commerce.ErrOrderState
		}
		svc := a.Payments.WithDB(tx)
		m, e := svc.Merchant(ctx, o.OperatorID, in.Method)
		if e != nil {
			return nil, e
		}
		if !m.Enabled {
			return nil, payments.ErrNotConfigured
		}
		settings, e := ledger.RequireMonetary(ctx, tx)
		if e != nil {
			return nil, e
		}
		if supported, _ := payments.SettlementSupport(m, settings.Currency); !supported {
			return nil, payments.ErrUnsupported
		}
		var cr checkoutRow
		if e = tx.First(&cr, "order_id=? AND customer_id=?", o.ID, o.CustomerID).Error; e != nil {
			return nil, e
		}
		if cr.MerchantID != nil && *cr.MerchantID != m.ID {
			intent, err := svc.PaymentIntent(ctx, o.OperatorID, *cr.MerchantID, o.ID)
			if err != nil || !intent.AllowsMethodChange() || (intent.State == "created" && !sameCheckedPayment(intent, unpaidCheckout)) {
				return nil, commerce.ErrPaymentUnknown
			}
			found, err := payments.HasOrderReceipt(ctx, tx, o.OperatorID, o.ID)
			if err != nil {
				return nil, err
			}
			if found {
				return nil, commerce.ErrPaymentUnknown
			}
		}
		if cr.MerchantID != nil && *cr.MerchantID == m.ID {
			return gin.H{"id": o.ID}, nil
		}
		fee, e := payments.CollectionFee(ctx, tx, o.OperatorID, m.ID, in.FeeRuleID, due, settings.Currency)
		if e != nil {
			return nil, e
		}
		if original, err := svc.PaymentIntent(ctx, o.OperatorID, m.ID, o.ID); err == nil {
			fee = original.FeeQuote
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		encodedFee, _ := json.Marshal(fee)
		if e = tx.Exec("UPDATE portal_order_checkout SET merchant_id=?, payment_order=NULL, fee_quote=? WHERE order_id=? AND customer_id=?", m.ID, string(encodedFee), o.ID, o.CustomerID).Error; e != nil {
			return nil, e
		}
		return gin.H{"id": o.ID}, nil
	})
	if e != nil {
		handleError(c, e)
		return
	}
	var result struct{ ID string }
	_ = json.Unmarshal(raw, &result)
	o, e := a.Commerce.GetOrder(ctx, nil, id.Customer.Customer.ID, result.ID)
	if e != nil {
		handleError(c, e)
		return
	}
	dto, e := a.customerCheckoutDTO(ctx, o)
	if e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, dto)
}

// A customer may cancel only before any payment is recorded. Manual
// instructions can still be withdrawn. An online checkout that is not a
// confirmed failure keeps its reservation until the original payment is known.
func (a *Application) customerOrderMayCancel(ctx context.Context, tx *gorm.DB, o commerce.Order) (bool, error) {
	if unpaid, err := customerOrderHasNoPayment(ctx, tx, o); err != nil || !unpaid {
		return false, err
	}
	var cr checkoutRow
	found := tx.WithContext(ctx).Where("order_id=? AND customer_id=?", o.ID, o.CustomerID).Limit(1).Find(&cr)
	if found.Error != nil {
		return false, found.Error
	}
	if found.RowsAffected == 0 || cr.MerchantID == nil {
		return true, nil
	}
	var merchant struct{ Driver string }
	if err := tx.WithContext(ctx).Table("payments_merchants").Select("driver").Where("id=? AND operator_id=?", *cr.MerchantID, o.OperatorID).Take(&merchant).Error; err != nil {
		return false, err
	}
	if merchant.Driver == "manual" {
		return true, nil
	}
	var intent struct{ State string }
	found = tx.WithContext(ctx).Table("payments_intents").Where("operator_id=? AND merchant_id=? AND order_id=?", o.OperatorID, *cr.MerchantID, o.ID).Limit(1).Find(&intent)
	return found.RowsAffected == 1 && (intent.State == "failed" || intent.State == "closed"), found.Error
}

func customerOrderHasNoPayment(ctx context.Context, tx *gorm.DB, o commerce.Order) (bool, error) {
	if o.Status != "pending" || !o.ExternalAllocatedMoney.IsZero() || o.InternalStatus == "captured" {
		return false, nil
	}
	if open, err := payments.HasOpenOnlinePayment(ctx, tx, o.OperatorID, o.ID); err != nil || open {
		return false, err
	}
	received, err := payments.HasOrderReceipt(ctx, tx, o.OperatorID, o.ID)
	return !received, err
}

func (a *Application) cancelOrder(c *gin.Context) {
	id := subject(c)
	ctx := c.Request.Context()
	raw, e := a.command(c, "cancel-order:"+c.Param("id"), gin.H{}, func(tx *gorm.DB) (any, error) {
		if e := payments.LockOrderPayment(tx, c.Param("id")); e != nil {
			return nil, e
		}
		o, e := a.Commerce.GetOrder(ctx, tx, id.Customer.Customer.ID, c.Param("id"))
		if e != nil {
			return nil, e
		}
		if o.Status == "closed" {
			return gin.H{"id": o.ID}, nil
		}
		if e = requireOpenCustomerOrder(ctx, tx, o); e != nil && !errors.Is(e, commerce.ErrOrderState) {
			return nil, e
		}
		allowed, e := a.customerOrderMayCancel(ctx, tx, o)
		if e != nil {
			return nil, e
		}
		if !allowed {
			return nil, payments.ErrOutcomeUnknown
		}
		closed, e := a.Commerce.CloseOrder(ctx, tx, o.CustomerID, o.ID, commerce.PaymentClosureProof{VerifiedUnpaid: true, EvidenceReference: "客户在未记录到付款前取消订单"})
		if e != nil {
			return nil, e
		}
		return gin.H{"id": closed.ID}, nil
	})
	if e != nil {
		handleError(c, e)
		return
	}
	var result struct{ ID string }
	_ = json.Unmarshal(raw, &result)
	o, e := a.Commerce.GetOrder(ctx, nil, id.Customer.Customer.ID, result.ID)
	if e != nil {
		handleError(c, e)
		return
	}
	dto, e := a.orderDTO(ctx, o)
	if e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, dto)
}

// expireUnpaidOrders closes only demonstrably unpaid orders. Online outcomes
// remain reserved and reconcilable after the checkout deadline.
func (a *Application) expireUnpaidOrders(ctx context.Context, limit int) error {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	var rows []struct{ ID, CustomerID string }
	if err := a.DB.WithContext(ctx).Table("commerce_orders AS o").Select("o.id, o.customer_id").
		Where("o.status='pending' AND o.external_allocated_money=0 AND o.internal_status<>'captured' AND o.expires_at<=clock_timestamp()").
		Where("NOT EXISTS (SELECT 1 FROM payments_verified_facts f WHERE f.order_id=o.id::text AND f.operator_id=o.operator_id::text AND f.kind='receipt')").
		Where("NOT EXISTS (SELECT 1 FROM payments_intents i JOIN payments_merchants m ON m.id=i.merchant_id WHERE i.order_id=o.id::text AND i.operator_id=o.operator_id::text AND m.driver<>'manual' AND i.state NOT IN ('failed','closed'))").
		Order("o.expires_at, o.id").Limit(limit).Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := payments.LockOrderPayment(tx, row.ID); err != nil {
				return err
			}
			o, err := a.Commerce.GetOrder(ctx, tx, row.CustomerID, row.ID)
			if err != nil {
				return err
			}
			// Checkout claims the intent under the same lock before contacting
			// the provider. A selected merchant alone cannot have received money.
			unpaid, err := customerOrderHasNoPayment(ctx, tx, o)
			if err != nil || !unpaid {
				return err
			}
			_, err = a.Commerce.CloseOrder(ctx, tx, row.CustomerID, row.ID, commerce.PaymentClosureProof{VerifiedUnpaid: true, PaymentExpired: true, EvidenceReference: paymentExpiryEvidence})
			return err
		})
		if err != nil && !errors.Is(err, commerce.ErrOrderState) && !errors.Is(err, commerce.ErrPaymentUnknown) {
			return err
		}
	}
	return nil
}

// Query expired online attempts in bounded batches. The provider must attest
// that an attempt is closed before expiry can release the order's reservations.
func (a *Application) reconcileExpiredPayments(ctx context.Context) error {
	var due []struct{ OperatorID, MerchantID, OrderID string }
	err := a.DB.WithContext(ctx).Raw(`WITH due AS (
 SELECT i.merchant_id,i.order_id FROM payments_intents i
 JOIN payments_merchants m ON m.id=i.merchant_id AND m.driver IN ('stripe','wechat')
 JOIN commerce_orders o ON o.id::text=i.order_id AND o.operator_id::text=i.operator_id
 WHERE o.status='pending' AND o.expires_at<=clock_timestamp()
 AND i.state IN ('created','outcome_unknown') AND COALESCE(i.provider_id,'')<>''
 AND i.updated_at<=clock_timestamp()-interval '1 minute'
 ORDER BY i.updated_at,i.order_id LIMIT 10 FOR UPDATE OF i SKIP LOCKED
) UPDATE payments_intents i SET updated_at=clock_timestamp() FROM due
 WHERE i.merchant_id=due.merchant_id AND i.order_id=due.order_id
 RETURNING i.operator_id,i.merchant_id,i.order_id`).Scan(&due).Error
	if err != nil {
		return err
	}
	var reconcileErr error
	for _, intent := range due {
		work, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, err := a.Payments.Reconcile(work, intent.OperatorID, intent.MerchantID, intent.OrderID)
		cancel()
		if err != nil && !paymentStillWaiting(err) && !errors.Is(err, payments.ErrPaymentClosed) && !errors.Is(err, context.DeadlineExceeded) {
			reconcileErr = errors.Join(reconcileErr, err)
		}
	}
	return reconcileErr
}

// reconcileOpenKVoucher reads KVoucher again for checkouts that are still
// waiting. The sandbox issues a test code without a real card payment, the
// same way procurement does when someone asks for the original payment.
// A live payment stays unpaid until that channel actually confirms it.
// The short delay leaves time for the payment page to be shown first: the
// sandbox can already return a code at the moment the order is created.
type kvoucherCheckout struct{ OperatorID, MerchantID, OrderID string }

func (a *Application) openKVoucherChecks(ctx context.Context, limit int) ([]kvoucherCheckout, error) {
	if limit < 1 || limit > 20 {
		limit = 10
	}
	var rows []kvoucherCheckout
	// Claim before the network call. Unfinished/failed reads rotate to the back
	// of the queue; old and expired-but-unresolved payments remain eligible.
	err := a.DB.WithContext(ctx).Raw(`WITH due AS (
 SELECT i.merchant_id,i.order_id FROM payments_intents i
 JOIN payments_merchants m ON m.id=i.merchant_id AND m.driver='kvoucher'
 WHERE i.state IN ('created','outcome_unknown') AND COALESCE(i.provider_id,'')<>''
 AND i.updated_at<=clock_timestamp()-interval '15 seconds'
 AND (EXISTS(SELECT 1 FROM commerce_orders o LEFT JOIN portal_order_checkout c ON c.order_id=o.id WHERE o.id::text=i.order_id AND ((o.status='pending' AND o.external_allocated_money=0) OR c.merchant_id::text<>i.merchant_id))
 OR EXISTS(SELECT 1 FROM cooperation_purchase_orders p LEFT JOIN portal_procurement_checkouts c ON c.order_id=p.id WHERE p.id::text=i.order_id AND ((p.status='awaiting_payment' AND p.allocated_money=0) OR c.merchant_id::text<>i.merchant_id)))
 ORDER BY i.updated_at,i.order_id LIMIT ? FOR UPDATE OF i SKIP LOCKED
) UPDATE payments_intents i SET updated_at=clock_timestamp() FROM due
 WHERE i.merchant_id=due.merchant_id AND i.order_id=due.order_id
 RETURNING i.operator_id,i.merchant_id,i.order_id`, limit).Scan(&rows).Error
	return rows, err
}
func (a *Application) reconcileOpenKVoucher(ctx context.Context, limit int) error {
	rows, err := a.openKVoucherChecks(ctx, limit)
	if err != nil {
		return err
	}
	for _, row := range rows {
		_, err = a.Payments.Reconcile(ctx, row.OperatorID, row.MerchantID, row.OrderID)
		if err != nil && !paymentStillWaiting(err) {
			return err
		}
	}
	return nil
}
func paymentStillWaiting(err error) bool {
	return errors.Is(err, payments.ErrNotFinal) || errors.Is(err, payments.ErrUnpaid) || errors.Is(err, payments.ErrProvider) || errors.Is(err, payments.ErrOutcomeUnknown) || errors.Is(err, payments.ErrNotConfigured) || errors.Is(err, payments.ErrAwaitingSettlement)
}
func (a *Application) reconcileOrder(c *gin.Context) {
	id := subject(c)
	ctx := c.Request.Context()
	o, e := a.Commerce.GetOrder(ctx, nil, id.Customer.Customer.ID, c.Param("id"))
	if e != nil {
		handleError(c, e)
		return
	}
	var cr checkoutRow
	e = a.DB.WithContext(ctx).First(&cr, "order_id=? AND customer_id=?", o.ID, o.CustomerID).Error
	if e != nil || cr.MerchantID == nil {
		handleError(c, commerce.ErrNotReady)
		return
	}
	if _, e = a.Payments.Reconcile(ctx, o.OperatorID, *cr.MerchantID, o.ID); e != nil {
		if errors.Is(e, payments.ErrPaymentClosed) {
			c.JSON(200, gin.H{"id": o.ID, "status": "payment_closed", "message": "原通道已关闭本次付款，未收到款项。请刷新订单查看可用操作。"})
			return
		}
		if errors.Is(e, payments.ErrNotFinal) || errors.Is(e, payments.ErrUnpaid) {
			paymentByOrder, err := a.customerOrderPayments(ctx, o.CustomerID, []commerce.Order{o})
			if err != nil {
				handleError(c, err)
				return
			}
			payment := paymentByOrder[o.ID]
			if payment.HasVerifiedReceipt {
				c.JSON(200, commandResult(o.ID, "reconciliation_queued"))
				return
			}
			if payment.Status == "expired" {
				c.JSON(200, gin.H{"id": o.ID, "status": "expired", "message": "原通道尚未确认这笔收款。付款期限已过。若已付款，请稍后刷新原订单。"})
				return
			}
			message := "原通道尚未确认这笔收款。请稍后再查询，不要另付一笔。"
			if payment.Status == "pending" && !payment.DeadlinePassed {
				intent, err := a.Payments.PaymentIntent(ctx, o.OperatorID, *cr.MerchantID, o.ID)
				if err != nil || intent.Driver != "kvoucher" || intent.KVoucherFormState == payments.KVoucherFormReady {
					message = "原通道尚未确认收款。未付款可继续原订单付款；已经付款请稍后刷新原订单，无须再次付款。"
				}
			}
			c.JSON(200, gin.H{"id": o.ID, "status": "pending_payment", "message": message})
			return
		}
		handleError(c, e)
		return
	}
	c.JSON(200, commandResult(o.ID, "reconciliation_queued"))
}
func (a *Application) topup(c *gin.Context) {
	var in struct {
		Amount    ledger.Decimal `json:"amount_money"`
		Method    string         `json:"external_method_id"`
		FeeRuleID string         `json:"fee_rule_id"`
	}
	if !body(c, &in) {
		return
	}
	id := subject(c)
	k, _ := key(c)
	ctx := c.Request.Context()
	raw, e := a.command(c, "topup:"+id.Customer.Customer.ID, in, func(tx *gorm.DB) (any, error) {
		o, e := a.Commerce.CreateTopUpOrder(ctx, tx, commerce.CreateTopUpInput{CustomerID: id.Customer.Customer.ID, OperatorID: id.Customer.Ownership.OperatorID, BusinessKey: k, ExpectedOwnershipVersion: id.Customer.Ownership.Version, AmountMoney: in.Amount, Validity: commerce.UnpaidPaymentWindow})
		if e != nil {
			return nil, e
		}
		m, e := a.Payments.WithDB(tx).Merchant(ctx, o.OperatorID, in.Method)
		if e != nil {
			return nil, e
		}
		if !m.Enabled {
			return nil, payments.ErrNotConfigured
		}
		settings, e := ledger.RequireMonetary(ctx, tx)
		if e != nil {
			return nil, e
		}
		if supported, _ := payments.SettlementSupport(m, settings.Currency); !supported {
			return nil, payments.ErrUnsupported
		}
		fee, e := payments.CollectionFee(ctx, tx, o.OperatorID, m.ID, in.FeeRuleID, o.DueMoney, settings.Currency)
		if e != nil {
			return nil, e
		}
		encodedFee, _ := json.Marshal(fee)
		e = tx.Create(&checkoutRow{FeeQuote: encodedFee, OrderID: o.ID, CustomerID: o.CustomerID, MerchantID: &m.ID, CreatedAt: time.Now()}).Error
		return gin.H{"id": o.ID}, e
	})
	if e != nil {
		handleError(c, e)
		return
	}
	var result struct{ ID string }
	_ = json.Unmarshal(raw, &result)
	o, e := a.Commerce.GetOrder(ctx, nil, id.Customer.Customer.ID, result.ID)
	if e != nil {
		handleError(c, e)
		return
	}
	dto, e := a.customerCheckoutDTO(ctx, o)
	if e != nil {
		handleError(c, e)
		return
	}
	response := gin.H{"id": o.ID, "status": dto["status"], "order": dto}
	if notice, ok := dto["payment_notice"].(string); ok {
		response["message"] = notice
	}
	c.JSON(200, response)
}
func (a *Application) subscriptions(c *gin.Context) {
	id := subject(c)
	ctx := c.Request.Context()
	const pageSize = 20
	rows, e := a.Commerce.ListCustomerDeliveries(c.Request.Context(), nil, id.Customer.Customer.ID, c.Query("cursor"), pageSize+1)
	if e != nil {
		handleError(c, e)
		return
	}
	next := ""
	if len(rows) > pageSize {
		rows = rows[:pageSize]
		next = commerce.NextOrderCursor(rows[len(rows)-1].Order)
	}
	renewalOpen := true
	var monetary ledger.MonetarySnapshot
	if len(rows) > 0 {
		base, err := ledger.GetMonetary(ctx, a.DB)
		if err != nil {
			handleError(c, err)
			return
		}
		monetary = base.Snapshot()
		e = a.Organization.RequireBusiness(ctx, nil, id.Customer.Ownership.OperatorID, organization.Renewal)
		if e != nil && !businessUnavailable(e) {
			handleError(c, e)
			return
		}
		renewalOpen = e == nil
	}
	items := []any{}
	ids := []string{}
	for _, row := range rows {
		if row.Delivery.GrantID != nil {
			ids = append(ids, *row.Delivery.GrantID)
		}
	}
	remainders, e := a.Ledger.GrantRemainders(c.Request.Context(), nil, id.Customer.Ownership.OperatorID, id.Customer.Customer.ID, ids)
	if e != nil {
		handleError(c, e)
		return
	}
	byGrant := map[string]ledger.GrantRemaining{}
	for _, r := range remainders {
		byGrant[r.GrantID] = r
	}
	var now time.Time
	if e = a.DB.WithContext(c.Request.Context()).Raw("SELECT clock_timestamp()").Row().Scan(&now); e != nil {
		handleError(c, e)
		return
	}
	for _, row := range rows {
		paid, gift := ledger.Zero(), ledger.Zero()
		if row.Delivery.GrantID != nil {
			remaining := byGrant[*row.Delivery.GrantID]
			paid = remaining.PurchasedATG
			gift = remaining.GiftATG
		}
		status := "active"
		if now.Before(row.Delivery.EffectiveAt) {
			paid, gift, status = ledger.Zero(), ledger.Zero(), "scheduled"
		} else if row.Delivery.ExpiresAt != nil && !now.Before(*row.Delivery.ExpiresAt) {
			paid, gift, status = ledger.Zero(), ledger.Zero(), "expired"
		}
		out := gin.H{"id": row.Order.ID, "name": row.Name, "status": status, "purchase_remaining_atg": paid, "gift_remaining_atg": gift, "effective_at": row.Delivery.EffectiveAt, "expires_at": row.Delivery.ExpiresAt, "auto_renew": false, "auto_renew_available": false, "allow_commission": false, "requires_confirmation": false, "version": 1}
		if row.Delivery.ExpiresAt == nil {
			out["renewal_unavailable_reason"] = "不限期套餐无需续费，可随时另购套餐增加额度。"
		} else if row.Subscription == nil && status == "expired" {
			out["renewal_unavailable_reason"] = "本套餐已到期，可选择当前在售套餐重新购买。"
		} else {
			out["renewal_unavailable_reason"] = "经营方已停止此套餐的续费，当前已购权益不受影响。"
		}
		if row.Order.QuoteID != nil {
			if original, err := a.Commerce.GetQuote(c.Request.Context(), nil, *row.Order.QuoteID); err == nil {
				out["terms_summary"] = commerce.PackageTermsSummary(original)
				if row.Subscription == nil && original.OperatorID != row.Order.OperatorID && row.Delivery.ExpiresAt != nil && status != "expired" {
					out["auto_renew_available"], out["requires_confirmation"], out["requires_current_plan"] = true, true, true
					out["changed_terms"] = []string{"经营责任已转至当前品牌方，请明确选择其当前可续费套餐及新条款，原成交历史保持。"}
				}
				if row.Delivery.ExpiresAt != nil && (status != "expired" || row.Subscription != nil) && original.OperatorID == row.Order.OperatorID {
					if pkg, err := a.Commerce.GetPackage(c.Request.Context(), nil, row.Order.OperatorID, original.PackageID); err == nil && pkg.CurrentQuoteID != nil {
						if current, err := a.Commerce.GetQuote(c.Request.Context(), nil, *pkg.CurrentQuoteID); err == nil {
							out["auto_renew_available"] = pkg.RenewalEnabled && current.Period != ledger.Lifetime
							out["renewal_quote"] = renewalQuoteView(pkg, current)
							out["requires_confirmation"] = commerce.RequiresRenewalConfirmation(original, current)
							if row.Subscription == nil && !current.PurchaseAmountMatches(monetary) {
								out["auto_renew_available"], out["requires_confirmation"] = false, false
								out["renewal_unavailable_reason"] = packagePurchaseOutOfDateMessage
								delete(out, "renewal_quote")
							}
						}
					}
				}
			}
		}
		if s := row.Subscription; s != nil {
			out["id"] = s.ID
			out["auto_renew"] = s.Status != "cancelled"
			out["allow_commission"] = s.AllowCommission
			out["version"] = s.Version
			out["next_renewal_at"] = s.NextDueAt
			out["status"] = s.Status
			if s.Status == "cancelled" {
				out["status"] = status
			}
			accepted, err := a.Commerce.GetQuote(c.Request.Context(), nil, s.AuthorizedQuoteID)
			needsPlan := err == nil && accepted.OperatorID != s.OperatorID
			out["requires_current_plan"] = needsPlan
			if needsPlan {
				out["auto_renew_available"] = true
				out["changed_terms"] = []string{"经营责任已转至当前品牌方，请明确选择其当前可续费套餐及新条款，原成交历史保持。"}
			}
			out["requires_confirmation"] = s.Status == "needs_confirmation" || needsPlan
			if !needsPlan {
				pkg, err := a.Commerce.GetPackage(c.Request.Context(), nil, s.OperatorID, s.PackageID)
				if err == nil && pkg.CurrentQuoteID != nil {
					current, err := a.Commerce.GetQuote(c.Request.Context(), nil, *pkg.CurrentQuoteID)
					if err == nil {
						out["auto_renew_available"] = pkg.RenewalEnabled && current.Period != ledger.Lifetime
						out["renewal_quote"] = renewalQuoteView(pkg, current)
						authorized, err := a.Commerce.GetQuote(c.Request.Context(), nil, s.AuthorizedQuoteID)
						if err == nil && commerce.RequiresRenewalConfirmation(authorized, current) {
							out["requires_confirmation"] = true
						}
						if (current.ID != s.AuthorizedQuoteID || s.Status == "cancelled") && !current.PurchaseAmountMatches(monetary) {
							out["auto_renew_available"], out["requires_confirmation"] = false, false
							out["renewal_unavailable_reason"] = packagePurchaseOutOfDateMessage
							delete(out, "renewal_quote")
						}
					}
				}
			}
		}
		// A copied channel product has its own sale/renewal switches. Changes
		// apply only to future orders, never to the transferred delivery.
		if row.Order.OriginalOperatorID != "" && row.Order.OriginalOperatorID != row.Order.OperatorID && row.Order.QuoteID != nil {
			original, err := a.Commerce.GetQuote(c.Request.Context(), nil, *row.Order.QuoteID)
			if err != nil {
				handleError(c, err)
				return
			}
			var imported commerce.Package
			q := a.DB.WithContext(c.Request.Context()).Table("commerce_packages").Where("operator_id=? AND source_package_id=?", row.Order.OperatorID, original.PackageID).Limit(1).Find(&imported)
			if q.Error != nil {
				handleError(c, q.Error)
				return
			}
			out["auto_renew_available"], out["requires_current_plan"], out["requires_confirmation"] = false, false, false
			out["renewal_unavailable_reason"] = "原渠道套餐已停止续费和复购，已有权益继续有效；到期后请选择其他套餐。"
			if row.Delivery.ExpiresAt == nil {
				out["renewal_unavailable_reason"] = "原渠道套餐已停止复购，已有不限时额度继续有效。"
			}
			if q.RowsAffected > 0 && imported.CurrentQuoteID != nil && imported.RenewalEnabled && row.Delivery.ExpiresAt != nil && status != "expired" {
				current, err := a.Commerce.GetQuote(c.Request.Context(), nil, *imported.CurrentQuoteID)
				if err != nil {
					handleError(c, err)
					return
				}
				subscription := row.Subscription
				accepted := subscription != nil && subscription.Status != "cancelled" && subscription.AuthorizedQuoteID == current.ID
				if accepted || current.PurchaseAmountMatches(monetary) {
					out["auto_renew_available"], out["requires_confirmation"] = true, true
					out["renewal_quote"] = renewalQuoteView(imported, current)
					if accepted {
						out["requires_confirmation"] = subscription.Status == "needs_confirmation"
						delete(out, "changed_terms")
					}
				}
			}
		}
		if row.RenewalManagedElsewhere {
			out["auto_renew_available"], out["requires_confirmation"] = false, false
			out["renewal_unavailable_reason"] = "此笔额度的续费已在最新一期套餐中管理。"
		}
		if !renewalOpen && row.Delivery.ExpiresAt != nil && !row.RenewalManagedElsewhere && (row.Subscription != nil || status != "expired") {
			out["auto_renew_available"], out["requires_current_plan"], out["requires_confirmation"] = false, false, false
			out["renewal_unavailable_reason"] = "经营方已暂停自动续费。暂停期间不会续费扣款，你仍可关闭已有授权。"
			delete(out, "renewal_quote")
			delete(out, "next_renewal_at")
		}
		items = append(items, out)
	}
	c.JSON(200, gin.H{"items": items, "next_cursor": next})
}

func renewalQuoteView(pkg commerce.Package, quote commerce.PackageQuote) gin.H {
	return gin.H{"quote_id": quote.ID, "plan_id": pkg.ID, "name": pkg.Name, "price_money": quote.PriceMoney, "purchase_atg": quote.PaidATG, "gift_atg": quote.GiftATG, "validity": validity(quote.Period), "terms_summary": commerce.PackageTermsSummary(quote)}
}

func (a *Application) renewal(c *gin.Context) {
	var in struct {
		AutoRenew       bool   `json:"auto_renew"`
		AllowCommission bool   `json:"allow_commission"`
		Version         int64  `json:"version"`
		Confirmed       bool   `json:"confirmed_changed_terms"`
		PlanID          string `json:"plan_id"`
		QuoteID         string `json:"quote_id"`
	}
	if !body(c, &in) {
		return
	}
	id := subject(c)
	ctx := c.Request.Context()
	raw, e := a.command(c, "renewal:"+id.Customer.Customer.ID+":"+c.Param("id"), in, func(tx *gorm.DB) (any, error) {
		if in.AutoRenew {
			operator := id.Customer.Ownership.OperatorID
			if _, err := a.Organization.LockOwnership(ctx, tx, id.Customer.Customer.ID, operator, id.Customer.Ownership.Version); err != nil {
				return nil, err
			}
			if err := a.Organization.RequireBusiness(ctx, tx, operator, organization.Renewal); err != nil {
				return nil, err
			}
		}
		s, e := a.Commerce.GetSubscription(ctx, tx, id.Customer.Customer.ID, c.Param("id"))
		if (errors.Is(e, gorm.ErrRecordNotFound) || errors.Is(e, commerce.ErrNotFound)) && in.AutoRenew {
			order, err := a.Commerce.GetOrder(ctx, tx, id.Customer.Customer.ID, c.Param("id"))
			if err != nil {
				return nil, err
			}
			if order.QuoteID == nil {
				return nil, commerce.ErrOrderState
			}
			var delivery commerce.Delivery
			if err = tx.Table("commerce_deliveries").Where("order_id=?", order.ID).Take(&delivery).Error; err != nil {
				return nil, err
			}
			if delivery.ExpiresAt == nil || !time.Now().Before(*delivery.ExpiresAt) {
				return nil, commerce.ErrOrderState
			}
			original, err := a.Commerce.GetQuote(ctx, tx, *order.QuoteID)
			if err != nil {
				return nil, err
			}
			planID := original.PackageID
			if original.OperatorID != order.OperatorID {
				if !in.Confirmed || in.PlanID == "" {
					return nil, commerce.ErrConflict
				}
				planID = in.PlanID
			}
			if err = tx.Exec("SELECT id FROM commerce_packages WHERE id=? AND operator_id=? FOR SHARE", planID, order.OperatorID).Error; err != nil {
				return nil, err
			}
			pkg, err := a.Commerce.GetPackage(ctx, tx, order.OperatorID, planID)
			if err != nil {
				return nil, err
			}
			if !pkg.RenewalEnabled || pkg.CurrentQuoteID == nil {
				return nil, organization.ErrBusinessClosed
			}
			current, err := a.Commerce.GetQuote(ctx, tx, *pkg.CurrentQuoteID)
			if err != nil {
				return nil, err
			}
			if (in.QuoteID != "" && in.QuoteID != current.ID) || (current.ID != original.ID && in.QuoteID == "") || (commerce.RequiresRenewalConfirmation(original, current) && !in.Confirmed) {
				return nil, commerce.ErrConflict
			}
			if current.Period == ledger.Lifetime {
				return nil, commerce.ErrOrderState
			}
			out, err := a.Commerce.EnableAutoRenewal(ctx, tx, id.Customer.Customer.ID, c.Param("id"), "customer explicitly enabled renewal", in.AllowCommission, current.ID)
			if err != nil {
				return nil, err
			}
			if current.ID != out.AuthorizedQuoteID {
				out, err = a.Commerce.ConfirmRenewal(ctx, tx, id.Customer.Customer.ID, out.ID, current.ID, "explicit browser renewal consent", out.Version, in.AllowCommission)
				if err != nil {
					return nil, err
				}
			}
			return commandResult(out.ID, out.Status), nil
		}
		if e != nil {
			return nil, e
		}
		if s.Version != in.Version {
			return nil, commerce.ErrConflict
		}
		if !in.AutoRenew {
			e = a.Commerce.CancelAutoRenewal(ctx, tx, id.Customer.Customer.ID, s.ID)
		} else {
			authorized, err := a.Commerce.GetQuote(ctx, tx, s.AuthorizedQuoteID)
			if err != nil {
				return nil, err
			}
			planID := s.PackageID
			if authorized.OperatorID != s.OperatorID {
				if !in.Confirmed || in.PlanID == "" {
					return nil, commerce.ErrConflict
				}
				planID = in.PlanID
			}
			// Publishing a new quote takes the package UPDATE lock. Hold SHARE
			// through acceptance so consent is bound to the displayed version.
			if err := tx.Exec("SELECT id FROM commerce_packages WHERE id=? AND operator_id=? FOR SHARE", planID, s.OperatorID).Error; err != nil {
				return nil, err
			}
			p, err := a.Commerce.GetPackage(ctx, tx, s.OperatorID, planID)
			if err != nil {
				return nil, err
			}
			if p.CurrentQuoteID == nil {
				return nil, commerce.ErrNotReady
			}
			if in.QuoteID != "" && in.QuoteID != *p.CurrentQuoteID {
				return nil, commerce.ErrConflict
			}
			if (in.Confirmed || s.AuthorizedQuoteID != *p.CurrentQuoteID) && in.QuoteID == "" {
				return nil, commerce.ErrConflict
			}
			current, err := a.Commerce.GetQuote(ctx, tx, *p.CurrentQuoteID)
			if err != nil {
				return nil, err
			}
			if commerce.RequiresRenewalConfirmation(authorized, current) && !in.Confirmed {
				return nil, commerce.ErrConflict
			}
			_, e = a.Commerce.ConfirmRenewal(ctx, tx, id.Customer.Customer.ID, s.ID, *p.CurrentQuoteID, "explicit browser renewal consent", in.Version, in.AllowCommission)
		}
		return commandResult(s.ID, "updated"), e
	})
	jsonResponse(c, raw, e)
}

// ReceiptSink persists verified external facts first, then schedules separate
// recoverable allocation/delivery work. A late/partial receipt stays auditable.
type portalReceiptSink struct {
	Application *Application
	payments.CommerceSink
}

func (s portalReceiptSink) RequireOpenCheckout(ctx context.Context, tx *gorm.DB, o payments.Order) error {
	var checkout struct {
		OperatorID, Status                                        string
		MerchantID                                                *string
		DeadlinePassed, ClosedForPaymentExpiry, HasAllocatedFunds bool
	}
	q := tx.WithContext(ctx).Table("commerce_orders").Select(`commerce_orders.operator_id,commerce_orders.status,c.merchant_id,
 `+customerOrderClosedForExpirySQL+` AS closed_for_payment_expiry,
 commerce_orders.expires_at<=clock_timestamp() AS deadline_passed,
 (commerce_orders.external_allocated_money>0 OR commerce_orders.internal_status='captured') AS has_allocated_funds`).
		Joins("LEFT JOIN portal_order_checkout c ON c.order_id=commerce_orders.id").
		Where("commerce_orders.id=?", o.ID).Limit(1).Find(&checkout)
	if q.Error != nil {
		return q.Error
	}
	// Procurement has its own order and accepted checkout.
	if q.RowsAffected == 0 {
		return nil
	}
	if checkout.OperatorID != o.OperatorID || checkout.MerchantID == nil || *checkout.MerchantID != o.MerchantID {
		return commerce.ErrOrderState
	}
	if (checkout.Status == "pending" && checkout.DeadlinePassed) || (checkout.Status == "closed" && checkout.ClosedForPaymentExpiry) {
		return commerce.ErrOrderExpired
	}
	if checkout.Status != "pending" || checkout.HasAllocatedFunds {
		return commerce.ErrOrderState
	}
	received, err := payments.HasOrderReceipt(ctx, tx, o.OperatorID, o.ID)
	if received {
		return commerce.ErrOrderState
	}
	return err
}

func (s portalReceiptSink) LockReceiptAcceptance(ctx context.Context, tx *gorm.DB, operator, orderID string) error {
	customer, e := s.Application.Commerce.PaymentOrderCustomer(ctx, tx, operator, orderID)
	if e == nil {
		return s.Application.Organization.LockCustomerResponsibility(ctx, tx, customer)
	}
	if !errors.Is(e, gorm.ErrRecordNotFound) {
		return e
	}
	buyer, e := s.Application.Cooperation.ProcurementBuyerForPayment(ctx, tx, operator, orderID)
	if e == nil {
		return s.Application.Organization.LockOperatorResponsibility(ctx, tx, buyer)
	}
	if errors.Is(e, gorm.ErrRecordNotFound) {
		return nil
	}
	return e
}

func (s portalReceiptSink) RecordVerifiedReceipt(ctx context.Context, tx *gorm.DB, m payments.Merchant, o payments.Order, f payments.Fact, v payments.MoneyValue) (string, error) {
	id, e := s.CommerceSink.RecordVerifiedReceipt(ctx, tx, m, o, f, v)
	if e != nil {
		return "", e
	}
	payload, _ := json.Marshal(map[string]string{"receipt_id": id, "order_id": o.ID, "operator_id": o.OperatorID})
	_, e = s.Application.Jobs.EnqueueTx(tx, jobs.Input{Queue: "portal-delivery", Kind: "receipt", BusinessKey: id + ":" + o.ID, Payload: payload, MaxAttempts: 20})
	return id, e
}
func (a *Application) RunDeliveryJobs(ctx context.Context, owner string, limit int) error {
	rows, e := a.Jobs.Claim(ctx, "portal-delivery", owner, 30*time.Second, limit)
	if e != nil {
		return e
	}
	for _, job := range rows {
		var p struct {
			ReceiptID  string `json:"receipt_id"`
			OrderID    string `json:"order_id"`
			OperatorID string `json:"operator_id"`
		}
		e = json.Unmarshal(job.Payload, &p)
		if e == nil {
			e = a.deliverReceipt(ctx, p.OperatorID, p.ReceiptID, p.OrderID)
		}
		if e != nil {
			_ = a.Jobs.Fail(ctx, job.ID, owner, job.Fence, "allocation or delivery requires retry/review")
			continue
		}
		if e = a.Jobs.Complete(ctx, job.ID, owner, job.Fence); e != nil {
			return e
		}
	}
	return nil
}
func (a *Application) deliverReceipt(ctx context.Context, op, receiptID, orderID string) error {
	// These IDs originate exclusively from verified payment intents/jobs.
	var procurement cooperation.PurchaseOrder
	q := a.DB.WithContext(ctx).Select("id").Where("id=? AND supplier_id=?", orderID, op).Limit(1).Find(&procurement)
	if q.Error != nil {
		return q.Error
	}
	if q.RowsAffected > 0 {
		return a.deliverProcurementReceipt(ctx, op, orderID, receiptID)
	}
	var cr checkoutRow
	if e := a.DB.WithContext(ctx).First(&cr, "order_id=?", orderID).Error; e != nil {
		return e
	}
	var order commerce.Order
	e := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		o, e := a.Commerce.GetOrder(ctx, tx, cr.CustomerID, orderID)
		if e != nil {
			return e
		}
		order = o
		if o.OperatorID != op {
			return commerce.ErrScope
		}
		r, e := a.Commerce.GetReceipt(ctx, tx, op, receiptID)
		if e != nil {
			return e
		}
		if e = a.validateCollectionReceipt(ctx, tx, op, orderID, &r); e != nil {
			return e
		}
		amount := r.GrossMoney.Sub(r.AllocatedMoney)
		if r.AllocatedMoney.IsZero() {
			amount = amount.Sub(r.PaymentFeeMoney)
		}
		due := o.DueMoney.Sub(o.InternalMoney).Sub(o.CommissionMoney).Sub(o.ExternalAllocatedMoney)
		if amount.Sign() > 0 && due.Sign() <= 0 {
			return commerce.ErrWholePayment
		}
		if amount.Cmp(due) > 0 {
			amount = due
		}
		if amount.Sign() > 0 {
			_, e = a.Commerce.AllocateReceipt(ctx, tx, commerce.AllocateReceiptInput{OperatorID: op, BusinessKey: "verified-payment:" + receiptID + ":" + orderID, ReceiptID: receiptID, OrderID: orderID, AmountMoney: amount})
		}
		return e
	})
	if e != nil {
		return e
	}
	return a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return a.fulfillCustomerOrder(ctx, tx, order, "verified-payment-worker")
	})
}
func (a *Application) kvoucherWebhook(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	raw, e := io.ReadAll(c.Request.Body)
	if e != nil {
		fail(c, 400, "invalid_webhook", "回调内容无效", false)
		return
	}
	methods, e := a.Payments.PublicMethods(c.Request.Context(), c.Param("operatorId"))
	if e != nil {
		fail(c, 400, "invalid_webhook", "回调签名或商户配置无效", false)
		return
	}
	merchant := ""
	for _, method := range methods {
		if method.Driver == "kvoucher" {
			merchant = method.ID
			break
		}
	}
	if merchant == "" {
		fail(c, 400, "invalid_webhook", "回调签名或商户配置无效", false)
		return
	}
	_, e = a.Payments.ReceiveWebhook(c.Request.Context(), merchant, payments.Webhook{Headers: c.Request.Header.Clone(), Body: raw, ReceivedAt: time.Now().UTC()})
	if e != nil {
		fail(c, 400, "invalid_webhook", "回调签名或商户配置无效", false)
		return
	}
	c.JSON(200, gin.H{"received": true})
}
func (a *Application) paymentWebhook(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	raw, e := io.ReadAll(c.Request.Body)
	if e != nil {
		fail(c, 400, "invalid_webhook", "回调内容无效", false)
		return
	}
	_, e = a.Payments.ReceiveWebhook(c.Request.Context(), c.Param("merchantId"), payments.Webhook{Headers: c.Request.Header.Clone(), Body: raw, ReceivedAt: time.Now().UTC()})
	if e != nil {
		fail(c, 400, "invalid_webhook", "回调签名或商户配置无效", false)
		return
	}
	c.JSON(200, gin.H{"received": true})
}

// Generic offline payment is arranged with the operator, not a configured bank account.
func (a *Application) simplifyOfflineAction(ctx context.Context, operator, driver string, quote *paymentmethods.Quote, action gin.H) error {
	if driver != "manual" || quote == nil {
		return nil
	}
	rule, err := paymentmethods.Version(ctx, a.DB, operator, quote.RuleID)
	if err != nil {
		return err
	}
	if rule.Kind == "offline" {
		delete(action, "address")
		action["instructions"] = "请联系经营方，按约定完成线下付款。"
	}
	return nil
}
