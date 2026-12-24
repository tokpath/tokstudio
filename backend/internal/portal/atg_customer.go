package portal

import (
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (a *Application) customerATGRoutes(r *gin.RouterGroup) {
	r.GET("/atg/terms", a.saleTerms)
	r.GET("/atg/orders", a.customerATGOrders)
	r.GET("/atg/history", a.customerATGHistory)
	r.GET("/atg/commissions", a.customerATGCommissions)
	r.GET("/atg/payouts", a.customerATGPayouts)
	r.GET("/atg/campaigns", a.customerATGCampaigns)
	r.POST("/atg/quote", a.quoteATG)
	r.POST("/atg/orders", a.openATGOrder)
	r.POST("/atg/orders/:id/close", a.closeATGOrder)
	r.POST("/atg/orders/:id/gkash", a.openGKash)
	r.POST("/atg/campaigns", a.publishATGCampaign)
	r.POST("/atg/payout-quote", a.payoutATGQuote)
	r.POST("/atg/payouts", a.payoutATG)
}

func atgReply(c *gin.Context, value any, err error) {
	if err != nil {
		handleError(c, err)
		return
	}
	c.Header("Cache-Control", "private, no-store")
	c.JSON(200, value)
}

func atgParties(c *gin.Context) (string, string) {
	p := subject(c).Customer
	return p.Ownership.OperatorID, p.Customer.ID
}

func (a *Application) saleTerms(c *gin.Context) {
	ctx := c.Request.Context()
	op, id := atgParties(c)
	merchant, err := a.Organization.GetOperator(ctx, nil, op)
	if err != nil {
		handleError(c, err)
		return
	}
	status, err := a.Organization.EffectiveBusinessStatus(ctx, nil, merchant)
	if err != nil {
		handleError(c, err)
		return
	}
	settings, err := a.ATG.Settings(ctx, nil, op)
	if err != nil {
		handleError(c, err)
		return
	}
	methods := a.ATG.EnabledMethods(settings)
	// Only an accepted, still payable order exposes the receiving address.
	for i := range methods {
		methods[i].Address = ""
	}
	open := status.NewPurchase && len(methods) > 0
	offers := []atg.Campaign{}
	if open && status.Activity {
		offers, err = a.ATG.Offers(ctx, op, id)
		if err != nil {
			handleError(c, err)
			return
		}
	}
	terms := gin.H{"open": open, "methods": methods, "tiers": settings.Tiers, "currencies": settings.Currencies, "offers": offers,
		"withdrawal_minimum": settings.WithdrawalMinimum, "atg_per_usd": atg.PerUSD}
	pending, err := atg.PayableOrder(a.DB.WithContext(ctx), op, id)
	if err != nil {
		handleError(c, err)
		return
	}
	if pending.ID != "" {
		terms["pending_order"] = gin.H{"id": pending.ID, "expires_at": pending.ExpiresAt, "confirming": pending.ChainSeenAt != nil}
	}
	atgReply(c, terms, nil)
}

func (a *Application) quoteATG(c *gin.Context) {
	var in atg.QuoteInput
	if !body(c, &in) {
		return
	}
	op, id := atgParties(c)
	result, err := a.ATG.Preview(c.Request.Context(), op, id, in)
	atgReply(c, result, err)
}

// Only disclose the customer's locked commercial terms. The snapshot also
// contains payees and internal commission lines which do not belong in a sale.
func purchaseView(o atg.Order) gin.H {
	item := values(o)
	item["quote"] = o.Snapshot.Quote
	if o.Snapshot.Address != "" {
		item["verification_until"] = o.ReceiptDeadline()
	}
	item["payment_status"] = "unpaid"
	item["delivery_status"] = "waiting"
	if o.ChainSeenAt != nil && o.ReceiptID == nil {
		item["payment_status"] = "confirming"
		item["transaction_id"] = atg.TransactionID(o.ChainReference)
	}
	if o.ReceiptID != nil {
		item["payment_status"] = "paid"
		item["delivery_status"] = "processing"
	}
	if o.CompletedAt != nil {
		item["delivery_status"] = "delivered"
		if o.ClosedAt != nil {
			item["delivery_status"] = "supplemented"
		}
	} else if o.ClosedAt != nil {
		item["delivery_status"] = "closed"
	}
	if o.Status == "pending" {
		if time.Now().Before(o.ExpiresAt) {
			if o.ReceiptID == nil && o.ChainSeenAt == nil {
				item["instructions"] = o.Snapshot.Instructions
				if o.Snapshot.Address != "" {
					item["address"] = o.Snapshot.Address
				}
			}
		} else {
			item["status"] = "expired"
			item["delivery_status"] = "closed"
		}
	}
	return item
}

func (a *Application) openATGOrder(c *gin.Context) {
	var in struct {
		Token string `json:"token"`
	}
	if !body(c, &in) {
		return
	}
	op, id := atgParties(c)
	key, ok := key(c)
	if !ok {
		return
	}
	result, err := a.ATG.Accept(c.Request.Context(), nil, op, id, key, in.Token)
	atgReply(c, purchaseView(result), err)
}
func (a *Application) closeATGOrder(c *gin.Context) {
	op, id := atgParties(c)
	result, err := a.ATG.Close(c.Request.Context(), nil, op, id, c.Param("id"))
	atgReply(c, purchaseView(result), err)
}
func (a *Application) customerATGOrders(c *gin.Context) {
	op, id := atgParties(c)
	db := a.DB.WithContext(c.Request.Context()).Where("operator_id=? AND customer_id=?", op, id)
	ordersPage(c, db, false, false)
}

func (a *Application) customerATGCommissions(c *gin.Context) {
	op, id := atgParties(c)
	q := a.DB.WithContext(c.Request.Context()).Where("operator_id=? AND customer_id=?", op, id)
	atgPage[atg.Commission](c, q, nil)
}
func (a *Application) customerATGPayouts(c *gin.Context) {
	op, id := atgParties(c)
	q := a.DB.WithContext(c.Request.Context()).Where("operator_id=? AND customer_id=?", op, id)
	atgPage[atg.Payout](c, q, nil)
}
func (a *Application) customerATGCampaigns(c *gin.Context) {
	op, id := atgParties(c)
	q := a.DB.WithContext(c.Request.Context()).Where("operator_id=? AND promoter_id=?", op, id)
	atgPage[atg.Campaign](c, q, nil)
}
func (a *Application) publishATGCampaign(c *gin.Context) {
	var in atg.Campaign
	if !body(c, &in) {
		return
	}
	op, id := atgParties(c)
	raw, err := a.command(c, "atg-campaign:"+op+":"+id, in, func(tx *gorm.DB) (any, error) { return a.ATG.SaveCampaign(c.Request.Context(), tx, op, id, in) })
	jsonResponse(c, raw, err)
}
func (a *Application) payoutATGQuote(c *gin.Context) {
	var in struct {
		Quantity ledger.Decimal `json:"quantity"`
		Currency string         `json:"currency"`
	}
	if !body(c, &in) {
		return
	}
	op, id := atgParties(c)
	result, err := a.ATG.QuotePayout(c.Request.Context(), op, id, in.Currency, in.Quantity)
	atgReply(c, result, err)
}
func (a *Application) payoutATG(c *gin.Context) {
	var in atg.Redemption
	if !body(c, &in) {
		return
	}
	op, id := atgParties(c)
	command, ok := key(c)
	if !ok {
		return
	}
	in.BusinessKey = command
	result, err := a.ATG.Redeem(c.Request.Context(), nil, op, id, in)
	atgReply(c, result, err)
}

func (a *Application) referrals(c *gin.Context) {
	ctx := c.Request.Context()
	op, id := atgParties(c)
	q, state, err := a.Incentives.PromotionStatus(ctx, nil, op, id, time.Now().UTC())
	if err != nil {
		handleError(c, err)
		return
	}
	policy, err := a.Incentives.CurrentPolicy(ctx, nil, op)
	if err != nil {
		handleError(c, err)
		return
	}
	direct, indirect, err := a.Organization.ReferralCounts(ctx, nil, id)
	if err != nil {
		handleError(c, err)
		return
	}
	code, err := a.Organization.CustomerInvite(ctx, nil, id)
	if err != nil {
		handleError(c, err)
		return
	}
	scheme := "https"
	if !a.Config.IsProduction() && c.Request.TLS == nil && c.GetHeader("X-Forwarded-Proto") != "https" {
		scheme = "http"
	}
	flags, err := a.Organization.GetBusinessStatus(ctx, nil, op)
	if err != nil {
		handleError(c, err)
		return
	}
	c.JSON(200, gin.H{"invite_code": code, "invite_url": scheme + "://" + a.requestHost(c) + "/register?invite=" + code,
		"direct_count": direct, "indirect_count": indirect, "qualified": q.AcquiredAt != nil, "function_status": state.Status,
		"paid_atg": q.PaidATG, "threshold_atg": policy.QualificationThreshold(), "direct_rate": policy.DirectRate, "indirect_rate": policy.IndirectRate,
		"invitee_atg": policy.InviteeATG, "inviter_atg": policy.InviterATG,
		"activity": flags.Enabled(organization.Activity) && !state.ReleaseBlocked})
}

func (a *Application) credits(c *gin.Context) {
	ctx := c.Request.Context()
	op, id := atgParties(c)
	summary, err := a.Ledger.CustomerAssetSummary(ctx, nil, op, id, time.Time{})
	if err != nil {
		handleError(c, err)
		return
	}
	balance, err := a.ATG.CommissionBalance(ctx, op, id)
	if err != nil {
		handleError(c, err)
		return
	}
	c.JSON(200, gin.H{"customer_atg": gin.H{"available": summary.AvailableATG, "held": summary.HeldATG, "ordinary_remaining": summary.OrdinaryRemainingATG, "external_remaining": summary.ExternalRemainingATG}, "commission_atg": balance})
}

func (a *Application) paymentCallback(c *gin.Context) {
	provider := c.Param("provider")
	if a.ATG.Gateways[provider].Verify == nil {
		c.Status(http.StatusNotFound)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
	if err != nil {
		c.Status(http.StatusBadRequest)
		return
	}
	if err = a.ATG.Notify(c.Request.Context(), provider, c.Request.Header, raw); err != nil {
		handleError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (a *Application) openGKash(c *gin.Context) {
	var in struct {
		Generation *int `json:"generation"`
	}
	if !body(c, &in) {
		return
	}
	if in.Generation == nil {
		handleError(c, atg.ErrInvalid)
		return
	}
	action, ok := key(c)
	if !ok {
		return
	}
	op, id := atgParties(c)
	form, err := a.ATG.OpenKVoucher(c.Request.Context(), op, id, c.Param("id"), action, *in.Generation)
	atgReply(c, form, err)
}

func (a *Application) kvCallback(c *gin.Context) {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
	if err != nil {
		c.Status(http.StatusBadRequest)
		return
	}
	if err = a.ATG.NotifyKVoucher(c.Request.Context(), c.Param("operatorId"), c.Request.Header, raw); err != nil {
		handleError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
