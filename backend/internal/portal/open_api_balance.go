package portal

import (
	"database/sql"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/usage"
	"gorm.io/gorm"
)

func (a *Application) apiBalance(c *gin.Context) {
	authenticated, ok := a.apiKey(c)
	if !ok {
		return
	}
	if _, err := openAPIQuery(c); err != nil {
		openAPIReadError(c, err)
		return
	}
	ctx := c.Request.Context()
	var asOf time.Time
	var account, available ledger.Decimal
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Raw("SELECT clock_timestamp()").Row().Scan(&asOf); err != nil {
			return err
		}
		var key usage.Key
		if err := tx.Take(&key, "id=? AND token_hash=? AND brand_id=? AND kind='api' AND status='active'", authenticated.ID, authenticated.TokenHash, authenticated.BrandID).Error; err != nil {
			return err
		}
		ownership, err := a.Organization.CurrentOwnership(ctx, tx, key.CustomerID)
		if err != nil {
			return err
		}
		summary, err := a.Ledger.CustomerAssetSummary(ctx, tx, ownership.OperatorID, key.CustomerID, asOf)
		if err != nil {
			return err
		}
		account = summary.AvailableATG
		if account.Sign() < 0 {
			account = ledger.Zero()
		}
		available = account
		if key.BudgetLimit != nil {
			budget, err := a.Usage.KeyBudget(ctx, tx, key, asOf)
			if err != nil {
				return err
			}
			remaining := key.BudgetLimit.Sub(budget.SpentATG).Sub(budget.HeldATG)
			if remaining.Sign() < 0 {
				remaining = ledger.Zero()
			}
			if remaining.Cmp(account) < 0 {
				available = remaining
			}
		}
		return nil
	}, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if errors.Is(err, gorm.ErrRecordNotFound) {
		fail(c, http.StatusUnauthorized, "invalid_api_key", "API Key 不可用或不属于当前品牌", false)
		return
	}
	if err != nil {
		openAPIReadError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"account_available_atg": account, "key_available_atg": available, "as_of": asOf.UTC()})
}
