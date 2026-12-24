package atg

import (
	"context"
	"errors"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// This projection is the only part of the channel order visible in history.
type KVSummary struct {
	OrderID    string `json:"-" gorm:"primaryKey"`
	OrderNo    string `json:"order_no,omitempty"`
	Gross      Amount `json:"gross"`
	Generation int    `json:"generation"`
	State      string `json:"state"`
}

func (KVSummary) TableName() string { return "atg_kvoucher_orders" }

type kvOrder struct {
	KVSummary     `gorm:"embedded"`
	OperatorID    string
	ProviderID    string
	ClaimID       *string
	ClaimUntil    *time.Time
	ObservedAt    *time.Time
	EventID       string
	EventRefHash  string
	ReferenceHash string
}

func (s *Service) kvOrder(t *gorm.DB, op, id string, write bool) (Order, kvOrder, error) {
	var o Order
	var v kvOrder
	q := t
	if write {
		q = t.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	if err := q.Session(&gorm.Session{}).Take(&o, "id=? AND operator_id=? AND created_at=(SELECT created_at FROM atg_order_identities WHERE id=?)", id, op, id).Error; err != nil {
		return o, v, err
	}
	if o.Snapshot.Quote.Provider != KVoucher || o.Currency != "MYR" || !kvMinimum(o.Amount) {
		return o, v, ErrInvalid
	}
	err := q.Take(&v, "operator_id=? AND order_id=?", op, id).Error
	return o, v, err
}

func canSign(o Order, v kvOrder, at time.Time) bool {
	return o.Status == "pending" && o.CompletedAt == nil && o.ReceiptID == nil && at.Before(o.ExpiresAt) && v.ObservedAt == nil && v.State == "pending"
}

type KVForm struct {
	payments.GKash
	OrderID    string    `json:"order_id"`
	Generation int       `json:"generation"`
	ExpiresAt  time.Time `json:"expires_at"`
}

// Claim before network I/O. Both the generation and click ID are necessary:
// another tab may have refreshed a stale page, and the same click can be retried.
func (s *Service) OpenKVoucher(ctx context.Context, op, customer, id, action string, generation int) (KVForm, error) {
	if s.kv == nil || !validID(id) || !validID(action) || !validID(customer) || !validID(op) || generation < 0 {
		return KVForm{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	db := s.DB.WithContext(ctx)
	var o Order
	var v kvOrder
	err := db.Transaction(func(t *gorm.DB) error {
		var e error
		o, v, e = s.kvOrder(t, op, id, true)
		if o.CustomerID != customer {
			return ErrInvalid
		}
		if errors.Is(e, gorm.ErrRecordNotFound) && o.Snapshot.Quote.Provider == KVoucher {
			v = kvOrder{KVSummary: KVSummary{OrderID: id, State: "pending"}, OperatorID: op}
		} else if e != nil {
			return e
		}
		at, e := now(t)
		if e != nil {
			return e
		}
		if !canSign(o, v, at) || v.Generation != generation || v.ClaimUntil != nil && v.ClaimUntil.After(at) {
			return ErrKVOpen
		}
		var used bool
		if e = t.Raw("SELECT EXISTS (SELECT FROM atg_kvoucher_forms WHERE order_id=? AND action_id=?)", id, action).Scan(&used).Error; e != nil {
			return e
		}
		if used {
			return ErrKVOpen
		}
		until := at.Add(35 * time.Second)
		v.ClaimID, v.ClaimUntil = &action, &until
		return t.Save(&v).Error
	})
	if err != nil {
		return KVForm{}, err
	}
	// A crashed process cannot permanently lock an order. The signed form
	// itself is never cached, logged, or replayed from a command record.
	defer func() {
		if err != nil {
			release, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer stop()
			s.DB.WithContext(release).Exec("UPDATE atg_kvoucher_orders SET claim_id=NULL,claim_until=NULL WHERE order_id=? AND claim_id=?", id, action)
		}
	}()
	_, c, err := s.kvCredentials(db, op)
	if err != nil {
		return KVForm{}, err
	}
	if v.ProviderID == "" {
		var created payments.KVOrder
		created, err = s.kv.Create(ctx, c, id, o.Amount)
		if err != nil {
			return KVForm{}, err
		}
		v.ProviderID, v.OrderNo = created.ID.String(), created.OrderNo
		result := db.Model(&kvOrder{}).Where("order_id=? AND claim_id=? AND provider_id=''", id, action).Updates(map[string]any{"provider_id": v.ProviderID, "order_no": v.OrderNo})
		if err = result.Error; err != nil {
			return KVForm{}, err
		}
		if result.RowsAffected != 1 {
			err = ErrKVOpen
			return KVForm{}, err
		}
	} else {
		var detail payments.KVOrder
		detail, err = s.kv.Order(ctx, c, v.ProviderID, v.OrderNo, id, o.Amount)
		if err != nil {
			return KVForm{}, err
		}
		if detail.Status != "pending_payment" {
			err = s.applyKVStatus(ctx, o, detail)
			if err == nil {
				err = ErrKVOpen
			}
			return KVForm{}, err
		}
	}
	// Recheck immediately before requesting a fresh signature and once more
	// after the remote call, without holding an inventory lock over the network.
	check := func(t *gorm.DB, write bool) error {
		current, kv, e := s.kvOrder(t, op, id, write)
		if e != nil {
			return e
		}
		at, e := now(t)
		if e != nil {
			return e
		}
		if !canSign(current, kv, at) || kv.ClaimID == nil || *kv.ClaimID != action || kv.Generation != generation || kv.ClaimUntil == nil || !kv.ClaimUntil.After(at) {
			return ErrKVOpen
		}
		return nil
	}
	if err = check(db, false); err != nil {
		return KVForm{}, err
	}
	form, err := s.kv.SignForm(ctx, c, v.ProviderID)
	if err != nil {
		return KVForm{}, err
	}
	if form.Gross.Cmp(o.Amount) < 0 || generation > 0 && v.Gross.Cmp(form.Gross) != 0 {
		err = payments.ErrKVPayment
		return KVForm{}, err
	}
	err = db.Transaction(func(t *gorm.DB) error {
		if e := check(t, true); e != nil {
			return e
		}
		claim := t.Exec("INSERT INTO atg_kvoucher_forms(order_id,action_id,cart_hash) VALUES (?,?,?) ON CONFLICT DO NOTHING", id, action, form.CartHash)
		if claim.Error != nil {
			return claim.Error
		}
		if claim.RowsAffected != 1 {
			return ErrKVOpen
		}
		if e := t.Model(&v).Updates(map[string]any{"gross": form.Gross, "generation": generation + 1, "claim_id": nil, "claim_until": nil}).Error; e != nil {
			return e
		}
		return t.Model(&o).Where("next_check_at IS NULL").Update("next_check_at", gorm.Expr("LEAST(expires_at,clock_timestamp()+interval '1 minute')")).Error
	})
	if err != nil {
		return KVForm{}, err
	}
	return KVForm{GKash: form, OrderID: id, Generation: generation + 1, ExpiresAt: o.ExpiresAt}, nil
}
