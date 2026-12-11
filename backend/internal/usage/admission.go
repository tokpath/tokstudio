package usage

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	platformcrypto "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func ceiling(v *big.Rat) (ledger.Decimal, error) {
	d, rem := ledger.Quantize(v)
	if rem.Sign() > 0 {
		d = d.Add(ledger.MustDecimal("0.000000000000000001"))
	}
	if !d.Valid() || d.Sign() < 0 {
		return ledger.Zero(), ledger.ErrAmount
	}
	return d, nil
}

// Estimate is the customer reservation for this request. Visible quantities
// come from the original body; unknown quantities use the registered bound.
func Estimate(q catalog.ModelQuote, r modelruntime.Request) (ledger.Decimal, error) {
	exact, e := reservationCharge(q.Retail, q, r, reservationQuantities(q, r))
	if e != nil {
		return ledger.Zero(), e
	}
	return ceiling(exact)
}

// Admit atomically checks the current key and ownership, captures all prices,
// and reserves the customer estimate and each level's procurement estimate.
// No network model request happens until this transaction commits.
func (s *Service) Admit(ctx context.Context, authenticated Key, businessKey string, r modelruntime.Request) (Request, bool, error) {
	request, created, err := s.admit(ctx, nil, authenticated, SourceAPI, businessKey, r, time.Time{})
	if err == nil {
		observeModelAdmission(ctx, ModelAdmission{RequestID: request.ID, KeyID: request.KeyID})
	}
	return request, created, err
}

