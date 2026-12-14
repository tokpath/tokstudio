package operations

import (
	"context"
	"errors"

	"gorm.io/gorm"
)

var ErrInvoiceCurrency = errors.New("invoice: purchases must have the same currency")

type ATGInvoiceSource struct{}

// Invoice only what the buyer paid, in the original currency. Lock the source
// through submission so that reversing a supply and issuing cannot race.
func (ATGInvoiceSource) InvoiceBasis(ctx context.Context, tx *gorm.DB, operator, customer, order string) (InvoiceBasis, error) {
	var out InvoiceBasis
	err := tx.WithContext(ctx).Raw(`SELECT id AS order_id, amount AS eligible_money, currency
 FROM atg_orders WHERE id=? AND operator_id=? AND customer_id=? AND completed_at IS NOT NULL FOR SHARE`, order, operator, customer).Scan(&out).Error
	return out, err
}
func (ATGInvoiceSource) ProcurementInvoiceBasis(ctx context.Context, tx *gorm.DB, supplier, buyer, order string) (InvoiceBasis, error) {
	var out InvoiceBasis
	err := tx.WithContext(ctx).Raw(`SELECT id AS order_id,amount AS eligible_money,currency
 FROM atg_supplies WHERE id=? AND supplier_id=? AND buyer_id=? AND reversed_at IS NULL FOR SHARE`, order, supplier, buyer).Scan(&out).Error
	return out, err
}
