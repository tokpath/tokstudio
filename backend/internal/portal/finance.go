package portal

import (
	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func (a *Application) ledgerJournalsResource(c *gin.Context, op organization.Operator, p gin.H) {
	rows, err := a.Ledger.ListJournals(c.Request.Context(), nil, op.ID, "", c.Query("cursor"), 51)
	if err != nil {
		handleError(c, err)
		return
	}
	if len(rows) > 50 {
		rows = rows[:50]
		p["next_cursor"] = rows[49].ID
	}
	ids := []string{}
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	type line struct {
		JournalID    string
		AccountID    string
		Purpose      string
		OwnerID      string
		Unit         string
		Amount       ledger.Decimal
		BalanceAfter ledger.Decimal
	}
	lines := []line{}
	if len(ids) > 0 {
		err = a.DB.WithContext(c.Request.Context()).Table("ledger_entry_identities x").
			Select("e.journal_id,e.account_id,a.purpose,a.owner_id,e.unit,e.amount,e.balance_after").
			Joins("JOIN ledger_entries e ON e.id=x.id AND e.created_at=x.created_at").
			Joins("JOIN ledger_accounts a ON a.id=e.account_id AND a.operator_id=?", op.ID).
			Where("x.journal_id IN ?", ids).Order("e.id").Scan(&lines).Error
		if err != nil {
			handleError(c, err)
			return
		}
	}
	accountIDs, sourceIDs := []string{}, []string{}
	for _, entry := range lines {
		accountIDs = append(accountIDs, entry.AccountID)
	}
	for _, row := range rows {
		sourceIDs = append(sourceIDs, row.SourceID)
	}
	accounts := []ledger.Account{}
	if len(accountIDs) > 0 {
		if err = a.DB.WithContext(c.Request.Context()).Where("operator_id=? AND id IN ?", op.ID, accountIDs).Find(&accounts).Error; err != nil {
			handleError(c, err)
			return
		}
	}
	displays, sources, err := a.ledgerDisplays(c, op.ID, accounts, sourceIDs)
	if err != nil {
		handleError(c, err)
		return
	}
	items := []any{}
	for _, row := range rows {
		v := values(row)
		entries := []gin.H{}
		for _, entry := range lines {
			if entry.JournalID == row.ID {
				entries = append(entries, gin.H{"account_id": entry.AccountID, "display": displays[entry.AccountID], "purpose": entry.Purpose, "owner_id": entry.OwnerID, "unit": entry.Unit, "amount": entry.Amount, "balance_after": entry.BalanceAfter})
			}
		}
		v["entries"] = entries
		v["source"] = sources[row.SourceID]
		items = append(items, entity(row.ID, "recorded", 0, v))
	}
	p["items"] = items
	p["search_supported"], p["status_supported"] = false, false
	p["columns"] = []gin.H{col("kind", "账务事项", "text"), col("reason", "入账说明", "text"), col("created_at", "入账时间", "datetime"), col("entries", "账户分录", "details")}
	a.resourceResponse(c, p)
}
