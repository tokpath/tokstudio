package usage

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Settlement struct {
	Customer    ledger.CreditResult                 `json:"customer"`
	Procurement []cooperation.ProcurementSettlement `json:"procurement"`
	Usage       modelruntime.Usage                  `json:"usage"`
}

const resultUnavailableReason = "temporary_result_storage_unavailable"

func quantities(u modelruntime.Usage) (map[string]string, error) {
	if !u.Reliable || u.Source == "" || len(u.Measurements) == 0 {
		return nil, modelruntime.ErrUsageUnknown
	}
	out := map[string]string{}
	for _, m := range u.Measurements {
		if _, exists := out[m.Component]; exists {
			return nil, modelruntime.ErrUsageUnknown
		}
		quantity, e := catalog.PriceDecimal(m.Quantity)
		if e != nil {
			return nil, e
		}
		if modelruntime.IsCacheWriteComponent(m.Component) && (m.Unit != "token" || !quantity.IsInt()) {
			return nil, modelruntime.ErrUsageUnknown
		}
		out[m.Component] = m.Quantity
	}
	return out, nil
}
func (s *Service) rounded(ctx context.Context, t *gorm.DB, operator, owner, scope, request string, exact *big.Rat, unit string) (ledger.Decimal, error) {
	account, e := s.Ledger.EnsureAccount(ctx, t, ledger.Account{OperatorID: operator, OwnerID: owner, Purpose: "control:rounding:" + scope, Unit: unit, AllowNegative: true})
	if e != nil {
		return ledger.Zero(), e
	}
	return s.Ledger.AccumulateCharge(ctx, t, account.ID, scope, request, exact)
}
func (s *Service) observe(ctx context.Context, t *gorm.DB, events []ledger.GrantEvent) error {
	for _, event := range events {
		g, e := s.Ledger.GetGrant(ctx, t, event.GrantID)
		if e != nil {
			return e
		}
		if e = s.GrantObserver.ObserveGrantEvent(ctx, t, g, event); e != nil {
			return e
		}
	}
	return nil
}

// Settle uses the accepted price snapshot even after a price change or key
// reset. All customer/procurement debits and incentive facts share one commit.
func (s *Service) Settle(ctx context.Context, tx *gorm.DB, requestID string, usage modelruntime.Usage) (Request, error) {
	return s.settle(ctx, tx, requestID, &usage, nil)
}

// ReconcileSettlement uses only the attempt recorded before the usage deadline.
func (s *Service) ReconcileSettlement(ctx context.Context, requestID string) (Request, error) {
	return s.settle(ctx, nil, requestID, nil, nil)
}

