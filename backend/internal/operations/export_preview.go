package operations

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/objectstore"
	"gorm.io/gorm"
)

const MaxExportRows = 100000

// ExportStore receives Base64(nonce | AES-GCM(JSON([]byte))) rather than
// plain CSV. Budget for the two JSON quotes, 12-byte nonce and 16-byte tag.
// This is the actual capacity of the existing object format.
const MaxExportBytes = (objectstore.MaxObjectBytes*3/4 - 2 - 12 - 16) / 4 * 3

var ErrEmptyExport = errors.New("no detail records in export period")

type ExportPreview struct {
	RequestScope  string    `json:"request_scope,omitempty"`
	Locale        string    `json:"locale,omitempty"`
	Kind          string    `json:"kind"`
	From          time.Time `json:"from"`
	To            time.Time `json:"to"`
	RecordCount   int64     `json:"record_count"`
	RequestCount  int64     `json:"request_count"`
	MovementCount int64     `json:"movement_count"`
	RowCount      int64     `json:"row_count"`
	OverLimit     bool      `json:"over_limit"`
	CanExport     bool      `json:"can_export"`
	Limit         int       `json:"limit"`
}

// Both the row count and the worker use this selector. A legacy job with
// no recorded grant is always restricted to its own operator.
func (q ExportQuery) requestOperator(operator string) string {
	switch q.RequestScope {
	case "platform":
		return ""
	case "subject":
		return q.Filter.SubjectID
	}
	return operator
}

func (s *Service) exportScope(ctx context.Context, t *gorm.DB, actor, operator string, q ExportQuery) (string, error) {
	if q.From.IsZero() || !q.To.After(q.From) || q.To.Sub(q.From) > 366*24*time.Hour || !exportKind(q.Kind) || !q.Filter.valid() || q.Kind != "requests" && q.RequestScope != "" {
		return "", ErrInvalid
	}
	if e := s.require(ctx, t, actor, operator, "reports.export"); e != nil {
		return "", e
	}
	if q.Kind == "requests" {
		subject := q.Filter.SubjectID
		if q.Filter != (ReportFilter{SubjectID: subject}) {
			return "", ErrInvalid
		}
		switch q.RequestScope {
		case "", "self":
			if subject != "" && subject != operator {
				return "", ErrForbidden
			}
			return "", nil
		case "platform", "subject":
			if (q.RequestScope == "platform") != (subject == "") {
				return "", ErrInvalid
			}
		default:
			return "", ErrInvalid
		}
		if e := s.require(ctx, t, actor, operator, "platform.manage"); e != nil {
			return "", e
		}
		var granted bool
		if e := t.Raw(`SELECT EXISTS(SELECT 1 FROM organization_operators WHERE id=? AND kind='platform')
			AND (?='' OR EXISTS(SELECT 1 FROM organization_operators WHERE id=NULLIF(?,'')::uuid))`, operator, subject, subject).Scan(&granted).Error; e != nil {
			return "", e
		}
		if !granted {
			return "", ErrForbidden
		}
		return "", nil
	}
	if q.Kind != "financial" {
		if q.Filter != (ReportFilter{}) {
			return "", ErrInvalid
		}
		return "", nil
	}
	if e := s.require(ctx, t, actor, operator, "reports.view"); e != nil {
		return "", e
	}
	return reportAccess(t, operator, q.Filter)
}

type exportCounter interface {
	CountExport(context.Context, *gorm.DB, string, ExportQuery) (ExportPreview, error)
}

