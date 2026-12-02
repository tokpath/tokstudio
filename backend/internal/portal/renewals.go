package portal

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const renewalNoticeWindow = 72 * time.Hour

type renewalNotice struct {
	SubscriptionID, QuoteID string
	CycleDueAt              time.Time
	NotificationID          string
	AcceptedAt              *time.Time
}

func (renewalNotice) TableName() string { return "portal_renewal_notices" }

func (a *Application) runRenewal(ctx context.Context, p workerPayload) error {
	return a.checkRenewal(ctx, renewalJobPayload{workerPayload: p})
}

func (a *Application) checkRenewal(ctx context.Context, p renewalJobPayload) error {
	var subscription commerce.Subscription
	ready, due := false, false
	e := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		s, e := a.Commerce.GetSubscription(ctx, tx, p.CustomerID, p.ID)
		if errors.Is(e, commerce.ErrNotFound) {
			return nil
		}
		if e != nil {
			return e
		}
		subscription = s
		if s.Status != "active" && s.Status != "needs_funds" {
			return nil
		}
		if !p.CycleDueAt.IsZero() && !s.NextDueAt.Equal(p.CycleDueAt) {
			return nil
		}
		ownership, e := a.Organization.CurrentOwnership(ctx, tx, s.CustomerID)
		if e != nil {
			return e
		}
		if ownership.OperatorID != s.OperatorID {
			return nil
		}
		if _, e = a.Organization.LockOwnership(ctx, tx, s.CustomerID, s.OperatorID, ownership.Version); e != nil {
			return e
		}
		var now time.Time
		if e := tx.Raw("SELECT clock_timestamp()").Row().Scan(&now); e != nil {
			return e
		}
		if (p.Stage == renewalAdvance && !now.Before(s.NextDueAt)) ||
			(p.Stage != "" && s.NextDueAt.After(now.Add(renewalNoticeWindow))) {
			return nil
		}
		if e = a.Organization.RequireBusiness(ctx, tx, s.OperatorID, organization.Renewal); e != nil {
			if businessUnavailable(e) {
				return nil
			}
			return e
		}
		if e = a.Organization.RequireCustomerAction(ctx, tx, s.CustomerID, s.OperatorID, string(organization.Renewal)); e != nil {
			if businessUnavailable(e) {
				return nil
			}
			return e
		}
		pkg, e := a.Commerce.GetPackage(ctx, tx, s.OperatorID, s.PackageID)
		if e != nil {
			return e
		}
		if pkg.CurrentQuoteID == nil || !pkg.RenewalEnabled {
			return nil
		}
		quote, e := a.Commerce.GetQuote(ctx, tx, *pkg.CurrentQuoteID)
		if e != nil {
			return e
		}
		if quote.ID != s.AuthorizedQuoteID {
			base, err := ledger.RequireMonetary(ctx, tx)
			if err != nil {
				return err
			}
			if !quote.PurchaseAmountMatches(base.Snapshot()) {
				return nil
			}
		}
		ready = true
		due = !now.Before(s.NextDueAt)
		var notice renewalNotice
		q := tx.Where("subscription_id=? AND quote_id=? AND cycle_due_at=?", s.ID, quote.ID, s.NextDueAt).Limit(1).Find(&notice)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected == 0 {
			n, e := a.Operations.Emit(ctx, tx, operations.Notification{OperatorID: s.OperatorID, RecipientID: s.CustomerID, BusinessKey: "renewal-notice:" + s.ID + ":" + s.NextDueAt.UTC().Format(time.RFC3339Nano) + ":" + quote.ID, Category: "mandatory", Severity: "info", Title: "套餐续费条款与资金提醒", Body: "下次续费于 " + s.NextDueAt.UTC().Format(time.RFC3339) + " 到期，价格 " + quote.PriceMoney.String() + " 结算币种，购买 " + quote.PaidATG.String() + " ATG，赠送 " + quote.GiftATG.String() + " ATG，有效期 " + string(quote.Period) + "。请核对条款；不利变化需要本人重新确认，资金不足不会产生客户欠款。\n" + commerce.PackageTermsSummary(quote), Reference: "subscription:" + s.ID})
			if e != nil {
				return e
			}
			notice = renewalNotice{SubscriptionID: s.ID, QuoteID: quote.ID, CycleDueAt: s.NextDueAt, NotificationID: n.ID}
			if e = tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&notice).Error; e != nil {
				return e
			}
		}
		if notice.AcceptedAt == nil || s.NoticeQuoteID == nil || *s.NoticeQuoteID != quote.ID ||
			s.NoticeCycleDueAt == nil || !s.NoticeCycleDueAt.Equal(s.NextDueAt) || s.NoticeDeliveredAt == nil || s.NoticeEvidence == "" {
			// The existing authorization permits unchanged/improved terms.
			// Publishing the in-app notice is sufficient; reading it or an
			// external email delivery must not become another consent gate.
			if e = a.Commerce.RecordRenewalNotice(ctx, tx, s.ID, quote.ID, s.NextDueAt, "in-app-published:"+notice.NotificationID); e != nil {
				return e
			}
			if e = tx.Model(&renewalNotice{}).Where("subscription_id=? AND quote_id=? AND cycle_due_at=? AND accepted_at IS NULL",
				s.ID, quote.ID, s.NextDueAt).Update("accepted_at", gorm.Expr("clock_timestamp()")).Error; e != nil {
				return e
			}
		}
		if p.Stage != renewalDue && s.Status == "active" && now.Before(s.NextDueAt) && !s.NextDueAt.After(now.Add(renewalNoticeWindow)) {
			needsFunds, e := a.Commerce.UpcomingRenewalNeedsFunds(ctx, tx, s, quote)
			if e != nil {
				return e
			}
			if needsFunds {
				return a.Operations.NotifyAdvanceRenewalShortfall(ctx, tx, s)
			}
		}
		return nil
	})
	if e != nil {
		return e
	}
	if !ready || p.Stage == renewalAdvance || (p.Stage != renewalDue && !due) {
		return nil
	}
	_, e = a.Commerce.RenewSubscription(ctx, nil, subscription.ID, subscription.NextDueAt)
	if errors.Is(e, cooperation.ErrCoverage) {
		return a.waitForRenewalCoverage(ctx, subscription.ID, subscription.NextDueAt)
	}
	if businessUnavailable(e) || (p.Stage != renewalDue && errors.Is(e, commerce.ErrRenewalNotDue)) {
		return nil
	}
	return e
}

