package commerce

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

func TestPostgresPackagePurchaseAmountRequiresEffectiveRatio(t *testing.T) {
	db := integrationDB(t)
	ctx := t.Context()
	owner := uuid.NewString()
	platform, err := organization.New(db).BootstrapPlatform(ctx, nil, organization.BootstrapInput{BrandName: "Brand", OperatorName: "Platform", OwnerStaffID: owner})
	if err != nil {
		t.Fatal(err)
	}
	s := New(db)
	in := PublishPackageInput{ActorStaffID: owner, OperatorID: platform.Operator.ID, Name: "Monthly", PriceMoney: d("3.123456789012345679"), PaidATG: d("400"), GiftATG: d("1"), Period: ledger.Month, NewPurchaseEnabled: true}
	for _, setting := range []string{"atg_per_unit=1.25", "effective_at=clock_timestamp()+interval '1 hour'"} {
		if err := db.Exec("UPDATE ledger_monetary_settings SET " + setting + " WHERE id='platform'").Error; err != nil {
			t.Fatal(err)
		}
		if _, err := s.PublishPackage(ctx, nil, in); !errors.Is(err, ledger.ErrMonetaryNotReady) {
			t.Fatal("package accepted before the ratio took effect", err)
		}
	}
	if err := db.Exec("UPDATE ledger_monetary_settings SET effective_at=clock_timestamp()-interval '1 second' WHERE id='platform'").Error; err != nil {
		t.Fatal(err)
	}
	first, err := s.PublishPackage(ctx, nil, in)
	if err != nil || first.Version != 1 || first.PaidATG.String() != "3.904320986265432098" || first.GiftATG.String() != "1" {
		t.Fatal("package did not use the effective ratio and separate gift", first, err)
	}
	stored, err := s.GetQuote(ctx, nil, first.ID)
	if err != nil || stored.PaidATGRemainder != "3/4000000000000000000" {
		t.Fatal("sub-atom calculation was lost", stored, err)
	}
	in.PackageID, in.ExpectedVersion, in.PriceMoney = first.PackageID, first.Version, d("4.8")
	in.PaidATG = ledger.Zero()
	next, err := s.PublishPackage(ctx, nil, in)
	if err != nil || next.Version != 2 || next.PaidATG.String() != "6" {
		t.Fatal("revision did not derive the purchase amount", next, err)
	}
	in.ExpectedVersion, in.PriceMoney, in.GiftATG = next.Version, d("79999999999999999999"), d("2")
	if _, err := s.PublishPackage(ctx, nil, in); !errors.Is(err, ErrInvalidInput) {
		t.Fatal("accepted a purchase and gift whose total exceeds the ledger limit", err)
	}
}

