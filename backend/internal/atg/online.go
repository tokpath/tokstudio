package atg

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Each installed adapter verifies channel signatures and maps the actual
// merchant/payee to its operator. No online adapter is enabled by default.
type Gateway struct {
	// Optional server-side quote in currency units per USD, scoped to the
	// merchant and payment method. It cannot change accepted order terms.
	ExchangeRate func(ctx context.Context, operatorID, methodID, currency string) (payments.MarketRate, error)
	Verify       func(context.Context, http.Header, []byte) (Confirmation, error)
	Lookup       func(context.Context, string, string) (Confirmation, error)
}
type Confirmation struct {
	Receipt
	OperatorID string
	Paid       bool
}

func (s *Service) Notify(ctx context.Context, provider string, h http.Header, body []byte) error {
	received := time.Now().UTC()
	adapter := s.Gateways[provider]
	if provider == Offline || adapter.Verify == nil {
		return ErrInvalid
	}
	proof, err := adapter.Verify(ctx, h, body)
	if err != nil || !proof.Paid || !validID(proof.OperatorID) {
		return ErrInvalid
	}
	_, err = s.recordPaid(ctx, nil, proof.OperatorID, "", proof.Receipt, provider, &received)
	return err
}

// Deadlines are written and evaluated in PostgreSQL. Measure the time left
// there too, so a small clock offset cannot cause an early, empty sweep.
const deadlineFallback = 10 * time.Minute

func (s *Service) deadlineDelay(ctx context.Context, query string) (time.Duration, error) {
	var next sql.NullTime
	var now time.Time
	if err := s.DB.WithContext(ctx).Raw(query).Row().Scan(&next, &now); err != nil {
		return 0, err
	}
	if !next.Valid {
		return deadlineFallback, nil
	}
	return min(deadlineFallback, next.Time.Sub(now)), nil
}

func (s *Service) ExpiryDelay(ctx context.Context) (time.Duration, error) {
	return s.deadlineDelay(ctx, `SELECT min(expires_at),clock_timestamp() FROM atg_orders WHERE status='pending'`)
}

// Lookups never hold up an order's expiry timer or extend the stock hold.
func (s *Service) ConfirmationDelay(ctx context.Context) (time.Duration, error) {
	return s.deadlineDelay(ctx, `SELECT LEAST(
  (SELECT min(next_check_at) FROM atg_orders WHERE next_check_at IS NOT NULL),
  (SELECT min(retry_at) FROM atg_orders WHERE retry_at IS NOT NULL)),clock_timestamp()`)
}

func (s *Service) ConfirmDue(ctx context.Context) error {
	var lookup Order
	err := s.DB.WithContext(ctx).Transaction(func(t *gorm.DB) error {
		q := t.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"})
		var order Order
		err := q.Session(&gorm.Session{}).Where("retry_at<=statement_timestamp()").Order("retry_at").Take(&order).Error
		if err == nil {
			return s.attemptDelivery(ctx, t, &order)
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		err = q.Where("next_check_at<=statement_timestamp()").Order("next_check_at").Take(&lookup).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		now, err := now(t)
		if err != nil {
			return err
		}
		// Claim first. Even after a crash the last bounded attempt remains due.
		var next *time.Time
		if now.Before(lookup.ExpiresAt) {
			at := now.Add(2 * time.Minute)
			if at.After(lookup.ExpiresAt) {
				at = lookup.ExpiresAt
			}
			next = &at
		} else if now.Before(lookup.ExpiresAt.Add(time.Minute)) {
			at := lookup.ExpiresAt.Add(time.Minute)
			next = &at
		}
		if lookup.Snapshot.Quote.Provider == KVoucher && !now.Before(lookup.ExpiresAt) {
			// A late signed payment wakes the order again. Cover a worker crash or a
			// transient lookup outage after expiry without renewing the original hold.
			var kv kvOrder
			if e := t.Select("state", "observed_at").Take(&kv, "order_id=?", lookup.ID).Error; e != nil {
				return e
			}
			if kv.State == "confirming" && kv.ObservedAt != nil && now.Before(lookup.ExpiresAt.Add(24*time.Hour)) {
				at := now.Add(5 * time.Minute)
				next = &at
			}
		}
		return t.Model(&lookup).Update("next_check_at", next).Error
	})
	if err != nil || lookup.ID == "" || lookup.ReceiptID != nil {
		return err
	}
	provider := lookup.Snapshot.Quote.Provider
	if provider == KVoucher {
		call, cancel := context.WithTimeout(ctx, 12*time.Second)
		defer cancel()
		return s.checkKVoucher(call, lookup)
	}
	adapter := s.Gateways[provider]
	if adapter.Lookup == nil || provider == Offline {
		return ErrInvalid
	}
	call, cancel := context.WithTimeout(ctx, 4*time.Second)
	proof, err := adapter.Lookup(call, lookup.OperatorID, lookup.ID)
	cancel()
	if err != nil {
		return errors.New("payment confirmation unavailable")
	}
	if !proof.Paid {
		return nil
	}
	if proof.OperatorID != lookup.OperatorID || proof.OrderID != lookup.ID {
		return ErrReceipt
	}
	_, err = s.recordPaid(ctx, nil, proof.OperatorID, "", proof.Receipt, provider, nil)
	return err
}
