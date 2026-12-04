package portal

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

const packageQuoteLifetime = 15 * time.Minute

type packageQuoteInput struct {
	PlanID             string          `json:"plan_id"`
	OperatorActivityID string          `json:"operator_activity_id"`
	KOLActivityID      string          `json:"kol_activity_id"`
	AmountMoney        *ledger.Decimal `json:"amount_money,omitempty"`
}

type packageQuotePreview struct {
	ID              string         `json:"id"`
	PlanID          string         `json:"plan_id"`
	PlanName        string         `json:"plan_name"`
	OperatorName    string         `json:"operator_name"`
	AmountMoney     ledger.Decimal `json:"amount_money"`
	PurchaseATG     ledger.Decimal `json:"purchase_atg"`
	PlanGiftATG     ledger.Decimal `json:"plan_gift_atg"`
	OperatorGiftATG ledger.Decimal `json:"operator_gift_atg"`
	KOLGiftATG      ledger.Decimal `json:"kol_gift_atg"`
	TotalATG        ledger.Decimal `json:"total_atg"`
	Validity        string         `json:"validity"`
	TermsVersion    string         `json:"terms_version"`
	TermsSummary    string         `json:"terms_summary"`
	ExpiresAt       time.Time      `json:"expires_at"`
	Warnings        []string       `json:"warnings"`
	ArbitraryAmount bool           `json:"arbitrary_amount,omitempty"`
}

type checkoutQuote struct {
	CustomerID, BrandID, OperatorID, PublishedQuoteID, Fingerprint string
	OwnershipVersion                                               int64
	Selection                                                      json.RawMessage
	Monetary                                                       *ledger.MonetarySnapshot
	Preview                                                        packageQuotePreview
}

var saveQuotePreview = redis.NewScript(`
local old = redis.call('GET', KEYS[1])
if old and redis.call('EXISTS', ARGV[1] .. cjson.decode(old)) ~= 0 then return old end
redis.call('SET', KEYS[2], ARGV[2], 'PX', ARGV[3])
redis.call('SET', KEYS[1], ARGV[4], 'PX', ARGV[3])
return ARGV[4]`)

func (a *Application) quote(c *gin.Context) {
	var in packageQuoteInput
	if !body(c, &in) {
		return
	}
	businessKey, ok := key(c)
	if !ok {
		return
	}
	ctx := c.Request.Context()
	principal := subject(c).Customer
	locator := a.temporaryFingerprint("package-quote-id", []string{principal.Customer.ID, businessKey})
	replayKey := a.temporaryKey("order-quote-replay", locator)
	fingerprint := a.temporaryFingerprint("package-quote", in)
	var record checkoutQuote
	var originalID string
	found, err := a.readTemporary(ctx, replayKey, &originalID)
	if err == nil && found {
		found, err = a.readTemporary(ctx, a.temporaryKey("order-quote", originalID), &record)
	}
	if err == nil && !found {
		id := uuid.NewString()
		record, err = a.previewPackageQuote(ctx, principal, in, id, fingerprint)
		if err == nil {
			originalID, err = a.cacheQuotePreview(ctx, replayKey, record)
			if err == nil && originalID != id {
				found, err = a.readTemporary(ctx, a.temporaryKey("order-quote", originalID), &record)
				if err == nil && !found {
					err = errTemporaryUnavailable
				}
			}
		}
	}
	if err == nil && (record.Fingerprint != fingerprint || !record.belongsTo(principal) || !record.Preview.ExpiresAt.After(time.Now())) {
		err = commerce.ErrConflict
	}
	if err != nil {
		handleError(c, err)
		return
	}
	c.JSON(http.StatusOK, record.Preview)
}

func (a *Application) cacheQuotePreview(ctx context.Context, replayKey string, q checkoutQuote) (string, error) {
	ttl := time.Until(q.Preview.ExpiresAt).Milliseconds()
	if ttl <= 0 {
		return "", errTemporaryUnavailable
	}
	data, err := json.Marshal(q)
	if err != nil {
		return "", err
	}
	id, _ := json.Marshal(q.Preview.ID)
	prefix := a.temporaryKey("order-quote")
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	actual, err := saveQuotePreview.Run(ctx, a.Redis, []string{replayKey, prefix + q.Preview.ID}, prefix, data, ttl, id).Text()
	var original string
	if err != nil || json.Unmarshal([]byte(actual), &original) != nil {
		return "", errTemporaryUnavailable
	}
	return original, nil
}

