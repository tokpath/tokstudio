package portal

import (
	"strings"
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
	open := status.NewPurchase && strings.TrimSpace(settings.Instructions) != ""
	offers := []atg.Campaign{}
	if open && status.Activity {
		offers, err = a.ATG.Offers(ctx, op, id)
		if err != nil {
			handleError(c, err)
			return
		}
	}
	c.JSON(200, gin.H{"open": open, "tiers": settings.Tiers, "currencies": settings.Currencies, "offers": offers,
		"withdrawal_minimum": settings.WithdrawalMinimum, "atg_per_usd": atg.PerUSD})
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
	if o.Status == "pending" {
		if time.Now().Before(o.ExpiresAt) {
			item["instructions"] = o.Snapshot.Instructions
		} else {
			item["status"] = "expired"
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
	ordersPage(c, db, false)
}

func (a *Application) customerATGHistory(c *gin.Context) {
	_, id := atgParties(c)
	// Historical statements remain readable after the change of service owner.
	type original struct {
		ID        string         `json:"id"`
		Kind      string         `json:"kind"`
		Status    string         `json:"status"`
		ATG       ledger.Decimal `json:"quantity"`
		CreatedAt time.Time      `json:"created_at"`
	}
	q := a.DB.WithContext(c.Request.Context()).Table("commerce_orders").Select("id,kind,status,created_at,paid_atg+package_gift_atg+merchant_gift_atg+kol_gift_atg AS atg").Where("customer_id=?", id)
	atgPage[original](c, q, nil)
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
	c.JSON(200, gin.H{"customer_atg": gin.H{"available": summary.AvailableATG, "held": summary.HeldATG, "purchased_remaining": summary.PurchasedRemainingATG, "gift_remaining": summary.GiftRemainingATG, "converted_remaining": summary.ConvertedRemainingATG, "external_remaining": summary.ExternalRemainingATG}, "commission_atg": balance})
}
