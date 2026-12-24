package atg

import (
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"gorm.io/gorm"
)

// TransactionID strips the provider and log index, never exposing non-chain
// payment references to the storefront.
func TransactionID(ref string) string {
	if !usdtReference(ref) {
		return ""
	}
	parts := strings.Split(ref, ":")
	if len(parts) != 3 {
		return ""
	}
	return parts[1]
}

// No transaction credit, stock mutation or order-specific scheduled job.
// Database time and the block timestamp bound the exact same match as posting.
func (w wallet) observe(t *gorm.DB, at time.Time, page usdt.Page) error {
	for _, seen := range page.Observed {
		if !positive(seen.Amount) || TransactionID(seen.Reference) == "" || seen.At.Before(w.StartedAt) || seen.At.After(at.Add(5*time.Second)) {
			continue
		}
		if e := t.Exec(`UPDATE atg_orders SET chain_reference=?,chain_seen_at=?
          WHERE `+usdtWalletSQL+` AND operator_id=? AND amount=? AND currency='USDT'
            AND created_at<=? AND created_at>=? AND receipt_id IS NULL AND chain_seen_at IS NULL
            AND NOT EXISTS (SELECT 1 FROM atg_receipts r WHERE r.order_id=atg_orders.id)`,
			seen.Reference, seen.At, w.Provider, w.Address, w.OperatorID, seen.Amount, seen.At, seen.At.Add(-paymentWindow-usdtGrace)).Error; e != nil {
			return e
		}
	}
	if page.Partial || page.Backoff {
		return nil
	}
	// BSC scans every finalized log in order. A provisional log missing
	// from the finalized range can be orphaned. A deferred proof is still
	// outstanding, even when the shared cursor has advanced past it.
	scope := func() *gorm.DB {
		return t.Model(&Order{}).Where(usdtWalletSQL, w.Provider, w.Address).
			Where("chain_seen_at IS NOT NULL AND receipt_id IS NULL")
	}
	clear := map[string]any{"chain_reference": "", "chain_seen_at": nil}
	if w.Provider == usdt.BSC {
		return scope().Where(`chain_seen_at<=? AND NOT EXISTS (
            SELECT 1 FROM atg_usdt_retries r WHERE r.provider=? AND r.address=? AND r.reference=atg_orders.chain_reference)`,
			page.Through.Add(-10*time.Second), w.Provider, w.Address).Updates(clear).Error
	}
	for _, ref := range page.Dropped {
		if e := scope().Where(`chain_reference LIKE ? AND NOT EXISTS (
            SELECT 1 FROM atg_usdt_retries r WHERE r.provider=? AND r.address=? AND r.reference=?)`,
			ref+":%", w.Provider, w.Address, ref).Updates(clear).Error; e != nil {
			return e
		}
	}
	return nil
}