func (s *Service) settle(ctx context.Context, tx *gorm.DB, requestID string, measured *modelruntime.Usage, responseTurn *responseTurnOutcome) (Request, error) {
	ctx, span := otel.Tracer("tokenhub/usage").Start(ctx, "usage.settle")
	defer span.End()
	var committedWork trace.Span
	defer func() {
		if committedWork != nil {
			committedWork.End()
		}
	}()
	var out Request
	var q map[string]string
	var e error
	if measured != nil {
		if q, e = quantities(*measured); e != nil {
			return out, e
		}
	}
	e = s.within(ctx, tx, func(t *gorm.DB) error {
		var observed Request
		if e := t.First(&observed, requestByID, requestID).Error; e != nil {
			return e
		}
		if _, e = s.Organization.LockOwnership(ctx, t, observed.CustomerID, observed.OperatorID, observed.OwnershipVersion); e != nil {
			return e
		}
		if e = s.Cooperation.Lock(ctx, t, observed.OperatorID); e != nil {
			return e
		}
		if e = s.GrantObserver.LockBusiness(ctx, t, observed.OperatorID); e != nil {
			return e
		}
		var key Key
		if e = t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&key, "id=?", observed.KeyID).Error; e != nil {
			return e
		}
		if e = t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&out, "id=? AND accepted_at=?", requestID, observed.AcceptedAt).Error; e != nil {
			return e
		}
		_, work := otel.Tracer("tokenhub/usage").Start(ctx, "usage.settle.after_locks")
		defer work.End()
		// A caller-owned transaction commits after this method returns, so
		// only report committed work when this method owns the transaction.
		if tx == nil {
			_, committedWork = otel.Tracer("tokenhub/usage").Start(ctx, "usage.settle.committed_work")
		}
		if terminal(out.Status) {
			return nil
		}
		now, clockErr := s.businessTime(t)
		if clockErr != nil {
			return clockErr
		}
		recorded := out.SettlementAttemptID != nil && responseTurn == nil
		if !recorded && measured == nil {
			return ErrInProgress
		}
		if !recorded && !now.Before(out.UsageDeadline) {
			return s.release(t, ctx, &out, "usage_unverified_before_deadline", "free")
		}
		if responseTurn != nil && !responseTurn.stored {
			return s.release(t, ctx, &out, resultUnavailableReason, "free")
		}
		if out.AsyncImage {
			var result resultRow
			err := t.Select("request_id").Take(&result, "request_id=? AND state='ready' AND expires_at>?", requestID, now).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				if measured == nil && now.Before(out.UsageDeadline) {
					return ErrInProgress
				}
				return s.release(t, ctx, &out, resultUnavailableReason, "free")
			}
			if err != nil {
				return err
			}
		}
		var usage modelruntime.Usage
		if recorded && (measured == nil || !now.Before(out.UsageDeadline)) {
			var attempt AttemptRecord
			if e = t.Select("usage").Take(&attempt, "id=? AND request_id=? AND request_accepted_at=?", *out.SettlementAttemptID, out.ID, out.AcceptedAt).Error; e != nil {
				return e
			}
			if e = json.Unmarshal(attempt.Usage, &usage); e != nil {
				return e
			}
			if q, e = quantities(usage); e != nil {
				return e
			}
		} else {
			usage = *measured
		}
		var quote catalog.ModelQuote
		if e = json.Unmarshal(out.PriceSnapshot, &quote); e != nil {
			return e
		}
		for _, rate := range quote.Retail.Components {
			found := false
			for _, m := range usage.Measurements {
				if m.Component == rate.Key && m.Unit == rate.Unit {
					found = true
				}
			}
			if !found {
				return modelruntime.ErrUsageUnknown
			}
		}
		exact, e := quote.Retail.ChargeUsage(quote.Billing.Billing, q, usage.CacheWriteFallback)
		if e != nil {
			return e
		}
		actual, e := s.rounded(ctx, t, out.OperatorID, out.CustomerID, "retail", out.ID, exact, "ATG")
		if e != nil {
			return e
		}
		result := Settlement{Procurement: []cooperation.ProcurementSettlement{}, Usage: usage}
		if out.CustomerHoldID != nil {
			result.Customer, e = s.Ledger.SettleCredits(ctx, t, out.OperatorID, out.CustomerID, *out.CustomerHoldID, "usage:"+out.ID, actual, now)
		} else if actual.Sign() > 0 {
			result.Customer, e = s.Ledger.SettleUnreservedCredits(ctx, t, out.OperatorID, out.CustomerID, "usage:"+out.ID, actual, now)
		}
		if e != nil {
			return e
		}
		if amount := result.Customer.ExternalDebited; amount != nil {
			entry, err := s.Ledger.RecordExternalModelUsage(ctx, t, out.OperatorID, out.CustomerID, out.ID, *result.Customer.JournalID, *amount, now)
			if err != nil {
				return err
			}
			result.Customer.ExternalEntryID = &entry.EntryID
		}
		if e = s.observe(ctx, t, result.Customer.Events); e != nil {
			return e
		}
		var holds []SupplyHold
		if e = json.Unmarshal(out.SupplyHolds, &holds); e != nil {
			return e
		}
		for _, price := range quote.Supply {
			var hold *SupplyHold
			for i := range holds {
				if holds[i].BuyerID == price.Scope.BuyerID {
					hold = &holds[i]
				}
			}
			if hold == nil {
				return ErrConflict
			}
			exact, e := price.ChargeUsage(quote.Billing.Billing, q, usage.CacheWriteFallback)
			if e != nil {
				return e
			}
			amount, e := s.rounded(ctx, t, price.Scope.BuyerID, price.Scope.BuyerID, "procurement", out.ID, exact, "ATG")
			if e != nil {
				return e
			}
			if hold.HoldID == "" && amount.IsZero() {
				continue
			}
			settled, e := s.Cooperation.SettleProcurement(ctx, t, hold.BuyerID, out.ID, hold.HoldID, amount, now)
			if e != nil {
				return e
			}
			result.Procurement = append(result.Procurement, settled)
		}
		out.ActualATG = actual
		out.ChargedATG = result.Customer.Debited
		out.MerchantShortfall = result.Customer.Shortfall
		// Use the original window, not the window at completion time. Other settled
		// requests are counted once while this request still has zero actual charge.
		if out.BudgetLimit != nil {
			totals, err := keyBudgetTotals(t, []keyWindow{{key.ID, out.WindowStart, out.WindowEnd}})
			if err != nil {
				return err
			}
			spent := totals[key.ID].Spent
			over := spent.Add(actual).Sub(*out.BudgetLimit)
			previous := spent.Sub(*out.BudgetLimit)
			if previous.Sign() < 0 {
				previous = ledger.Zero()
			}
			if over.Sign() > 0 {
				out.BudgetOverage = over.Sub(previous)
			}
		}
		out.Settlement, _ = json.Marshal(result)
		out.Status = "completed"
		out.CompletedAt = &now
		if responseTurn != nil {
			out.CompletedAt = &responseTurn.completedAt
		}
		if e = t.Where("accepted_at=?", out.AcceptedAt).Save(&out).Error; e != nil {
			return e
		}
		expired, e := s.Ledger.ExpireCredits(ctx, t, out.OperatorID, out.CustomerID, now)
		if e != nil {
			return e
		}
		return s.observe(ctx, t, expired)
	})
	return out, e
}
func (s *Service) release(t *gorm.DB, ctx context.Context, out *Request, reason, status string) error {
	if terminal(out.Status) {
		return nil
	}
	if out.CustomerHoldID != nil {
		if _, e := s.Ledger.Release(ctx, t, out.OperatorID, *out.CustomerHoldID, "usage-free:"+out.ID); e != nil {
			return e
		}
	}
	var holds []SupplyHold
	if e := json.Unmarshal(out.SupplyHolds, &holds); e != nil {
		return e
	}
	for _, h := range holds {
		if h.HoldID != "" {
			if _, e := s.Ledger.Release(ctx, t, h.BuyerID, h.HoldID, "usage-free:"+out.ID); e != nil {
				return e
			}
		}
	}
	now, clockErr := s.businessTime(t)
	if clockErr != nil {
		return clockErr
	}
	out.Status = status
	out.Reason = reason
	out.AsyncInput = ""
	out.CompletedAt = &now
	if e := t.Where("accepted_at=?", out.AcceptedAt).Save(out).Error; e != nil {
		return e
	}
	expired, e := s.Ledger.ExpireCredits(ctx, t, out.OperatorID, out.CustomerID, now)
	if e != nil {
		return e
	}
	return s.observe(ctx, t, expired)
}
func (s *Service) ResolveTimeout(ctx context.Context, id string) (Request, error) {
	var out Request
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		if e := t.First(&out, requestByID, id).Error; e != nil {
			return e
		}
		if terminal(out.Status) {
			return nil
		}
		now, clockErr := s.businessTime(t)
		if clockErr != nil {
			return clockErr
		}
		if now.Before(out.UsageDeadline) {
			return ErrInProgress
		}
		if _, e := s.Organization.LockOwnership(ctx, t, out.CustomerID, out.OperatorID, out.OwnershipVersion); e != nil {
			return e
		}
		if e := s.Cooperation.Lock(ctx, t, out.OperatorID); e != nil {
			return e
		}
		if e := s.GrantObserver.LockBusiness(ctx, t, out.OperatorID); e != nil {
			return e
		}
		var k Key
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&k, "id=?", out.KeyID).Error; e != nil {
			return e
		}
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&out, "id=? AND accepted_at=?", id, out.AcceptedAt).Error; e != nil {
			return e
		}
		if terminal(out.Status) {
			return nil
		}
		if out.SettlementAttemptID != nil {
			settled, e := s.settle(ctx, t, id, nil, nil)
			out = settled
			return e
		}
		if e := s.release(t, ctx, &out, "usage_unverified_before_deadline", "free"); e != nil {
			return e
		}
		var attempts []AttemptRecord
		if e := t.Where("request_id=? AND request_accepted_at=?", id, out.AcceptedAt).Find(&attempts).Error; e != nil {
			return e
		}
		for _, attempt := range attempts {
			if e := s.Catalog.WithDB(t).ObserveRoute(ctx, attempt.ID, modelruntime.Result{State: "outcome_unknown", ErrorCode: "usage_unverified_before_deadline"}); e != nil {
				return e
			}
		}
		return nil
	})
	return out, e
}