func (a *Application) previewPackageQuote(ctx context.Context, principal organization.Principal, in packageQuoteInput, id, fingerprint string) (record checkoutQuote, err error) {
	customer, ownership := principal.Customer, principal.Ownership
	err = a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := a.Organization.RequireBusiness(ctx, tx, ownership.OperatorID, organization.NewPurchase); err != nil {
			return err
		}
		if err := a.Organization.RequireCustomerAction(ctx, tx, customer.ID, ownership.OperatorID, "new_purchase"); err != nil {
			return err
		}
		p, err := a.Commerce.GetPackage(ctx, tx, ownership.OperatorID, in.PlanID)
		if err != nil {
			return err
		}
		if !p.NewPurchaseEnabled || p.CurrentQuoteID == nil {
			return commerce.ErrOrderState
		}
		q, err := a.Commerce.GetQuote(ctx, tx, *p.CurrentQuoteID)
		if err != nil {
			return err
		}
		base, err := ledger.RequireMonetary(ctx, tx)
		if err != nil {
			return err
		}
		if !q.PurchaseAmountMatches(base.Snapshot()) {
			return commerce.ErrPackagePurchaseOutOfDate
		}
		paidATG := q.PaidATG
		var selection json.RawMessage
		var monetary *ledger.MonetarySnapshot
		var warnings []string
		var m commerce.MarketingQuote
		if q.ArbitraryAmount {
			if in.AmountMoney == nil || in.OperatorActivityID != "" || in.KOLActivityID != "" {
				return commerce.ErrInvalidInput
			}
			snapshot := base.Snapshot()
			paidATG, err = commerce.ArbitraryPurchaseATG(snapshot, *in.AmountMoney)
			if err != nil {
				return err
			}
			monetary = &snapshot
			m.FinalMoney = *in.AmountMoney
			warnings = []string{}
		} else {
			if in.AmountMoney != nil {
				return commerce.ErrInvalidInput
			}
			selection, _ = json.Marshal(incentives.ActivitySelection{MerchantCampaignID: in.OperatorActivityID, KOLCampaignID: in.KOLActivityID})
			m, err = a.Incentives.PreviewQuote(ctx, tx, customer.ID, ownership.OperatorID, q.ID, selection)
			if err != nil {
				return err
			}
			warnings = []string{"报价预览不会预留活动名额；提交时将重新验证资格及覆盖"}
		}
		op, err := a.Organization.GetOperator(ctx, tx, q.OperatorID)
		if err != nil {
			return err
		}
		record = checkoutQuote{
			CustomerID: customer.ID, BrandID: customer.BrandID, OperatorID: q.OperatorID, OwnershipVersion: ownership.Version,
			PublishedQuoteID: q.ID, Fingerprint: fingerprint, Selection: selection, Monetary: monetary,
			Preview: packageQuotePreview{
				ID: id, PlanID: p.ID, PlanName: p.Name, OperatorName: op.Name, AmountMoney: m.FinalMoney,
				PurchaseATG: paidATG, PlanGiftATG: q.GiftATG, OperatorGiftATG: m.MerchantGiftATG, KOLGiftATG: m.KOLGiftATG,
				TotalATG: paidATG.Add(q.GiftATG).Add(m.MerchantGiftATG).Add(m.KOLGiftATG), Validity: validity(q.Period),
				TermsVersion: fmt.Sprintf("%s:%d", q.ID, q.Version), TermsSummary: commerce.PackageTermsSummary(q),
				ExpiresAt: time.Now().UTC().Add(packageQuoteLifetime), Warnings: warnings, ArbitraryAmount: q.ArbitraryAmount,
			},
		}
		return nil
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return record, err
}

func (q checkoutQuote) belongsTo(p organization.Principal) bool {
	return q.CustomerID == p.Customer.ID && q.BrandID == p.Customer.BrandID && q.OperatorID == p.Ownership.OperatorID && q.OwnershipVersion == p.Ownership.Version
}

func (a *Application) readCheckoutQuote(ctx context.Context, p organization.Principal, id string) (checkoutQuote, error) {
	var q checkoutQuote
	if _, err := uuid.Parse(id); err != nil {
		return q, gorm.ErrRecordNotFound
	}
	found, err := a.readTemporary(ctx, a.temporaryKey("order-quote", id), &q)
	if err != nil {
		return q, err
	}
	if !found || !q.belongsTo(p) || q.Preview.ID != id || !q.Preview.ExpiresAt.After(time.Now()) {
		return q, gorm.ErrRecordNotFound
	}
	return q, nil
}