func (a *Application) enqueueRenewalPause(ctx context.Context, tx *gorm.DB, operator string, version int64, cursor string) error {
	payload, _ := json.Marshal(workerPayload{OperatorID: operator, Version: version, Cursor: cursor})
	key := "renewal-pause:" + operator + ":" + strconv.FormatInt(version, 10) + ":" + cursor
	_, err := a.Jobs.EnqueueTx(tx, jobs.Input{Queue: "portal-maintenance", Kind: "renewal_pause", BusinessKey: key, Payload: payload, MaxAttempts: 12})
	return err
}

func (a *Application) runRenewalPause(ctx context.Context, p workerPayload) error {
	return a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := a.Organization.LockOperatorResponsibility(ctx, tx, p.OperatorID); err != nil {
			return err
		}
		state, err := a.Organization.GetBusinessStatus(ctx, tx, p.OperatorID)
		if err != nil || state.Renewal {
			return err
		}
		const batchSize = 100
		var customers []string
		q := tx.Table("commerce_subscriptions AS s").
			Joins("JOIN organization_service_ownerships o ON o.customer_id=s.customer_id AND o.operator_id=s.operator_id AND o.ended_at IS NULL").
			Where("s.operator_id=? AND s.status<>'cancelled'", p.OperatorID)
		if p.Cursor != "" {
			q = q.Where("s.customer_id>?", p.Cursor)
		}
		if err = q.Distinct("s.customer_id").Order("s.customer_id").Limit(batchSize).Pluck("s.customer_id", &customers).Error; err != nil {
			return err
		}
		for _, customer := range customers {
			_, err = a.Operations.Emit(ctx, tx, operations.Notification{
				OperatorID: p.OperatorID, RecipientID: customer, BusinessKey: "renewal-pause:" + p.OperatorID + ":" + strconv.FormatInt(p.Version, 10),
				Category: "mandatory", Severity: "info", Title: "自动续费已暂停",
				Body: "经营方已暂停自动续费。暂停期间不会续费扣款，已购额度和有效期照常。你可以在套餐页面关闭已有续费授权。",
			})
			if err != nil {
				return err
			}
		}
		if len(customers) == batchSize {
			return a.enqueueRenewalPause(ctx, tx, p.OperatorID, p.Version, customers[len(customers)-1])
		}
		return nil
	})
}