// Capacity failures and explicit refusals can release immediately once every
// attempt has been accounted for and none has usable output or usage.
func (s *Service) failUndispatched(ctx context.Context, id string, reasons ...string) (Request, error) {
	var out Request
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		if e := t.First(&out, requestByID, id).Error; e != nil {
			return e
		}
		if terminal(out.Status) {
			return nil
		}
		if _, e := s.Organization.LockOwnership(ctx, t, out.CustomerID, out.OperatorID, out.OwnershipVersion); e != nil {
			return e
		}
		if e := s.Cooperation.Lock(ctx, t, out.OperatorID); e != nil {
			return e
		}
		if e := s.GrantObserver.LockBusiness(ctx, t, out.OperatorID); e != nil {
			return e
		}
		var k Key
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&k, "id=?", out.KeyID).Error; e != nil {
			return e
		}
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&out, "id=? AND accepted_at=?", id, out.AcceptedAt).Error; e != nil {
			return e
		}
		var count int64
		query := t.Model(&AttemptRecord{}).Where("request_id=? AND request_accepted_at=?", id, out.AcceptedAt)
		reason := "route_capacity_or_health_unavailable"
		if len(reasons) > 0 {
			reason = reasons[0]
			query = query.Where("(state NOT IN ('failed','not_dispatched') OR output_delivered OR usage->>'reliable'='true')")
		}
		if e := query.Count(&count).Error; e != nil {
			return e
		}
		if count != 0 {
			return ErrInProgress
		}
		return s.release(t, ctx, &out, reason, "failed")
	})
	return out, e
}
