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
	ScopeFreezeReviewCandidates(context.Context, *gorm.DB, string) *gorm.DB
	ScopeFreezesDueForReview(context.Context, *gorm.DB, string, time.Time) ([]organization.ScopeFreeze, error)
	ScopeFreezeReviewStaff(context.Context, *gorm.DB, string, string, bool) ([]string, error)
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

func (s *Service) HasDueRestrictionReviews(ctx context.Context, operator string) (bool, error) {
	if s.Restrictions == nil {
		return false, ErrNotReady
	}
	db := s.DB.WithContext(ctx)
	candidates := s.Restrictions.ScopeFreezeReviewCandidates(ctx, db, operator).Select("1").Where(`f.review_due_at<=statement_timestamp()
 AND NOT EXISTS (SELECT 1 FROM operations_restriction_reviews r
 WHERE r.operator_id=? AND r.scope_kind=f.scope_kind AND r.scope_id=f.scope_id AND r.action=f.action AND r.freeze_version=f.version
 AND r.last_notified_at>statement_timestamp()-make_interval(secs=>?)
 AND r.status=CASE WHEN f.review_due_at<=statement_timestamp()-make_interval(secs=>?) THEN 'critical' ELSE 'warning' END)`,
		operator, restrictionReviewReminder.Seconds(), restrictionReviewEscalation.Seconds())
	var due bool
	err := db.Raw("SELECT EXISTS (?)", candidates).Scan(&due).Error
	return due, err
}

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