func (s *Service) admit(ctx context.Context, tx *gorm.DB, authenticated Key, source RequestSource, businessKey string, r modelruntime.Request, at time.Time) (Request, bool, error) {
	ctx, span := otel.Tracer("tokenhub/usage").Start(ctx, "usage.admit")
	defer span.End()
	var committedWork trace.Span
	defer func() {
		if committedWork != nil {
			committedWork.End()
		}
	}()
	var out Request
	created := false
	if businessKey == "" || len(businessKey) > 160 || s.Ledger == nil || s.Organization == nil || s.Cooperation == nil || s.GrantObserver == nil || s.EncryptionKey == "" {
		return out, false, ErrNotReady
	}
	fp := s.requestFingerprint(r)
	e := s.within(ctx, tx, func(t *gorm.DB) error {
		ownership, e := s.Organization.CurrentOwnership(ctx, t, authenticated.CustomerID)
		if e != nil {
			return e
		}
		if _, e = s.Organization.LockOwnership(ctx, t, authenticated.CustomerID, ownership.OperatorID, ownership.Version); e != nil {
			return e
		}
		cat := s.Catalog.WithDB(t)
		cat.Operators = cooperation.CatalogDirectory{Organization: s.Organization, Tx: t}
		if _, e = cat.LockRevision(ctx); e != nil {
			return e
		}
		// Platform calls have no wholesale inventory to reserve. Their key
		// and customer balances already serialize admissions, independently
		// of other customers and package sales.
		if ownership.OperatorID != cat.PlatformOperatorID {
			if e = s.Cooperation.Lock(ctx, t, ownership.OperatorID); e != nil {
				return e
			}
		}
		var k Key
		if e = t.Omit("secret_ciphertext").Clauses(clause.Locking{Strength: "UPDATE"}).First(&k, "id=? AND customer_id=? AND kind='api'", authenticated.ID, authenticated.CustomerID).Error; errors.Is(e, gorm.ErrRecordNotFound) {
			return ErrKey
		}
		if e != nil {
			return e
		}
		// Separate shared-resource queueing from the work performed after the
		// business fences are acquired. This child span excludes commit time.
		_, work := otel.Tracer("tokenhub/usage").Start(ctx, "usage.admit.after_locks")
		defer work.End()
		// End outside the transaction callback so this measurement includes
		// its commit or rollback, without the initial business-lock queue.
		_, committedWork = otel.Tracer("tokenhub/usage").Start(ctx, "usage.admit.committed_work")
		if k.Status != "active" || k.TokenHash != authenticated.TokenHash || k.BrandID != authenticated.BrandID {
			return ErrKey
		}
		e = t.First(&out, requestByBusinessKey, k.ID, source, businessKey).Error
		if e == nil {
			if !s.sameRequestFingerprint(out.Fingerprint, fp, r) {
				return ErrConflict
			}
			return nil
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		c, e := s.Organization.GetCustomer(ctx, t, k.CustomerID)
		if e != nil {
			return e
		}
		if e = s.Organization.RequireCustomerAction(ctx, t, k.CustomerID, ownership.OperatorID, "model_usage"); e != nil {
			return e
		}
		if c.Status != "active" || c.BrandID != k.BrandID {
			return ErrKey
		}
		if e = s.Organization.RequireBusiness(ctx, t, ownership.OperatorID, organization.ModelUsage); e != nil {
			return e
		}
		allowed, e := k.AllowedModelNames()
		if e != nil {
			return e
		}
		if allowed != nil && !slices.Contains(allowed, r.PublicModel) {
			return ErrModelNotAllowed
		}
		model, e := cat.ResolvePoolModel(ctx, k.ModelPoolID(), r.PublicModel)
		if errors.Is(e, gorm.ErrRecordNotFound) {
			return catalog.ErrModelNotVisible
		}
		if e != nil {
			return e
		}
		now := at
		if now.IsZero() {
			now, e = s.businessTime(t)
			if e != nil {
				return e
			}
		}
		var count int64
		var durableRateCount int64
		if k.RateLimitRPM != nil {
			if e = t.Model(&Request{}).Where("key_id=? AND accepted_at>?", k.ID, now.Add(-time.Minute)).Count(&count).Error; e != nil {
				return e
			}
			if count >= *k.RateLimitRPM {
				return ErrRate
			}
			durableRateCount = count
		}
		if k.ConcurrencyLimit != nil {
			if e = t.Model(&Request{}).Where("key_id=? AND status IN ('accepted','executing','submitted','awaiting_usage')", k.ID).Count(&count).Error; e != nil {
				return e
			}
			if count >= *k.ConcurrencyLimit {
				return ErrConcurrency
			}
		}
		r.ID = uuid.NewString()
		quote, e := cat.QuoteModel(ctx, k.BrandID, ownership.OperatorID, model.ID, r, now)
		if e != nil {
			return e
		}
		if quote.PreparedRequest != nil {
			r = *quote.PreparedRequest
		}
		estimate, e := Estimate(quote, r)
		if e != nil {
			return e
		}
		window, e := ledger.BudgetWindow(now, k.CreatedAt, k.Period, k.Timezone)
		if e != nil {
			return e
		}
		if k.BudgetLimit != nil {
			budget, e := s.KeyBudget(ctx, t, k, now)
			if e != nil {
				return e
			}
			if budget.SpentATG.Add(budget.HeldATG).Add(estimate).Cmp(*k.BudgetLimit) > 0 {
				return ErrBudget
			}
		}
		out = Request{ID: r.ID, CustomerID: k.CustomerID, OperatorID: ownership.OperatorID, BrandID: k.BrandID, OwnershipVersion: ownership.Version, KeyID: k.ID, Source: source, BusinessKey: businessKey, Fingerprint: fp, ModelID: model.ID, ModelCallName: model.CallName, Operation: r.Operation, Streaming: r.Stream, Status: "accepted", AcceptedAt: now, UsageDeadline: now.Add(s.UsageTimeout), WindowStart: window.Start, WindowEnd: window.End, EstimateATG: estimate}
		if r.Async {
			if !r.Operation.IsImage() || r.Stream {
				return modelruntime.ErrUnsupported
			}
			raw, err := json.Marshal(r)
			if err != nil {
				return err
			}
			sealed, err := platformcrypto.Seal(s.EncryptionKey, string(raw))
			if err != nil {
				return err
			}
			out.AsyncImage, out.AsyncInput, out.DeliveredAt = true, sealed, &now
		}
		out.BudgetLimit = k.BudgetLimit
		if estimate.Sign() > 0 {
			hold, e := s.Ledger.ReserveCredits(ctx, t, ledger.CreditReservation{OperatorID: out.OperatorID, CustomerID: out.CustomerID, BusinessKey: "usage:" + out.ID, Estimate: estimate, At: now, ExpiresAt: out.UsageDeadline})
			if e != nil {
				return e
			}
			out.CustomerHoldID = &hold.ID
		}
		holds, e := estimateSupplyReservations(quote, r)
		if e != nil {
			return e
		}
		for i := range holds {
			if holds[i].Maximum.Sign() > 0 {
				h, e := s.Cooperation.ReserveProcurement(ctx, t, holds[i].BuyerID, out.ID, holds[i].Maximum, out.UsageDeadline)
				if e != nil {
					return e
				}
				holds[i].HoldID = h.ID
			}
		}
		out.SupplyHolds, _ = json.Marshal(holds)
		out.PriceSnapshot, _ = json.Marshal(quote)
		out.Candidates, _ = json.Marshal(quote.Candidates)
		// The durable transaction rolls all reservations back when Redis is
		// unavailable. Already accepted requests can still settle without Redis.
		if s.AdmissionLimiter != nil && tx == nil {
			if e = s.AdmissionLimiter.Check(ctx, k.ID, out.ID, k.RateLimitRPM, durableRateCount); e != nil {
				return e
			}
		}
		if e = t.Create(&out).Error; e != nil {
			return e
		}
		created = true
		return nil
	})
	return out, created, e
}
