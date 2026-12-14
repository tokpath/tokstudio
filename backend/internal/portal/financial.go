package portal

import (
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func (a *Application) reportRange(c *gin.Context) (time.Time, time.Time, error) {
	var to time.Time
	if c.Query("to") == "" || c.Query("from") == "" {
		if err := a.DB.WithContext(c.Request.Context()).Raw("SELECT clock_timestamp()").Row().Scan(&to); err != nil {
			return to, to, err
		}
		to = to.UTC()
	}
	from := time.Date(to.Year(), to.Month(), 1, 0, 0, 0, 0, time.UTC)
	var e error
	if c.Query("from") != "" {
		from, e = time.Parse(time.RFC3339, c.Query("from"))
		if e != nil {
			return from, to, operations.ErrInvalid
		}
	}
	if c.Query("to") != "" {
		to, e = time.Parse(time.RFC3339, c.Query("to"))
		if e != nil {
			return from, to, operations.ErrInvalid
		}
	}
	return from, to, nil
}
func (a *Application) financialReport(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "reports")
	if !ok {
		return
	}
	report, e := a.readFinancialReport(c, op.ID, actor)
	if e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, report)
}
func (a *Application) financialResource(c *gin.Context, op organization.Operator, actor string, p gin.H) {
	report, e := a.readFinancialReport(c, op.ID, actor)
	if e != nil {
		handleError(c, e)
		return
	}
	p["title"] = "经营报表"
	p["description"] = "ATG 按业务发生时统计。收付与已登记成本按原币列示，各币种分别计算。"
	p["items"] = []any{}
	p["summary"] = []gin.H{{"label": "售出 ATG", "value": report.Self.SoldATG.String(), "unit": "ATG"}, {"label": "供货 ATG", "value": report.Self.SuppliedATG.String(), "unit": "ATG"}}
	p["report"] = report
	a.resourceResponse(c, p)
}

func (a *Application) readFinancialReport(c *gin.Context, operator, actor string) (operations.FinancialReport, error) {
	from, to, err := a.reportRange(c)
	if err != nil {
		return operations.FinancialReport{}, err
	}
	ctx := c.Request.Context()
	offset, err := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if err != nil {
		return operations.FinancialReport{}, operations.ErrInvalid
	}
	return a.Operations.FinancialReport(ctx, actor, operator, from, to, operations.ReportFilter{
		SubjectID: c.Query("subject_id"), PoolID: c.Query("pool_id"), ModelID: c.Query("model_id"),
		Currency: c.Query("currency"), Provider: c.Query("provider")}, offset)
}