func (s *Service) PreviewExport(ctx context.Context, actor, operator string, q ExportQuery) (ExportPreview, error) {
	var out ExportPreview
	err := s.DB.WithContext(ctx).Transaction(func(t *gorm.DB) error {
		if _, err := s.exportScope(ctx, t, actor, operator, q); err != nil {
			return err
		}
		c, ok := s.Source.(exportCounter)
		if !ok {
			return ErrNotReady
		}
		var err error
		out, err = c.CountExport(ctx, t, operator, q)
		return err
	}, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	return out, err
}

// Counts stop at the first excess row. No payloads, files, jobs or customer
// labels are materialized. Receipt reversals use the CSV's exact movement SQL.
func (d DomainSource) CountExport(ctx context.Context, t *gorm.DB, op string, q ExportQuery) (ExportPreview, error) {
	out := ExportPreview{Kind: q.Kind, From: q.From.UTC(), To: q.To.UTC(), Limit: MaxExportRows, Locale: q.Locale, RequestScope: q.RequestScope}
	t = t.WithContext(ctx)
	args := map[string]any{"op": op, "operator": op, "start": q.From, "end": q.To, "maxRows": MaxExportRows + 1, "subject": q.Filter.SubjectID, "provider": q.Filter.Provider, "currency": q.Filter.Currency}
	var query string
	switch q.Kind {
	case "ledger":
		query = `SELECT 1 FROM ledger_entries e JOIN ledger_journal_identities k ON k.id=e.journal_id
   JOIN ledger_journals j ON j.id=k.id AND j.created_at=k.created_at JOIN ledger_accounts a ON a.id=e.account_id
   WHERE j.operator_id=@op AND a.operator_id=@op AND e.created_at>=@start AND e.created_at<@end`
	case "requests":
		query = "SELECT 1 FROM usage_requests WHERE accepted_at>=@start AND accepted_at<@end"
		if target := q.requestOperator(op); target != "" {
			args["op"] = target
			query += " AND operator_id=@op"
		}
	case "orders", "procurement", "payments":
		query, _ = salesExportSQL(q.Kind)
	case "financial":
		// One aggregate row may produce several metrics in CSV. Reuse the
		// formatter on the summary only, with a bounded count of the movements.
		report, e := d.FinancialReport(ctx, t, op, q.From, q.To, q.Filter, 0, 1)
		if e != nil {
			return out, e
		}
		report.Movements = nil
		summary, e := financialExportRows(report)
		if e != nil {
			return out, e
		}
		if e = t.Raw(reportScope+movements+" SELECT count(*) FROM (SELECT 1 FROM movements LIMIT @maxRows) m", args).Row().Scan(&out.MovementCount); e != nil {
			return out, e
		}
		out.RequestCount = report.Self.Requests
		for _, v := range report.Operators {
			out.RequestCount += v.Requests
		}
		out.RecordCount = out.RequestCount + out.MovementCount
		out.RowCount = int64(len(summary)) + out.MovementCount
	default:
		return out, ErrInvalid
	}
	if query != "" {
		if err := t.Raw("SELECT count(*) FROM ("+query+" LIMIT @maxRows) entries", args).Row().Scan(&out.RecordCount); err != nil {
			return out, err
		}
		out.RowCount = out.RecordCount
		if q.Kind == "requests" {
			out.RequestCount = out.RecordCount
		}
	}
	out.OverLimit = out.RowCount > MaxExportRows
	out.CanExport = out.RowCount > 0 && !out.OverLimit
	return out, nil
}

func (s *Service) CheckExportAccess(ctx context.Context, t *gorm.DB, row Export) error {
	scope, e := s.exportScope(ctx, t, row.RequestedBy, row.OperatorID, row.query())
	if e != nil {
		return e
	}
	if row.Kind == "financial" && scope != row.ReportScope {
		return ErrForbidden
	}
	if row.ToolID != nil {
		if s.VerifyExportTool == nil {
			return ErrForbidden
		}
		return s.VerifyExportTool(ctx, t, row)
	}
	return nil
}

func (v Export) grant() string {
	if v.PlatformRequests() {
		return "platform_requests"
	}
	if v.Kind == "financial" {
		return "financial"
	}
	return "local"
}

// FilterExportHistory only operates on one actor's already scoped page. Check
// permissions once per independent grant and resolve financial scopes in one snapshot.
// Download and background generation always reauthorize the exact file.
func (s *Service) FilterExportHistory(ctx context.Context, t *gorm.DB, actor, operator string, tool *string, rows []Export) error {
	if len(rows) == 0 {
		return nil
	}
	examples := map[string]Export{}
	var subjects []string
	for _, row := range rows {
		if row.RequestedBy != actor || row.OperatorID != operator || (tool == nil) != (row.ToolID == nil) || tool != nil && *tool != *row.ToolID {
			return ErrForbidden
		}
		examples[row.grant()] = row
		if row.Kind == "financial" {
			if id := row.ReportFilter.SubjectID; id != "" && validID(id) {
				subjects = append(subjects, id)
			}
		}
	}
	denied := map[string]bool{}
	if tool != nil {
		if s.VerifyExportTool == nil {
			return ErrForbidden
		}
		for grant, row := range examples {
			if err := s.VerifyExportTool(ctx, t, row); err != nil {
				if !errors.Is(err, ErrForbidden) && !errors.Is(err, organization.ErrForbidden) {
					return err
				}
				denied[grant] = true
			}
		}
	}
	if _, audit := examples["platform_requests"]; audit && !denied["platform_requests"] {
		if err := s.require(ctx, t, actor, operator, "platform.manage"); err != nil {
			if !errors.Is(err, ErrForbidden) && !errors.Is(err, organization.ErrForbidden) {
				return err
			}
			denied["platform_requests"] = true
		}
	}
	type grant struct {
		Subject, Fingerprint string
		Platform             bool
	}
	scopes := map[string]grant{}
	if _, financial := examples["financial"]; financial && !denied["financial"] {
		if err := s.require(ctx, t, actor, operator, "reports.view"); err != nil {
			if !errors.Is(err, ErrForbidden) && !errors.Is(err, organization.ErrForbidden) {
				return err
			}
		} else {
			var grants []grant
			err := t.WithContext(ctx).Raw(reportScope+` SELECT coalesce(id::text,'') AS subject, `+reportScopeHash+` AS fingerprint,
			   bool_or(kind='platform') AS platform FROM scope
			   GROUP BY GROUPING SETS ((), (id))
			   HAVING grouping(id)=1 OR id=ANY(string_to_array(@subjects,',')::uuid[])`,
				map[string]any{"operator": operator, "subject": "", "subjects": strings.Join(subjects, ",")}).Scan(&grants).Error
			if err != nil {
				return err
			}
			for _, g := range grants {
				scopes[g.Subject] = g
			}
		}
	}
	for i, row := range rows {
		g, ok := scopes[row.ReportFilter.SubjectID]
		if denied[row.grant()] || row.Kind == "financial" && (!ok || g.Fingerprint == "" || !row.ReportFilter.valid() || row.ReportScope != g.Fingerprint || row.ReportFilter.Provider != "" && !g.Platform) {
			rows[i] = Export{ID: row.ID, Kind: row.Kind, State: "forbidden", CreatedAt: row.CreatedAt, ExpiresAt: row.ExpiresAt}
		}
	}
	return nil
}
