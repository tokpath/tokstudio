package operations

import (
	"context"
	"errors"
	"gorm.io/gorm"
	"testing"
	"time"
)

type exportWithoutReports struct{ Authorizer }

func (a exportWithoutReports) RequirePermission(ctx context.Context, tx *gorm.DB, actor, operator, permission string) error {
	if permission == "reports.view" {
		return ErrForbidden
	}
	return a.Authorizer.RequirePermission(ctx, tx, actor, operator, permission)
}

func setupReportOperator(t *testing.T, s *Service, operator string) {
	t.Helper()
	db := s.DB
	if err := db.Exec("CREATE TABLE organization_operators(id uuid primary key,parent_operator_id uuid,name text,kind text)").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO organization_operators(id,name,kind) VALUES(?,'Test','oem')", operator).Error; err != nil {
		t.Fatal(err)
	}
}

func TestPostgresFinancialExportRequiresCurrentReportPermission(t *testing.T) {
	s, actor, operator, _ := opsFixture(t)
	setupReportOperator(t, s, operator)
	ctx := context.Background()
	query := ExportQuery{Kind: "financial", From: time.Now().Add(-time.Hour), To: time.Now()}
	job, err := s.RequestExport(ctx, actor.actor, operator, query)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DB.Model(&Export{}).Where("id=?", job.ID).Update("state", "ready").Error; err != nil {
		t.Fatal(err)
	}
	s.Authorize = exportWithoutReports{s.Authorize}
	if _, err = s.DownloadExport(ctx, actor.actor, operator, job.ID); !errors.Is(err, ErrForbidden) {
		t.Fatal("revoked report access still downloaded", err)
	}
	if _, err = s.RequestExport(ctx, actor.actor, operator, query); !errors.Is(err, ErrForbidden) {
		t.Fatal("export permission alone exposed report", err)
	}
	query.Kind = "ledger"
	if _, err = s.RequestExport(ctx, actor.actor, operator, query); err != nil {
		t.Fatal("unrelated exports were denied", err)
	}
}

func TestPostgresExportAcceptsEveryAdvertisedBusinessKind(t *testing.T) {
	s, actor, operator, _ := opsFixture(t)
	setupReportOperator(t, s, operator)
	ctx := context.Background()
	for _, kind := range []string{"ledger", "financial", "orders", "payments", "requests", "procurement"} {
		out, err := s.RequestExport(ctx, actor.actor, operator, ExportQuery{Kind: kind, From: time.Now().Add(-time.Hour), To: time.Now()})
		if err != nil || out.Kind != kind || out.State != "pending" {
			t.Fatal("valid advertised export was rejected", kind, out, err)
		}
	}
	if _, err := s.RequestExport(ctx, actor.actor, operator, ExportQuery{Kind: "other_tenant", From: time.Now().Add(-time.Hour), To: time.Now()}); !errors.Is(err, ErrInvalid) {
		t.Fatal("unknown export kind accepted", err)
	}
}

func TestFinancialExportRechecksOwnedChannels(t *testing.T) {
	s, actor, op, _ := opsFixture(t)
	setupReportOperator(t, s, op)
	ctx := t.Context()
	channel := "48b0a67b-1bda-40d0-a8ec-85f7c625cd51"
	if err := s.DB.Exec("INSERT INTO organization_operators(id,name,kind,parent_operator_id) VALUES(?,'Assigned','channel',?)", channel, op).Error; err != nil {
		t.Fatal(err)
	}
	q := ExportQuery{Kind: "financial", From: time.Now().Add(-time.Hour), To: time.Now()}
	job, err := s.RequestExport(ctx, actor.actor, op, q)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.DB.Model(&Export{}).Where("id=?", job.ID).Update("state", "ready").Error; err != nil {
		t.Fatal(err)
	}
	if err = s.DB.Exec("UPDATE organization_operators SET parent_operator_id=NULL WHERE id=?", channel).Error; err != nil {
		t.Fatal(err)
	}
	if _, err = s.DownloadExport(ctx, actor.actor, op, job.ID); !errors.Is(err, ErrForbidden) {
		t.Fatal("stale download scope", err)
	}
	q.Filter.SubjectID = channel
	if _, err = s.RequestExport(ctx, actor.actor, op, q); !errors.Is(err, ErrForbidden) {
		t.Fatal("old channel still exportable", err)
	}
}

func TestProviderFilterPreservesExportScope(t *testing.T) {
	s, _, op, _ := opsFixture(t)
	setupReportOperator(t, s, op)
	q := ReportFilter{Provider: "example"}
	if _, err := reportAccess(s.DB, op, q); !errors.Is(err, ErrForbidden) {
		t.Fatal("OEM accessed supplier costs", err)
	}
	if err := s.DB.Exec("UPDATE organization_operators SET kind='platform' WHERE id=?", op).Error; err != nil {
		t.Fatal(err)
	}
	before, err := reportAccess(s.DB, op, q)
	if err != nil {
		t.Fatal(err)
	}
	child := "525ee080-c323-4fe7-bb4b-e2ea085c78cc"
	if err := s.DB.Exec("INSERT INTO organization_operators(id,name,kind,parent_operator_id) VALUES(?,'Assigned','channel',?)", child, op).Error; err != nil {
		t.Fatal(err)
	}
	after, err := reportAccess(s.DB, op, q)
	if err != nil || after == before {
		t.Fatal("provider filter ignored a change to stock or usage rows", err)
	}
	if hash, err := reportAccess(s.DB, op, ReportFilter{}); err != nil || hash != after {
		t.Fatal("scope differs for the same operators", err)
	}
	q.SubjectID = child
	if _, err := reportAccess(s.DB, op, q); !errors.Is(err, ErrForbidden) {
		t.Fatal("channel exposed platform costs", err)
	}
}
