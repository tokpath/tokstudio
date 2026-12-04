package commerce

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"gorm.io/gorm"
)

type TakeoverPackage struct {
	ID         string         `json:"id"`
	QuoteID    string         `json:"quote_id"`
	Name       string         `json:"name"`
	PriceMoney ledger.Decimal `json:"price_money"`
	PaidATG    ledger.Decimal `json:"paid_atg"`
	GiftATG    ledger.Decimal `json:"gift_atg"`
	Period     ledger.Period  `json:"period"`
}

func (s *Service) TakeoverPackages(ctx context.Context, tx *gorm.DB, operator string) ([]TakeoverPackage, error) {
	rows := []TakeoverPackage{}
	db := s.dbFor(ctx, tx)
	if err := db.Table("commerce_packages p").Select("p.id,p.name,q.id AS quote_id,q.price_money,q.paid_atg,q.gift_atg,q.period").Joins("JOIN commerce_package_quotes q ON q.id=p.current_quote_id").Where("p.operator_id=? AND NOT p.arbitrary_amount", operator).Order("p.id").Scan(&rows).Error; err != nil || len(rows) == 0 {
		return rows, err
	}
	base, err := takeoverPackageMonetary(ctx, db)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if paid, _, err := packagePurchaseAmount(base, rows[i].PriceMoney, rows[i].GiftATG); err == nil {
			rows[i].PaidATG = paid
		}
	}
	return rows, nil
}

// Copy the current catalog once, keeping original orders and quote versions
// untouched. Imported products start with new sales and renewals disabled.
func (s *Service) copyTakeoverPackages(ctx context.Context, t *gorm.DB, in TransferInput) error {
	var packages []packageRow
	if e := t.Where("operator_id=?", in.FromOperatorID).Order("id").Find(&packages).Error; e != nil {
		return e
	}
	if len(packages) == 0 {
		return nil
	}
	base, err := takeoverPackageMonetary(ctx, t)
	if err != nil {
		return err
	}
	for _, source := range packages {
		if source.CurrentQuoteID == nil || source.ArbitraryAmount {
			continue
		}
		var quote quoteRow
		if e := t.First(&quote, "id=?", *source.CurrentQuoteID).Error; e != nil {
			return e
		}
		id, qid := uuid.NewString(), uuid.NewString()
		copy := packageRow{ID: id, OperatorID: in.ToOperatorID, Name: source.Name, SourceOperatorID: &in.FromOperatorID, SourcePackageID: &source.ID, TakeoverID: &in.TakeoverID, CreatedAt: s.now()}
		if e := t.Create(&copy).Error; e != nil {
			return e
		}
		quote.ID, quote.PackageID, quote.OperatorID, quote.Version = qid, id, in.ToOperatorID, 1
		quote.TermsReference = fmt.Sprintf("package-terms:%s:v1", id)
		quote.CreatedAt = s.now()
		// A legacy price that cannot be converted can still be transferred.
		// Publication will require a valid price before the disabled copy is sold.
		if paid, remainder, err := packagePurchaseAmount(base, quote.PriceMoney, quote.GiftATG); err == nil {
			quote.PaidATG, quote.PaidATGRemainder = paid, remainder
		}
		if e := t.Create(&quote).Error; e != nil {
			return e
		}
		if e := t.Model(&copy).Update("current_quote_id", qid).Error; e != nil {
			return e
		}
		if e := t.Model(&subscriptionRow{}).Where("operator_id=? AND package_id=?", in.FromOperatorID, source.ID).Update("package_id", id).Error; e != nil {
			return e
		}
	}
	return nil
}

func takeoverPackageMonetary(ctx context.Context, tx *gorm.DB) (ledger.MonetarySnapshot, error) {
	base, err := ledger.RequireMonetary(ctx, tx)
	if errors.Is(err, ledger.ErrMonetaryNotReady) {
		return ledger.MonetarySnapshot{}, nil
	}
	return base.Snapshot(), err
}