func TestPostgresLegacyPackagePurchasesRequireRepublication(t *testing.T) {
	f := setup(t)
	f.seed(t, "customer:money", "160")
	order := f.order(t, "accepted-before-upgrade", "80", "0")
	legacy := f.publishLegacyQuote(t, 2, "80", "90")
	if err := f.db.Model(&orderRow{}).Where("id=?", order.ID).Updates(map[string]any{"quote_id": legacy.ID, "paid_atg": legacy.PaidATG}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.CreateOrder(f.ctx, nil, CreateOrderInput{CustomerID: f.customer, OperatorID: f.operator, QuoteID: legacy.ID, BusinessKey: "renewed-purchase-after-upgrade", ExpectedOwnershipVersion: 1}); !errors.Is(err, ErrPackagePurchaseOutOfDate) {
		t.Fatal("legacy quote was reused for a new purchase", err)
	}
	if _, err := f.s.Fulfill(f.ctx, nil, order.ID, "worker:delivery"); err != nil {
		t.Fatal("the accepted order failed to deliver", err)
	}
	if _, err := f.s.EnableAutoRenewal(f.ctx, nil, f.customer, order.ID, "new checkout consent", false); !errors.Is(err, ErrPackagePurchaseOutOfDate) {
		t.Fatal("legacy quote received a new renewal authorization", err)
	}
	sub, err := f.s.EnableCheckoutAutoRenewal(f.ctx, nil, f.customer, order.ID, "consent recorded before upgrade", false)
	if err != nil || sub.AuthorizedQuoteID != legacy.ID {
		t.Fatal("the accepted checkout consent was lost", sub, err)
	}
	if err := f.s.RecordRenewalNotice(f.ctx, nil, sub.ID, legacy.ID, sub.NextDueAt, "test notification delivered"); err != nil {
		t.Fatal(err)
	}
	f.s.databaseFulfillmentClock = false
	f.s.now = func() time.Time { return sub.NextDueAt.Add(time.Minute) }
	result, err := f.s.RenewSubscription(f.ctx, nil, sub.ID)
	if err != nil || result.Order == nil || result.Order.PaidATG.Cmp(legacy.PaidATG) != 0 {
		t.Fatal("existing renewal terms were not honored", result, err)
	}
	better := f.publishLegacyQuote(t, 3, "70", "95")
	if RequiresRenewalConfirmation(legacy, better) {
		t.Fatal("the replacement fixture must be an improvement under legacy rules")
	}
	sub, err = f.s.GetSubscription(f.ctx, nil, f.customer, sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.s.ConfirmRenewal(f.ctx, nil, f.customer, sub.ID, better.ID, "change to better legacy terms", sub.Version, false); !errors.Is(err, ErrPackagePurchaseOutOfDate) {
		t.Fatal("a different legacy quote was accepted after upgrade", err)
	}
	result, err = f.s.RenewSubscription(f.ctx, nil, sub.ID)
	if err != nil || result.Status != "package_purchase_out_of_date" || result.Order != nil {
		t.Fatal("auto renewal switched to a different legacy quote", result, err)
	}
	current, err := f.s.GetSubscription(f.ctx, nil, f.customer, sub.ID)
	if err != nil || current.Status != "active" || current.AuthorizedQuoteID != legacy.ID {
		t.Fatal("legacy subscription changed while awaiting republication", current, err)
	}
}

func TestPostgresTakeoverCopiesLegacyPackageAtEffectiveRatio(t *testing.T) {
	f := setup(t)
	legacy := f.publishLegacyQuote(t, 2, "80", "90")
	recipient, err := f.org.CreateOperator(f.ctx, nil, organization.CreateOperatorInput{ActorStaffID: f.owner, ParentOperatorID: f.operator, Kind: organization.Channel, Name: "Receiving operator"})
	if err != nil {
		t.Fatal(err)
	}
	preview, err := f.s.TakeoverPackages(f.ctx, nil, f.operator)
	if err != nil || len(preview) != 1 || preview[0].PaidATG.String() != "100" {
		t.Fatal("copied package preview did not reflect the conversion", preview, err)
	}
	if err := f.db.Transaction(func(tx *gorm.DB) error {
		return f.s.copyTakeoverPackages(f.ctx, tx, TransferInput{FromOperatorID: f.operator, ToOperatorID: recipient.Operator.ID, TakeoverID: uuid.NewString()})
	}); err != nil {
		t.Fatal(err)
	}
	var copies []packageRow
	err = f.db.Where("operator_id=? AND source_package_id=?", recipient.Operator.ID, legacy.PackageID).Find(&copies).Error
	if err != nil || len(copies) != 1 || copies[0].NewPurchaseEnabled || copies[0].RenewalEnabled || copies[0].CurrentQuoteID == nil {
		t.Fatal("legacy package was not copied as disabled", copies, err)
	}
	copy, err := f.s.GetQuote(f.ctx, nil, *copies[0].CurrentQuoteID)
	if err != nil || copy.PaidATG.Cmp(preview[0].PaidATG) != 0 || copy.GiftATG.Cmp(legacy.GiftATG) != 0 {
		t.Fatal("copied quote did not have the recalculated purchase and original gift", copy, err)
	}
	source, err := f.s.GetQuote(f.ctx, nil, legacy.ID)
	if err != nil || source.PaidATG.String() != "90" {
		t.Fatal("copy modified a historic quote", source, err)
	}
}

func (f fixture) publishLegacyQuote(t *testing.T, version int64, price, paid string) PackageQuote {
	t.Helper()
	q := quoteRow(f.quote)
	q.ID, q.Version, q.PriceMoney, q.PaidATG, q.PaidATGRemainder = uuid.NewString(), version, d(price), d(paid), ""
	if err := f.db.Create(&q).Error; err != nil {
		t.Fatal(err)
	}
	if err := f.db.Model(&packageRow{}).Where("id=?", q.PackageID).Update("current_quote_id", q.ID).Error; err != nil {
		t.Fatal(err)
	}
	return PackageQuote(q)
}
