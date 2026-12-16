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

func readLegacyPriceFingerprint(tx *gorm.DB, before *string) error {
	var legacy bool
	err := tx.Raw(`SELECT to_regclass('ledger_grants') IS NOT NULL
		AND to_regclass('tokenhub_official_model_prices') IS NOT NULL
		AND to_regclass('portal_installation') IS NOT NULL`).Row().Scan(&legacy)
	if err != nil || !legacy {
		return err
	}
	return tx.Raw(cutoverPriceFingerprint).Row().Scan(before)
}

// Compare the inputs to the platform resolver across the whole legacy
// upgrade, including model migrations before the ledger checks. Hash complete
// rules, not displayed rounded rates. Routing and storefront settings may
// change independently. No customer-specific price or pool name is assumed.
const cutoverPriceFingerprint = `
WITH facts AS (
 SELECT 'scope' AS kind,id::text,operator_id::text AS data FROM portal_installation WHERE id='platform'
 UNION ALL
 SELECT 'model',id,jsonb_build_array(pool_id,call_name,definition->'billing')::text FROM tokenhub_public_models
 UNION ALL
 -- Legacy versions have no publication guard. Ignore only a null placeholder
 -- introduced by the upgrade. Real guards and every actual rate remain hashed.
 SELECT 'version',id,CASE WHEN to_jsonb(v)->'operation_guard' = 'null'::jsonb
    THEN (to_jsonb(v)-'operation_guard')::text ELSE to_jsonb(v)::text END
 FROM tokenhub_model_price_versions v
 UNION ALL
 SELECT 'official',id,to_jsonb(o)::text FROM tokenhub_official_model_prices o
)
SELECT CASE WHEN count(*) FILTER (WHERE kind='scope')=0 THEN '' ELSE encode(sha256(string_agg(
 sha256(convert_to(jsonb_build_array(kind,id,data)::text,'UTF8')), ''::bytea ORDER BY kind,id
)),'hex') END FROM facts`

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
    WHERE c.operator_id=o.id AND c.unit='ATG' AND c.purpose IN ('customer:atg:external','customer:atg:ordinary')),0)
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
