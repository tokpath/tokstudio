package portal

import (
	"context"
	_ "embed"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

type RetailSite struct{ OperatorID, BrandID string }

func (a *Application) storefrontBrand() string {
	if a.Retail.BrandID != "" {
		return a.Retail.BrandID
	}
	return a.Installation.BrandID
}

//go:embed retail_cutover.sql
var retailCutover string

// InstallRetail is an installation step. The marker, account transfers, job
// boundaries and new storefront are committed together, even after a retry.
// An unresolved legacy liability must not disappear in a unit conversion.
func InstallRetail(ctx context.Context, db *gorm.DB, installed Installation) error {
	return db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended('portal.bootstrap',0))").Error; err != nil {
			return err
		}
		var count int64
		if err := tx.Table("atg_cutover").Where("id='retail'").Count(&count).Error; err != nil || count != 0 {
			return err
		}
		if err := tx.Exec(`LOCK TABLE organization_customers,organization_service_ownerships,usage_keys,ledger_accounts IN SHARE ROW EXCLUSIVE MODE`).Error; err != nil {
			return err
		}
		if err := tx.Exec(`CREATE TEMP TABLE retail_customers ON COMMIT DROP AS
   SELECT customer_id,version FROM organization_service_ownerships WHERE ended_at IS NULL AND operator_id=?`, installed.OperatorID).Error; err != nil {
			return err
		}
		var blocked bool
		if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM ledger_accounts WHERE
   (unit='MONEY' AND balance<>0 AND purpose IN ('customer:money','commission:available','commission:frozen'))
   OR (held>0 AND (purpose='procurement:atg' OR owner_id IN (SELECT customer_id FROM retail_customers))))
   OR EXISTS(SELECT 1 FROM commerce_orders WHERE status IN ('pending','partial','paid'))
   OR EXISTS(SELECT 1 FROM usage_requests WHERE customer_id IN (SELECT customer_id FROM retail_customers)
    AND status IN ('accepted','executing','submitted','awaiting_usage'))`).Scan(&blocked).Error; err != nil {
			return err
		}
		if blocked {
			return errors.New("ATG cutover postponed: settle legacy money, pending purchases and in-flight reservations first")
		}
		org := organization.New(db)
		p, err := org.GetOperator(ctx, tx, installed.OperatorID)
		if err != nil {
			return err
		}
		site, err := org.CreateOperator(ctx, tx, organization.CreateOperatorInput{ActorStaffID: installed.OwnerStaffID, ParentOperatorID: p.ID, Kind: organization.OEM, Name: "TokPath", BrandName: "TokPath", LegalName: p.LegalName})
		if err != nil {
			return err
		}
		if err = tx.Exec("INSERT INTO atg_cutover(id,operator_id,brand_id) VALUES('retail',?,?)", site.Operator.ID, site.Brand.ID).Error; err != nil {
			return err
		}
		book := ledger.New(db)
		var customers []string
		if err = tx.Table("retail_customers").Order("customer_id").Pluck("customer_id", &customers).Error; err != nil {
			return err
		}
		transfer := uuid.NewString()
		for _, id := range customers {
			if _, err = book.TransferCustomerAssets(ctx, tx, ledger.CustomerTransfer{
				CustomerID: id, FromOperatorID: p.ID, ToOperatorID: site.Operator.ID, ActorID: installed.OwnerStaffID,
				TakeoverID: transfer, At: time.Now().UTC(), Evidence: "atg_retail_cutover",
			}); err != nil {
				return err
			}
		}
		if err = tx.Exec(retailCutover).Error; err != nil {
			return err
		}
		return openingStock(ctx, tx, book, installed.OwnerStaffID)
	})
}

// Before the change, a sale reduced the seller's stock only as tokens were
// used. Deduct the outstanding quantity once, including the balances of
// downstream resellers. Never cancel earned customer credit or go negative.
func openingStock(ctx context.Context, tx *gorm.DB, book *ledger.Service, actor string) error {
	var rows []struct {
		OperatorID       string
		Original, Issued ledger.Decimal
	}
	if err := tx.Raw(`SELECT o.id AS operator_id,coalesce(a.balance,0) AS original,
  coalesce((SELECT sum(c.balance) FROM ledger_accounts c
    LEFT JOIN ledger_grants g ON g.account_id=c.id
    WHERE c.operator_id=o.id AND c.unit='ATG' AND c.purpose LIKE 'customer:atg:%'
    AND (g.expires_at IS NULL OR g.expires_at>now())),0)
   + coalesce((SELECT sum(b.balance) FROM organization_operators child
      JOIN ledger_accounts b ON b.operator_id=child.id AND b.owner_id=child.id AND b.purpose='procurement:atg'
      WHERE child.parent_operator_id=o.id AND b.unit='ATG'),0) AS issued
  FROM organization_operators o LEFT JOIN ledger_accounts a ON a.operator_id=o.id AND a.owner_id=o.id AND a.purpose='procurement:atg' AND a.unit='ATG'
  WHERE o.kind<>'platform' ORDER BY o.id`).Scan(&rows).Error; err != nil {
		return err
	}
	for _, r := range rows {
		delta := r.Issued
		if r.Original.Cmp(delta) < 0 {
			delta = r.Original
		}
		if delta.Sign() > 0 {
			if _, err := book.MoveStock(ctx, tx, r.OperatorID, actor, "opening", "opening", r.OperatorID, "", delta.Neg()); err != nil {
				return err
			}
		}
		if err := tx.Exec("INSERT INTO atg_opening_stock(operator_id,original_atg,issued_atg,deducted_atg) VALUES(?,?,?,?)", r.OperatorID, r.Original, r.Issued, delta).Error; err != nil {
			return err
		}
	}
	return nil
}
