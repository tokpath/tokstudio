package operations

import (
	"context"
	"strconv"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// These operational defaults match the existing risk form's hourly reminder
// and daily escalation cadence. They do not expire or release a restriction.
const restrictionReviewReminder = time.Hour
const restrictionReviewEscalation = 24 * time.Hour
const restrictionReviewKey = "restriction-review:"

type RestrictionReviewDirectory interface {
	DueScopeFreezeReviewOwners(context.Context, *gorm.DB) *gorm.DB
	ScopeFreezesDueForReview(context.Context, *gorm.DB, string, time.Time) ([]organization.ScopeFreeze, error)
	ScopeFreezeReviewStaff(context.Context, *gorm.DB, string, string, bool) ([]string, error)
}

type DueOperatorReview struct {
	OperatorID           string
	Restriction, Invoice bool
}

// DueOperatorReviewsPage finds due work before choosing the owning workspace.
// Each scheduled worker still rechecks the current restriction or invoice.
func (s *Service) DueOperatorReviewsPage(ctx context.Context, cursor string, limit int) ([]DueOperatorReview, error) {
	if s.Restrictions == nil {
		return nil, ErrNotReady
	}
	if limit < 1 || limit > 200 || cursor != "" && !validID(cursor) {
		return nil, ErrInvalid
	}
	db := s.DB.WithContext(ctx)
	restrictions := db.Table("(?) f", s.Restrictions.DueScopeFreezeReviewOwners(ctx, db)).Select("f.operator_id").
		Where(`f.operator_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM operations_restriction_reviews r
	 WHERE r.operator_id=f.operator_id AND r.scope_kind=f.scope_kind AND r.scope_id=f.scope_id AND r.action=f.action AND r.freeze_version=f.version
	 AND r.last_notified_at>statement_timestamp()-make_interval(secs=>?)
	 AND r.status=CASE WHEN f.review_due_at<=statement_timestamp()-make_interval(secs=>?) THEN 'critical' ELSE 'warning' END)`,
			restrictionReviewReminder.Seconds(), restrictionReviewEscalation.Seconds())
	invoices := invoicesDueForReview(db).Select("operator_id")
	if cursor != "" {
		restrictions = restrictions.Where("f.operator_id>?", cursor)
		invoices = invoices.Where("operator_id>?", cursor)
	}
	restrictions = restrictions.Group("f.operator_id")
	invoices = invoices.Group("operator_id")
	var rows []DueOperatorReview
	err := db.Raw(`SELECT operator_id, bool_or(restriction) AS restriction, bool_or(NOT restriction) AS invoice FROM (
	 SELECT operator_id, true AS restriction FROM (?) due_restrictions
	 UNION ALL
	 SELECT operator_id, false AS restriction FROM (?) due_invoices
	 ) due_work GROUP BY operator_id ORDER BY operator_id LIMIT ?`, restrictions, invoices, limit).Scan(&rows).Error
	return rows, err
}

type RestrictionReview struct {
	OperatorID     string `gorm:"primaryKey"`
	ScopeKind      string `gorm:"primaryKey"`
	ScopeID        string `gorm:"primaryKey"`
	Action         string `gorm:"primaryKey"`
	FreezeVersion  int64
	Status         string
	Sequence       int64
	LastNotifiedAt time.Time
}

func (RestrictionReview) TableName() string { return "operations_restriction_reviews" }

// RunRestrictionReviews records reminders and escalation independently of
// numeric risk rules. The exact decision version and reminder sequence provide
// durable deduplication across concurrent workers and maintenance-job retries.
func (s *Service) RunRestrictionReviews(ctx context.Context, operator string) ([]RestrictionReview, error) {
	if !validID(operator) {
		return nil, ErrInvalid
	}
	if s.Restrictions == nil {
		return nil, ErrNotReady
	}
	out := []RestrictionReview{}
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		if e := lock(t, "restriction-reviews:"+operator); e != nil {
			return e
		}
		var now time.Time
		if e := t.Raw("SELECT clock_timestamp()").Row().Scan(&now); e != nil {
			return e
		}
		freezes, e := s.Restrictions.ScopeFreezesDueForReview(ctx, t, operator, now)
		if e != nil {
			return e
		}
		for _, f := range freezes {
			var state RestrictionReview
			if e = t.Where("operator_id=? AND scope_kind=? AND scope_id=? AND action=?", operator, f.ScopeKind, f.ScopeID, f.Action).Limit(1).Find(&state).Error; e != nil {
				return e
			}
			if state.FreezeVersion != f.Version {
				state = RestrictionReview{OperatorID: operator, ScopeKind: f.ScopeKind, ScopeID: f.ScopeID, Action: f.Action, FreezeVersion: f.Version}
			}
			severity := "warning"
			if now.Sub(*f.ReviewDueAt) >= restrictionReviewEscalation {
				severity = "critical"
			}
			if state.Status == severity && now.Sub(state.LastNotifiedAt) < restrictionReviewReminder {
				out = append(out, state)
				continue
			}
			recipients, e := s.Restrictions.ScopeFreezeReviewStaff(ctx, t, operator, f.ActorID, severity == "critical")
			if e != nil {
				return e
			}
			if len(recipients) == 0 {
				return ErrNotReady
			}
			state.Status = severity
			state.Sequence++
			state.LastNotifiedAt = now
			reference := f.ScopeKind + ":" + f.ScopeID + ":" + f.Action + ":" + strconv.FormatInt(f.Version, 10)
			title := "业务限制复核已超期"
			if severity == "critical" {
				title = "业务限制复核超期升级，请负责人处理"
			}
			seen := map[string]bool{}
			for _, id := range recipients {
				if seen[id] {
					continue
				}
				seen[id] = true
				_, e = s.Emit(ctx, t, Notification{OperatorID: operator, RecipientID: id, BusinessKey: restrictionReviewKey + reference + ":" + strconv.FormatInt(state.Sequence, 10), Category: "mandatory", Severity: severity, Title: title, Body: "范围：" + f.ScopeKind + " / " + f.ScopeID + "；限制事项：" + f.Action + "；复核期限：" + f.ReviewDueAt.UTC().Format(time.RFC3339) + "。请在业务限制页面核查并记录处理决定。限制不会因超期自动解除；未处理时每小时提醒，逾期24小时升级给本经营方负责人。", Reference: restrictionReviewKey + reference})
				if e != nil {
					return e
				}
			}
			if e = t.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "operator_id"}, {Name: "scope_kind"}, {Name: "scope_id"}, {Name: "action"}}, UpdateAll: true}).Create(&state).Error; e != nil {
				return e
			}
			out = append(out, state)
		}
		return nil
	})
	return out, e
}
