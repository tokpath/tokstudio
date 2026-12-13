package portal

import (
	"context"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func (a *Application) Stop(ctx context.Context, tx *gorm.DB, in organization.CustomerLifecycleInput) error {
	if e := a.Usage.DisableCustomerKeys(ctx, tx, in.CustomerID, in.Evidence); e != nil {
		return e
	}
	return nil
}
func (a *Application) BeginClose(ctx context.Context, tx *gorm.DB, in organization.CustomerLifecycleInput) error {
	if e := a.Stop(ctx, tx, in); e != nil {
		return e
	}
	if e := a.Incentives.CloseCustomerPromotion(ctx, tx, in.OperatorID, in.CustomerID, in.Evidence, in.EffectiveAt); e != nil {
		return e
	}
	// Entering closing prevents payouts. Do not strand commission balances,
	// purchases awaiting receipt or a commission already promised on a live order.
	checks, err := a.CheckClose(ctx, tx, in)
	if err != nil {
		return err
	}
	for _, r := range checks {
		if !r.Ready && (r.Code == "commission_atg" || r.Code == "pending_receipts") {
			return &organization.ReadinessError{Missing: []organization.Requirement{r}}
		}
	}
	if in.WaiverEvidence != "" {
		if in.ActorID != in.CustomerID {
			return organization.ErrForbidden
		}
		return a.Ledger.WaiveCustomerCredits(ctx, tx, in.OperatorID, in.CustomerID, "closure:"+in.CustomerID, in.ActorID, in.WaiverEvidence, in.EffectiveAt)
	}
	return nil
}
func (a *Application) CheckClose(ctx context.Context, tx *gorm.DB, in organization.CustomerLifecycleInput) ([]organization.Requirement, error) {
	checks, e := a.Usage.ClosureRequirements(ctx, tx, in.CustomerID)
	if e != nil {
		return nil, e
	}
	var open struct{ Unfinished, Commission bool }
	if e := tx.WithContext(ctx).Raw(`SELECT EXISTS(SELECT 1 FROM atg_orders WHERE operator_id=? AND status='pending' AND
 (customer_id=? OR snapshot->'commissions' @> jsonb_build_array(jsonb_build_object('customer_id',?::text))))
 OR EXISTS(SELECT 1 FROM atg_payment_exceptions ex JOIN atg_orders o ON o.id=ex.order_id WHERE o.customer_id=? AND ex.resolved_at IS NULL) AS unfinished,
 EXISTS(SELECT 1 FROM ledger_accounts WHERE owner_id=? AND purpose='customer:commission_atg' AND balance>0) AS commission`, in.OperatorID, in.CustomerID, in.CustomerID, in.CustomerID, in.CustomerID).Scan(&open).Error; e != nil {
		return nil, e
	}
	checks = append(checks, organization.Requirement{Code: "pending_receipts", Description: "请先处理未完成的购买和异常收款。", Ready: !open.Unfinished}, organization.Requirement{Code: "commission_atg", Description: "佣金须先转余额或完成提现。", Ready: !open.Commission})
	var paid bool
	if e := tx.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM ledger_grants g JOIN ledger_grant_sources src ON src.grant_id=g.id
		WHERE g.operator_id=? AND g.customer_id=? AND src.kind IN ('paid','commission') AND src.quantity-src.consumed-src.expired-src.cancelled>0)`, in.OperatorID, in.CustomerID).Scan(&paid).Error; e != nil {
		return nil, e
	}
	external, e := a.Ledger.ExternalWalletBalance(ctx, tx, in.OperatorID, in.CustomerID)
	if e != nil {
		return nil, e
	}
	checks = append(checks,
		organization.Requirement{Code: "remaining_paid_grants", Description: "购买或佣金转入的 ATG 需先使用或由本人明确放弃。", Ready: !paid},
		organization.Requirement{Code: "remaining_external_atg", Description: "剩余外部 ATG 须由经营方处理，或由本人明确放弃。", Ready: external.BalanceATG.IsZero()},
		organization.Requirement{Code: "remaining_gifts", Description: "剩余赠送 ATG 将在正式注销时失效。", Ready: true},
	)
	return checks, nil
}
func (a *Application) CloseCustomerLifecycle(ctx context.Context, tx *gorm.DB, in organization.CustomerLifecycleInput) error {
	if e := a.Ledger.CancelClosureGifts(ctx, tx, in.OperatorID, in.CustomerID, "formal-close:"+in.CustomerID, in.ActorID, in.Evidence, in.EffectiveAt); e != nil {
		return e
	}
	return tx.WithContext(ctx).Where("subject_id=? AND kind='customer'", in.CustomerID).Delete(&browserSession{}).Error
}
func (a *Application) customerLifecycle(c *gin.Context) {
	var in struct {
		Version  int64  `json:"version"`
		Evidence string `json:"evidence"`
		Waiver   string `json:"waiver_evidence"`
	}
	if !body(c, &in) {
		return
	}
	id := subject(c)
	if in.Evidence == "" {
		in.Evidence = "customer-action:" + c.Param("action")
	}
	input := organization.CustomerLifecycleInput{CustomerID: id.Customer.Customer.ID, OperatorID: id.Customer.Ownership.OperatorID, ActorID: id.Customer.Customer.ID, ExpectedVersion: in.Version, Evidence: in.Evidence, WaiverEvidence: in.Waiver}
	raw, e := a.command(c, "customer-lifecycle:"+input.CustomerID+":"+c.Param("action"), in, func(tx *gorm.DB) (any, error) {
		var out organization.Customer
		var err error
		switch c.Param("action") {
		case "stop":
			out, err = a.Organization.StopUsing(c.Request.Context(), tx, input, lifecycleHandler{a})
		case "resume":
			out, err = a.Organization.ResumeUsing(c.Request.Context(), tx, input, lifecycleHandler{a})
		case "begin-close":
			out, err = a.Organization.BeginCustomerClosure(c.Request.Context(), tx, input, lifecycleHandler{a})
		case "complete-close":
			out, err = a.Organization.CompleteCustomerClosure(c.Request.Context(), tx, input, lifecycleHandler{a})
		default:
			err = organization.ErrInvalidInput
		}
		if err != nil {
			return nil, err
		}
		return gin.H{"id": out.ID, "status": out.Status, "version": out.Version}, nil
	})
	jsonResponse(c, raw, e)
}
func (a *Application) closureStatus(c *gin.Context) {
	id := subject(c)
	var checks []organization.Requirement
	e := a.DB.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		var err error
		checks, err = a.CheckClose(c.Request.Context(), tx, organization.CustomerLifecycleInput{CustomerID: id.Customer.Customer.ID, OperatorID: id.Customer.Ownership.OperatorID, ActorID: id.Customer.Customer.ID, EffectiveAt: time.Now().UTC()})
		return err
	})
	if e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, gin.H{"customer": id.Customer.Customer, "requirements": checks})
}
func (a *Application) waiveClosingCredits(c *gin.Context) {
	var in struct {
		Evidence string `json:"waiver_evidence"`
		Version  int64
	}
	if !body(c, &in) {
		return
	}
	id := subject(c)
	if in.Evidence == "" || id.Customer.Customer.Status != "closing" || id.Customer.Customer.Version != in.Version {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	raw, e := a.command(c, "closure-waiver:"+id.Customer.Customer.ID, in, func(tx *gorm.DB) (any, error) {
		if _, e := a.Organization.LockOwnership(c.Request.Context(), tx, id.Customer.Customer.ID, id.Customer.Ownership.OperatorID, id.Customer.Ownership.Version); e != nil {
			return nil, e
		}
		var at time.Time
		if e := tx.Raw("SELECT clock_timestamp()").Row().Scan(&at); e != nil {
			return nil, e
		}
		e := a.Ledger.WaiveCustomerCredits(c.Request.Context(), tx, id.Customer.Ownership.OperatorID, id.Customer.Customer.ID, "closing:"+id.Customer.Customer.ID, id.Customer.Customer.ID, in.Evidence, at)
		return commandResult(id.Customer.Customer.ID, "remaining_atg_waived"), e
	})
	jsonResponse(c, raw, e)
}

type lifecycleHandler struct{ *Application }

func (h lifecycleHandler) Close(ctx context.Context, tx *gorm.DB, in organization.CustomerLifecycleInput) error {
	return h.CloseCustomerLifecycle(ctx, tx, in)
}
