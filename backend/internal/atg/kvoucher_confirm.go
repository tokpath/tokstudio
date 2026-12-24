package atg

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
)

// Authenticate the raw body, bind every supplied identifier, then persist
// evidence and wake the normal confirmation worker in one transaction.
// A signed event is a hint, never an instruction to credit the customer.
func (s *Service) NotifyKVoucher(ctx context.Context, op string, h http.Header, raw []byte) error {
	if !validID(op) || s.kv == nil {
		return ErrInvalid
	}
	db := s.DB.WithContext(ctx)
	_, c, e := s.kvCredentials(db, op)
	if e != nil {
		return e
	}
	event, e := payments.ReadKVEvent(c.HookSecret, h, raw)
	if e != nil {
		return ErrInvalid
	}
	switch event.Event {
	case "order.payment_verified", "order.completed", "order.rejected", "order.expired", "order.refunded":
	default:
		return nil
	}
	data := event.Data
	var key KVSummary
	query := db.Select("order_id").Where("operator_id=?", op)
	if data.OrderNo != "" {
		query = query.Where("order_no=?", data.OrderNo)
	} else {
		query = query.Where("provider_id=?", data.ID.String())
	}
	e = query.Take(&key).Error
	// Merchants can also use KVoucher outside TokPath.
	if errors.Is(e, gorm.ErrRecordNotFound) {
		return nil
	}
	if e != nil {
		return e
	}
	return db.Transaction(func(t *gorm.DB) error {
		o, v, err := s.kvOrder(t, op, key.OrderID, true)
		if err != nil {
			return err
		}
		if data.ID != "" && data.ID.String() != v.ProviderID || data.Metadata.Reference != "" && data.Metadata.Reference != o.ID ||
			data.OrderNo != "" && data.OrderNo != v.OrderNo || v.Generation == 0 {
			return ErrInvalid
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		updates := map[string]any{}
		if event.Event == "order.payment_verified" {
			if event.Gross.Sign() > 0 && event.Gross.Cmp(v.Gross) != 0 ||
				event.RefHash != "" && v.EventRefHash != "" && event.RefHash != v.EventRefHash {
				return ErrInvalid
			}
			if v.EventID != "" {
				return nil
			}
			// An event ID can belong to only one original order.
			if err = lock(t, "kv-event:"+op+":"+event.EventID); err != nil {
				return err
			}
			var exists bool
			if err = t.Raw("SELECT EXISTS (SELECT FROM atg_kvoucher_orders WHERE operator_id=? AND event_id=?)", op, event.EventID).Scan(&exists).Error; err != nil {
				return err
			}
			if exists {
				return ErrInvalid
			}
			updates["event_id"] = event.EventID
			updates["event_ref_hash"] = event.RefHash
			updates["observed_at"] = at
		} else if event.Event == "order.refunded" {
			// Reversals are not automatic. Flag the original receipt for staff.
			if v.State == "refunded" {
				return nil
			}
			if o.ReceiptID != nil {
				if err = t.Model(&Payment{}).Where("id=? AND operator_id=? AND exception_code=''", *o.ReceiptID, op).Update("exception_code", "channel_refunded").Error; err != nil {
					return err
				}
			}
			if err = t.Model(&v).Update("state", "refunded").Error; err != nil {
				return err
			}
			o.NextCheckAt = nil
			if o.Status == "pending" && o.ReceiptID == nil {
				return s.closeLocked(ctx, t, &o, at)
			}
			return t.Model(&o).Update("next_check_at", nil).Error
		} else if o.ReceiptID != nil || v.State == "verified" || v.State == "confirming" && o.NextCheckAt != nil {
			return nil
		}
		if v.State == "refunded" {
			return nil
		}
		updates["state"] = "confirming"
		if err = t.Model(&v).Updates(updates).Error; err != nil {
			return err
		}
		return t.Model(&o).Update("next_check_at", at).Error
	})
}

func (s *Service) checkKVoucher(ctx context.Context, o Order) error {
	db := s.DB.WithContext(ctx)
	_, c, err := s.kvCredentials(db, o.OperatorID)
	if err != nil {
		return err
	}
	var v kvOrder
	if err = db.Take(&v, "order_id=? AND operator_id=?", o.ID, o.OperatorID).Error; err != nil {
		return err
	}
	if v.State == "refunded" || v.State == "verified" {
		return nil
	}
	d, err := s.kv.Order(ctx, c, v.ProviderID, v.OrderNo, v.OrderID, o.Amount)
	if err != nil {
		return err
	}
	return s.applyKVStatus(ctx, o, d)
}

// The network read precedes the transaction. Take the same local locks as a
// browser reopen, expiry or webhook, then re-read the evidence before posting.
func (s *Service) applyKVStatus(ctx context.Context, original Order, d payments.KVOrder) error {
	return s.DB.WithContext(ctx).Transaction(func(t *gorm.DB) error {
		o, v, err := s.kvOrder(t, original.OperatorID, original.ID, true)
		if err != nil {
			return err
		}
		if o.ReceiptID != nil || v.State == "verified" || v.State == "refunded" {
			return nil
		}
		if v.ProviderID != d.ID.String() || v.OrderNo != d.OrderNo {
			return ErrReceipt
		}
		at, err := now(t)
		if err != nil {
			return err
		}
		change := func(state string) error {
			if state == v.State {
				return nil
			}
			return t.Model(&v).Update("state", state).Error
		}
		switch d.Status {
		case "pending_payment":
			return nil
		case "expired", "rejected", "refunded":
			state := d.Status
			for _, item := range d.Timeline {
				switch item.Status {
				case "payment_verified", "pins_loaded", "completed", "refunded":
					state = "review"
				}
			}
			// GKash allocates payment_ref when a form is signed, even if the
			// buyer never pays. Only verified payment events and the status
			// history contradict a clean rejection or expiry.
			if v.ObservedAt != nil {
				state = "review"
			}
			if err = change(state); err != nil {
				return err
			}
			o.NextCheckAt = nil
			if o.Status == "pending" {
				return s.closeLocked(ctx, t, &o, at)
			}
			return t.Model(&o).Update("next_check_at", nil).Error
		case "payment_verified", "completed":
			if v.ObservedAt == nil {
				return change("confirming")
			}
			if !d.MatchesPayment(o.Amount, v.Gross, v.EventRefHash) {
				return change("review")
			}
		default:
			return change("confirming")
		}
		// The first trustworthy evidence bounds payment time. A delayed callback
		// must not overwrite earlier proof, nor reset the 15-minute inventory hold.
		observed := *v.ObservedAt
		for _, entry := range d.Timeline {
			if entry.Status != "payment_verified" {
				continue
			}
			first, e := time.Parse(time.RFC3339Nano, entry.At)
			if e == nil && !first.Before(o.receiptStart()) && first.Before(observed) {
				observed = first
			}
		}
		ref := d.ReferenceHash()
		if err = lock(t, "kv-ref:"+o.OperatorID+":"+ref); err != nil {
			return err
		}
		var used bool
		if err = t.Raw("SELECT EXISTS (SELECT FROM atg_kvoucher_orders WHERE operator_id=? AND reference_hash=? AND order_id<>?)", o.OperatorID, ref, o.ID).Scan(&used).Error; err != nil {
			return err
		}
		if used {
			return change("review")
		}
		if err = t.Model(&v).Updates(map[string]any{"state": "verified", "reference_hash": ref}).Error; err != nil {
			return err
		}
		proof := Receipt{OrderID: o.ID, Reference: "kvoucher:" + v.OrderNo, Currency: o.Currency, Amount: o.Amount, PaidAt: observed}
		_, err = s.recordPaid(ctx, t, o.OperatorID, "", proof, KVoucher, v.ObservedAt)
		return err
	})
}
