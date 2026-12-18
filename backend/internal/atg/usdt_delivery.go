package atg

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"gorm.io/gorm"
)

var ErrUnmatched = errors.New("payment does not match an order")

func usdtReference(reference string) bool {
	value := strings.ToLower(strings.TrimSpace(reference))
	return strings.HasPrefix(value, "trc20:") || strings.HasPrefix(value, "bep20:")
}

func (o Order) ReceiptDeadline() time.Time {
	if usdt.Supported(o.Snapshot.Quote.Provider) {
		return o.ExpiresAt.Add(usdtGrace)
	}
	return o.ExpiresAt
}

func (o Order) receiptStart() time.Time {
	if usdt.Supported(o.Snapshot.Quote.Provider) {
		return o.CreatedAt
	}
	return o.CreatedAt.Truncate(time.Second)
}

// Only called with finalized token events from the chain reader. No payment
// method, browser or management API can submit a chain transaction as proof.
func (s *Service) recordDeposit(ctx context.Context, t *gorm.DB, w wallet, d usdt.Deposit) error {
	if !positive(d.Amount) || !usdt.Supported(w.Provider) || !usdtReference(d.Reference) || d.PaidAt.IsZero() {
		return ErrReceipt
	}
	if err := lock(t, "receipt:"+w.OperatorID+":"+d.Reference); err != nil {
		return err
	}
	var prev Payment
	err := t.Where("provider=? AND reference=?", w.Provider, d.Reference).Take(&prev).Error
	if err == nil {
		if prev.OperatorID != w.OperatorID || prev.ReceivingAddress != w.Address || prev.Amount.Cmp(d.Amount) != 0 || prev.PaidAt == nil || !prev.PaidAt.Equal(d.PaidAt) {
			return ErrReceipt
		}
		return nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return err
	}
	at, err := now(t)
	if err != nil {
		return err
	}
	if d.PaidAt.After(at.Add(5 * time.Second)) {
		return ErrReceipt
	}
	var ids []string
	if err = t.Model(&Order{}).Where(usdtWalletSQL, w.Provider, w.Address).
		Where("operator_id=? AND currency='USDT' AND amount=? AND created_at<=? AND created_at>=?", w.OperatorID, d.Amount, d.PaidAt, d.PaidAt.Add(-paymentWindow-amountIsolation)).
		Limit(2).Pluck("id", &ids).Error; err != nil {
		return err
	}
	if len(ids) != 1 {
		// Keep the full on-chain precision, including unexpected 18-place BSC
		// transfers. Never split, add up, round or assign by approximate time.
		p := Payment{ID: uuid.NewString(), OperatorID: w.OperatorID, Reference: d.Reference, ReceivingAddress: w.Address, Currency: "USDT",
			Amount: d.Amount, Provider: w.Provider, PaidAt: &d.PaidAt, CreatedAt: at, ExceptionCode: "unmatched"}
		return t.Omit("OrderID").Create(&p).Error
	}
	_, err = s.recordPaid(ctx, t, w.OperatorID, "", Receipt{OrderID: ids[0], Reference: d.Reference, Currency: "USDT", Amount: d.Amount, PaidAt: d.PaidAt}, w.Provider, nil)
	return err
}

// The old hold has already been released. Post the entire sale, commissions
// and qualification in a savepoint, using exactly the original commercial
// terms. A failed attempt must leave proof of payment and nothing issued.
func (s *Service) autoSupplement(ctx context.Context, t *gorm.DB, o *Order, p *Payment, at time.Time) error {
	if p.Provider != o.Snapshot.Quote.Provider || p.ReceivingAddress != o.Snapshot.Address || p.OrderID != o.ID || !p.eligible(*o) {
		return ErrReceipt
	}
	o.ReceiptID = &p.ID
	candidate := *o
	err := t.Transaction(func(tx *gorm.DB) error { return s.deliver(ctx, tx, &candidate, "system:usdt-supplement", at, true) })
	if err != nil {
		o.DeliveryError = "posting_failed"
		switch {
		case errors.Is(err, ErrCampaign):
			o.DeliveryError = "campaign"
		case errors.Is(err, ErrStock):
			o.DeliveryError = "stock"
		}
		return t.Save(o).Error
	}
	*o = candidate
	p.Supplied, p.ResolvedAt, p.ExceptionCode = true, &at, ""
	return t.Save(p).Error
}
