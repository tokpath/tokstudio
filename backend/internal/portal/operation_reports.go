package portal

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
	"gorm.io/gorm"
)

func prepareExportQuery(c *gin.Context, op organization.Operator, q *operations.ExportQuery, audit bool) {
	q.Locale = httpx.RequestLocale(c.Request)
	if q.Kind != "requests" {
		return
	}
	q.RequestScope = "self"
	if op.Kind == organization.Platform && audit {
		switch q.Filter.SubjectID {
		case "":
			q.RequestScope = "platform"
		case op.ID:
			q.RequestScope = "self"
		default:
			q.RequestScope = "subject"
		}
	}
}

func (a *Application) canExportAudit(c *gin.Context, op organization.Operator, actor string) bool {
	return op.Kind == organization.Platform && a.Organization.RequirePermission(c.Request.Context(), nil, actor, op.ID, "platform.manage") == nil
}

func (a *Application) previewExport(c *gin.Context) {
	op, actor, ok := a.staffScope(c, "exports")
	if !ok {
		return
	}
	var q operations.ExportQuery
	if !body(c, &q) {
		return
	}
	prepareExportQuery(c, op, &q, q.Kind == "requests" && a.canExportAudit(c, op, actor))
	out, e := a.Operations.PreviewExport(c.Request.Context(), actor, op.ID, q)
	if e != nil {
		handleError(c, e)
		return
	}
	c.JSON(200, out)
}

func (a *Application) verifyExportTool(ctx context.Context, t *gorm.DB, row operations.Export) error {
	if row.ToolID == nil || a.Config.DisableOperationAPI {
		return operations.ErrForbidden
	}
	var key operationKey
	e := t.Take(&key, "id=? AND operator_id=? AND status='active'", *row.ToolID, row.OperatorID).Error
	if e != nil {
		return operations.ErrForbidden
	}
	i, e := a.operationIdentity(ctx, t, key, false)
	if e != nil || i.member.StaffID != row.RequestedBy || !i.allows(operationIndex["export.create"]) ||
		row.Kind == "financial" && !i.allows(operationIndex["report.financial"]) ||
		row.PlatformRequests() && !i.allows(operationIndex["request.list"]) {
		return operations.ErrForbidden
	}
	return nil
}

