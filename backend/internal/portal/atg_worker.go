package portal

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg"
	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"gorm.io/gorm"
)

// There is one deadline per pending order. An INSERT wakes the timer after
// commit. Re-read the indexed minimum after reconnect or an early closure.
// The long safety interval covers dropped notifications without creating jobs.
func (a *Application) runATGOrders(ctx context.Context, wake <-chan struct{}, report func(string, error)) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-wake:
		}
		wait, err := a.ATG.ExpiryDelay(ctx)
		if err == nil && wait <= 0 {
			var count int
			count, err = a.ATG.Expire(ctx, 200)
			wait = 100 * time.Millisecond
			if count == 0 {
				// Another worker may have the earliest due rows locked.
				wait = 2 * time.Second
			}
		}
		if err != nil {
			wait = 10 * time.Second
		}
		report("atg_order_deadline", err)
		timer.Reset(wait)
	}
}

func (a *Application) stockAlerts(ctx context.Context) error {
	return a.ATG.CheckStock(ctx, func(tx *gorm.DB, stock atg.Stock) error {
		key := "risk:atg-stock:" + uuid.NewString()
		text := "可售 ATG 已用完。请联系上级补货。已发放的 ATG 仍可调用模型。"
		if stock.Available.Sign() > 0 {
			text = "按近期实际出库量计算，当前可售 ATG 不足七天。请及时补货。"
		}
		return a.emitATGAlert(ctx, tx, operations.Notification{BusinessKey: key, OperatorID: stock.OperatorID, Title: "ATG 库存不足", Body: text, Reference: "atg:inventory"})
	})
}

func (a *Application) usdtAlert(ctx context.Context, operator, provider string) error {
	title := "USDT-TRC20 到账核验延迟"
	if provider == usdt.BSC {
		title = "USDT-BEP20 到账核验延迟"
	}
	// One in-app notice per network, operator and UTC day, even during
	// an outage affecting multiple wallets or transactions.
	return a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return a.emitATGAlert(ctx, tx, operations.Notification{
			BusinessKey: "risk:usdt:" + provider + ":" + time.Now().UTC().Format(time.DateOnly),
			OperatorID:  operator, Title: title, Reference: "atg:" + provider,
			Body: "部分转账多次核验未成功，系统会继续重试。请对照钱包入账和订单记录，提醒已付款客户不要重复转账。",
		})
	})
}

func (a *Application) emitATGAlert(ctx context.Context, tx *gorm.DB, notice operations.Notification) error {
	var recipients []string
	if err := tx.Table("organization_staff_memberships m").Joins("JOIN portal_staff p ON p.id=m.staff_id AND p.status='active'").
		Where("m.operator_id=? AND m.status='active' AND m.role IN ('owner','finance','operations')", notice.OperatorID).Pluck("m.staff_id", &recipients).Error; err != nil {
		return err
	}
	notice.Category, notice.Severity = "mandatory", "warning"
	for _, staff := range recipients {
		notice.RecipientID = staff
		if _, err := a.Operations.Emit(ctx, tx, notice); err != nil {
			return err
		}
	}
	return nil
}

// Coalesce bursts of grants and reservations. In steady state the threshold
// changes only at a UTC day boundary. A reconnect also wakes this check.
func (a *Application) runStockAlerts(ctx context.Context, wake <-chan struct{}, report func(string, error)) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	var earliest time.Time
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-wake:
		}
		if left := time.Until(earliest); left > 0 {
			timer.Reset(left)
			continue
		}
		err := a.stockAlerts(ctx)
		report("stock_alert", a.recordWorkerScan(ctx, "stock_alert", "global", workerPayload{}, err))
		now := time.Now().UTC()
		earliest = now.Add(time.Minute)
		delay := min(time.Hour, time.Until(now.Truncate(24*time.Hour).Add(24*time.Hour)))
		if err != nil {
			delay = time.Minute
		}
		timer.Reset(delay)
	}
}

func (a *Application) runPaymentConfirmations(ctx context.Context, wake <-chan struct{}, report func(string, error)) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-wake:
		}
		wait, err := a.ATG.ConfirmationDelay(ctx)
		if err == nil && wait <= 0 {
			err = a.ATG.ConfirmDue(ctx)
			wait = 100 * time.Millisecond
		}
		if err != nil {
			report("atg_payment_confirmation", err)
			wait = 5 * time.Second
		}
		timer.Reset(wait)
	}
}

func (a *Application) runUSDT(ctx context.Context, provider string, reader atg.USDTReader, wake <-chan struct{}, report func(string, error)) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		case <-wake:
		}
		wait, err := a.ATG.ScanUSDT(ctx, provider, reader)
		report(provider, err)
		timer.Reset(wait)
	}
}
