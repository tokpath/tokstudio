package portal

import (
	"errors"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

const pendingOfflineSQL = "status='pending' AND receipt_id IS NULL AND expires_at>statement_timestamp() AND snapshot->'quote'->>'provider'='offline'"

func (a *Application) overviewTaskCounts(c *gin.Context, tx *gorm.DB, actor, operator string, metrics map[string]ledger.Decimal) error {
	actions := []struct{ permission, name, query string }{
		{"payments.manage", "pending_order_work", "SELECT count(*) FROM atg_orders WHERE operator_id=? AND " + pendingOfflineSQL},
		{"payments.manage", "delivering_orders", "SELECT count(*) FROM atg_orders WHERE operator_id=? AND status='pending' AND receipt_id IS NOT NULL AND expires_at>statement_timestamp()"},
		{"payments.manage", "pending_receipt_exceptions", "SELECT count(*) FROM atg_receipts WHERE operator_id=? AND exception_code<>'' AND resolved_at IS NULL"},
		{"withdrawals.manage", "pending_commission_withdrawal_work", "SELECT count(*) FROM atg_payouts WHERE operator_id=? AND status='pending'"},
	}
	for _, v := range actions {
		if err := a.Organization.RequirePermission(c.Request.Context(), tx, actor, operator, v.permission); err != nil {
			if errors.Is(err, organization.ErrForbidden) {
				continue
			}
			return err
		}
		var n int64
		if err := tx.Raw(v.query, operator).Row().Scan(&n); err != nil {
			return err
		}
		metrics[v.name] = ledger.FromInt64(n)
	}
	return nil
}

func (a *Application) overview(c *gin.Context, tx *gorm.DB, op organization.Operator, actor string, at time.Time, summaryOnly bool) (map[string]ledger.Decimal, []any, error) {
	ctx := c.Request.Context()
	metrics := map[string]ledger.Decimal{}
	items := []any{}
	var summary struct{ ActiveCustomers, ListedPools int64 }
	err := tx.Raw(`SELECT
      (SELECT count(*) FROM organization_service_ownerships o JOIN organization_customers c ON c.id=o.customer_id
        WHERE o.operator_id=? AND o.ended_at IS NULL AND c.status='active') active_customers,
      (SELECT count(*) FROM tokenhub_model_pool_listings WHERE operator_id=? AND enabled) listed_pools`, op.ID, op.ID).Scan(&summary).Error
	if err != nil {
		return nil, nil, err
	}
	if !summaryOnly {
		metrics, err = a.Operations.Source.Metrics(ctx, tx, op.ID, at)
		if err != nil {
			return nil, nil, err
		}
	}
	metrics["active_customers"], metrics["listed_pools"] = ledger.FromInt64(summary.ActiveCustomers), ledger.FromInt64(summary.ListedPools)
	if summaryOnly {
		return metrics, items, nil
	}
	month := time.Date(at.Year(), at.Month(), 1, 0, 0, 0, 0, time.UTC)
	if op.Kind != organization.Channel {
		rows, err := operations.DirectInventory(tx, op.ID, month, at)
		if err != nil {
			return nil, nil, err
		}
		var oems, channels int64
		supplied := ledger.FromInt64(0)
		for _, r := range rows {
			supplied = supplied.Add(r.Purchased)
			if r.Active {
				if r.Kind == "oem" {
					oems++
				} else {
					channels++
				}
			}
			items = append(items, entity(r.OperatorID, "inventory", 1, r))
		}
		if op.Kind == organization.Platform {
			metrics["oems"] = ledger.FromInt64(oems)
		}
		metrics["channels"], metrics["supplied_atg"] = ledger.FromInt64(channels), supplied
	}
	if op.Kind == organization.Platform {
		delete(metrics, "stock_atg")
		delete(metrics, "stock_held_atg")
		delete(metrics, "active_customers")
		delete(metrics, "listed_pools")
		if err = a.platformHealth(c, tx, op.ID, actor, metrics, &items); err != nil {
			return nil, nil, err
		}
		return metrics, items, nil
	}
	if op.Kind == organization.Channel && op.ParentOperatorID != nil && *op.ParentOperatorID == a.Installation.OperatorID {
		var external ledger.Decimal
		if err = tx.Raw(`SELECT coalesce(-sum(e.amount),0)
          FROM ledger_accounts a JOIN ledger_entries e ON e.account_id=a.id JOIN ledger_journal_identities k ON k.id=e.journal_id
          JOIN ledger_journals j ON j.id=k.id AND j.created_at=k.created_at
          WHERE a.operator_id=? AND a.purpose='procurement:atg' AND a.operator_id=a.owner_id
          AND j.kind IN ('external_wallet_credit','external_wallet_debit') AND e.created_at>=? AND e.created_at<?`, op.ID, month, at).Row().Scan(&external); err != nil {
			return nil, nil, err
		}
		metrics["external_atg"] = external
		if err = a.Organization.RequireOperatorOwner(ctx, tx, actor, op.ID); err == nil {
			var keys int64
			if err = tx.Model(&partnerCredential{}).Where("operator_id=? AND revoked_at IS NULL", op.ID).Count(&keys).Error; err != nil {
				return nil, nil, err
			}
			metrics["active_partner_keys"] = ledger.FromInt64(keys)
		} else if !errors.Is(err, organization.ErrForbidden) {
			return nil, nil, err
		}
	} else {
		var sold ledger.Decimal
		if err = tx.Raw("SELECT coalesce(sum(quantity),0) FROM atg_orders WHERE operator_id=? AND completed_at>=? AND completed_at<?", op.ID, at.Truncate(24*time.Hour), at).Row().Scan(&sold); err != nil {
			return nil, nil, err
		}
		metrics["today_sold_atg"] = sold
	}
	return metrics, items, a.overviewTaskCounts(c, tx, actor, op.ID, metrics)
}

func (a *Application) platformHealth(c *gin.Context, tx *gorm.DB, operator, actor string, metrics map[string]ledger.Decimal, items *[]any) error {
	ctx := c.Request.Context()
	if err := a.Organization.RequirePermission(ctx, tx, actor, operator, "platform.manage"); err == nil {
		var n int64
		if err = tx.Raw(taskExceptionsSQL + " SELECT count(*) FROM exceptions").Row().Scan(&n); err != nil {
			return err
		}
		metrics["task_exceptions"] = ledger.FromInt64(n)
	} else if !errors.Is(err, organization.ErrForbidden) {
		return err
	}
	if err := a.Organization.RequirePermission(ctx, tx, actor, operator, "catalog.manage"); err != nil {
		if errors.Is(err, organization.ErrForbidden) {
			return nil
		}
		return err
	}
	var n int64
	if err := tx.Table("tokenhub_public_models").Where("archived_at IS NULL").Count(&n).Error; err != nil {
		return err
	}
	metrics["public_models"] = ledger.FromInt64(n)
	var routes []struct{ ID, Pool, PoolID, Model string }
	err := tx.Raw(`SELECT u.id,p.name pool,p.id AS pool_id,m.call_name model FROM tokenhub_route_health h
       JOIN tokenhub_upstreams u ON u.id=h.upstream_id
       JOIN tokenhub_public_models m ON m.id=u.public_model_id
       JOIN tokenhub_model_pools p ON p.id=m.pool_id
       WHERE h.circuit='open' AND u.definition->>'enabled'='true' AND m.archived_at IS NULL
       ORDER BY p.name,m.call_name,u.id`).Scan(&routes).Error
	if err != nil {
		return err
	}
	metrics["open_routes"] = ledger.FromInt64(int64(len(routes)))
	for _, r := range routes {
		*items = append(*items, entity(r.ID, "open_route", 1, gin.H{"pool": r.Pool, "pool_id": r.PoolID, "model": r.Model}))
	}
	return nil
}
