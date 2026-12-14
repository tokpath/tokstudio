package portal

import (
	"bytes"
	"encoding/csv"
	"mime"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
)

func customerCSV(c *gin.Context, filename string, header []string, rows [][]string) {
	var b bytes.Buffer
	b.WriteString("\ufeff")
	w := csv.NewWriter(&b)
	locale := httpx.RequestLocale(c.Request)
	for i, label := range header {
		header[i] = httpx.LocalizedText(locale, label)
	}
	_ = w.Write(header)
	for _, row := range rows {
		for i := range row {
			row[i] = operations.SafeCSVCell(row[i])
		}
		_ = w.Write(row)
	}
	w.Flush()
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename + ".csv"}))
	c.Data(200, "text/csv; charset=utf-8", b.Bytes())
}

func statementTime(at *time.Time) string {
	if at == nil {
		return ""
	}
	return at.UTC().Format(time.RFC3339Nano)
}

func (a *Application) customerStatement(c *gin.Context) {
	customer := subject(c).Customer.Customer
	from, to, err := a.reportRange(c)
	if err != nil || !to.After(from) || to.Sub(from) > 366*24*time.Hour {
		handleError(c, operations.ErrInvalid)
		return
	}
	var records []struct {
		ID, Kind, Unit, SourceID, LegalName string
		AccountID, Purpose                  string
		CreatedAt                           time.Time
		Amount, BalanceAfter                ledger.Decimal
	}
	err = a.DB.WithContext(c.Request.Context()).Raw(`SELECT j.id,j.kind,e.unit,j.source_id,COALESCE(NULLIF(o.legal_name,''),o.name) AS legal_name,e.created_at,e.amount::text,e.balance_after::text,
 a.id AS account_id,a.purpose
 FROM ledger_accounts a JOIN ledger_entries e ON e.account_id=a.id
 JOIN ledger_journal_identities k ON k.id=e.journal_id JOIN ledger_journals j ON j.id=k.id AND j.created_at=k.created_at JOIN organization_operators o ON o.id=a.operator_id
 WHERE a.owner_id=? AND (a.purpose='customer:commission_atg' OR a.purpose LIKE 'customer:atg:%')
 AND e.created_at>=? AND e.created_at<? ORDER BY e.created_at,e.id LIMIT 10001`, customer.ID, from, to).Scan(&records).Error
	if err != nil {
		handleError(c, err)
		return
	}
	if len(records) > 10000 {
		handleError(c, operations.ErrTooLarge)
		return
	}
	rows := make([][]string, 0, len(records))
	for _, row := range records {
		purpose := httpx.LocalizedText(httpx.RequestLocale(c.Request), ledgerPurpose(row.Purpose))
		rows = append(rows, []string{statementTime(&row.CreatedAt), row.LegalName, purpose, customerExportLabel(c, "kind", row.Kind), row.Unit, row.Amount.String(), row.BalanceAfter.String(), row.AccountID, row.ID, row.SourceID})
	}
	customerCSV(c, "statement", []string{"入账时间", "实际经营方", "账户类型", "账务事项", "单位", "变动金额", "该账户变动后余额", "账户编号", "账务记录编号", "来源记录编号"}, rows)
}

func customerExportLabel(c *gin.Context, key, value string) string {
	return httpx.LocalizedText(httpx.RequestLocale(c.Request), operations.ExportLabel(key, value))
}