func (a *Application) enqueuePackageChange(ctx context.Context, tx *gorm.DB, quote commerce.PackageQuote, cursor string) error {
	payload, _ := json.Marshal(workerPayload{OperatorID: quote.OperatorID, ID: quote.ID, Cursor: cursor})
	_, err := a.Jobs.EnqueueTx(tx, jobs.Input{Queue: "portal-maintenance", Kind: "package_change", BusinessKey: "package-change:" + quote.ID + ":" + cursor, Payload: payload, MaxAttempts: 12})
	return err
}

// Bounded, durable fanout keeps publication quick even for a popular package.
// Notice delivery never changes customer authorizations or existing entitlements.
func (a *Application) runPackageChange(ctx context.Context, p workerPayload) error {
	return a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		quote, err := a.Commerce.GetQuote(ctx, tx, p.ID)
		if err != nil {
			return err
		}
		pkg, err := a.Commerce.GetPackage(ctx, tx, p.OperatorID, quote.PackageID)
		if err != nil {
			return err
		}
		if pkg.CurrentQuoteID == nil || *pkg.CurrentQuoteID != quote.ID {
			return nil
		}
		var subscribers []commerce.Subscription
		query := tx.Table("commerce_subscriptions").Where("operator_id=? AND package_id=? AND status<>'cancelled' AND created_at<=?", p.OperatorID, pkg.ID, quote.CreatedAt)
		if p.Cursor != "" {
			query = query.Where("id>?", p.Cursor)
		}
		if err = query.Order("id").Limit(200).Find(&subscribers).Error; err != nil {
			return err
		}
		for _, subscription := range subscribers {
			title, text := "套餐续费条件更新", "套餐「"+pkg.Name+"」的后续续费条件已更新。下次报价为 "+quote.PriceMoney.String()+" 结算币种，购买 "+quote.PaidATG.String()+" ATG，赠送 "+quote.GiftATG.String()+" ATG。价格上涨或权益减少须在套餐页面重新确认，否则不会扣款；当前已购权益不受影响。"
			if !pkg.RenewalEnabled {
				title, text = "套餐已停止续费", "经营方已停止套餐「"+pkg.Name+"」的后续续费，当前已购额度和有效期保持不变。可在套餐页面选择其他在售套餐。"
			}
			if _, err = a.Operations.Emit(ctx, tx, operations.Notification{OperatorID: p.OperatorID, RecipientID: subscription.CustomerID, BusinessKey: "package-change:" + quote.ID + ":" + subscription.ID, Category: "mandatory", Severity: "info", Title: title, Body: text, Reference: "subscription:" + subscription.ID}); err != nil {
				return err
			}
		}
		if len(subscribers) == 200 {
			return a.enqueuePackageChange(ctx, tx, quote, subscribers[len(subscribers)-1].ID)
		}
		return nil
	})
}