func (o *operationCall) reports() (gin.H, error) {
	p, ctx, op := o.p, o.ctx, o.op.ID
	svc := o.a.Operations
	switch o.spec.Method {
	case "report.supplierQuality":
		period := p.str("period")
		if period == "" {
			period = "7d"
		}
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		report, e := o.a.Usage.SupplierQuality(ctx, period)
		if e != nil {
			return nil, e
		}
		return opObject(report), nil
	case "supplierCost.list":
		f := modelpricing.ActualCostFilter{ID: p.str("id"), Currency: p.str("currency"), Supplier: p.str("provider_id"), From: p.when("from"), To: p.when("to"), ServicePeriod: p.str("basis") == "service", RegisteredBefore: o.asOf, Limit: o.limit + 1, Before: o.position.At, BeforeID: o.position.ID}
		if f.ServicePeriod && (f.From.IsZero() || f.To.IsZero()) {
			return nil, opInvalid("from")
		}
		rows, e := o.a.ModelPricing.ActualsPage(ctx, f)
		if e != nil {
			return nil, e
		}
		return opChronological(o, rows, func(r modelpricing.ActualCost) (string, time.Time) { return r.ID, r.CreatedAt }), nil
	case "supplierCost.register", "supplierCost.update":
		var in modelpricing.ActualCost
		if e := p.decode(&in); e != nil {
			return nil, e
		}
		s := *o.a.ModelPricing
		s.DB = o.tx
		if in.ID == "" {
			in.ID = uuid.NewString()
		} else {
			var prev modelpricing.ActualCost
			if e := o.tx.Take(&prev, "id=?", in.ID).Error; e != nil {
				return nil, e
			}
			if e := checkOpVersion(p, int64(prev.Version)); e != nil {
				return nil, e
			}
			if prev.Amount.String() == in.Amount.String() && prev.ProviderID == in.ProviderID && prev.Note == in.Note && prev.Currency == in.Currency && prev.StartsAt.Equal(in.StartsAt) && prev.EndsAt.Equal(in.EndsAt) {
				return gin.H{"id": prev.ID, "version": prev.Version, "status": "unchanged"}, nil
			}
		}
		if e := s.SaveActual(ctx, in, uint64(p.num("expected_version"))); e != nil {
			return nil, e
		}
		o.target = in.ID
		return gin.H{"id": in.ID, "version": p.num("expected_version") + 1}, nil
	case "report.financial", "report.summary":
		var filter operations.ReportFilter
		if e := p.decode(&filter); e != nil {
			return nil, e
		}
		from, to := p.when("from"), p.when("to")
		if from.IsZero() || to.Sub(from) > 366*24*time.Hour {
			return nil, opInvalid("from")
		}
		if o.spec.Method == "report.summary" {
			summary, e := operations.CallSummary(ctx, o.tx, op, from, to, filter)
			if e != nil {
				return nil, e
			}
			return opObject(summary), nil
		}
		var before *operations.CashMovement
		if o.position.ID != "" {
			var k [3]string
			if json.Unmarshal([]byte(o.position.ID), &k) != nil {
				return nil, openAPIInvalidCursor()
			}
			before = &operations.CashMovement{OperatorID: k[0], Kind: k[1], ID: k[2], AppliedAt: o.position.At}
		}
		source, ok := svc.Source.(operations.DomainSource)
		if !ok {
			return nil, operations.ErrNotReady
		}
		var r operations.FinancialReport
		e := o.tx.Transaction(func(t *gorm.DB) error {
			var e error
			r, e = source.FinancialPage(ctx, t, op, from, to, filter, 0, o.limit, before)
			return e
		}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
		if e != nil {
			return nil, e
		}
		var next string
		var at time.Time
		if r.HasMore {
			v := r.Movements[len(r.Movements)-1]
			next = string(opJSON([]string{v.OperatorID, v.Kind, v.ID}))
			at = v.AppliedAt
		}
		result := o.page(r.Movements, next, at)
		result["self"], result["subjects"], result["operators"], result["models"], result["from"], result["to"] = r.Self, r.Subjects, r.Operators, r.Models, from, to
		return result, nil
	case "export.preview", "export.create":
		var q operations.ExportQuery
		if e := p.decode(&q); e != nil {
			return nil, e
		}
		prepareExportQuery(o.c, o.op, &q, o.may("request.list"))
		if q.Kind == "financial" && !o.may("report.financial") {
			return nil, organization.ErrForbidden
		}
		if o.spec.Method == "export.preview" {
			v, e := svc.PreviewExport(ctx, o.actor, op, q)
			if e != nil {
				return nil, e
			}
			return opObject(v), nil
		}
		row, e := svc.RequestExportFor(ctx, o.tx, o.actor, op, &o.key.ID, q)
		if e != nil {
			return nil, e
		}
		o.target = row.ID
		result := gin.H{"export_id": row.ID, "status": "queued", "expires_at": row.ExpiresAt, "locale": row.Locale}
		if row.RequestScope != "" {
			result["request_scope"] = row.RequestScope
		}
		return result, nil
	case "export.download":
		raw, e := svc.DownloadExportFor(ctx, o.actor, op, p.str("export_id"), &o.key.ID)
		if e != nil {
			return nil, e
		}
		o.download = func() {
			o.c.Header("Cache-Control", "private, no-store")
			o.c.Header("Content-Disposition", "attachment; filename=tokenhub-export.csv")
			o.c.Data(200, "text/csv; charset=utf-8", raw)
		}
		return nil, nil
	case "export.list", "export.get":
		q := o.tx.Where("operator_id=? AND requested_by=? AND tool_id=?", op, o.actor, o.key.ID)
		if p.has("export_id") {
			var row operations.Export
			if e := q.Take(&row, "id=?", p.str("export_id")).Error; e != nil {
				return nil, e
			}
			if e := svc.CheckExportAccess(ctx, o.tx, row); e != nil {
				return nil, e
			}
			return opObject(displayExport(row)), nil
		}
		if p.has("kind") {
			q = q.Where("kind=?", p.str("kind"))
		}
		if o.position.ID != "" {
			q = q.Where("(created_at,id)<(?,?)", o.position.At, o.position.ID)
		}
		rows := []operations.Export{}
		if e := q.Where("created_at<=?", o.asOf).Order("created_at DESC,id DESC").Limit(o.limit + 1).Find(&rows).Error; e != nil {
			return nil, e
		}
		if e := svc.FilterExportHistory(ctx, o.tx, o.actor, op, &o.key.ID, rows); e != nil {
			return nil, e
		}
		for i, row := range rows {
			rows[i] = displayExport(row)
		}
		return opChronological(o, rows, func(r operations.Export) (string, time.Time) { return r.ID, r.CreatedAt }), nil
	}
	return nil, organization.ErrForbidden
}

func displayExport(v operations.Export) operations.Export {
	if v.State != "forbidden" && !time.Now().Before(v.ExpiresAt) {
		v.State = "expired"
	}
	return v
}
