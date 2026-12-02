package portal

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	renewalAdvance   = "advance"
	renewalDue       = "due"
	renewalLegacy    = "legacy"
	renewalScanLimit = 100
)

type renewalJobPayload struct {
	workerPayload
	CycleDueAt time.Time `json:"cycle_due_at"`
	Stage      string    `json:"stage"`
}

type renewalWork struct {
	SubscriptionID string
	CycleDueAt     time.Time
	NextCheckAt    *time.Time
	DuePending     bool
}

func (renewalWork) TableName() string { return "portal_renewal_work" }

// Once a due check is ready it can supersede an advance check, including one
// still retrying. For other changes keep one task in flight for the cycle.
func (a *Application) discoverRenewalTasks(ctx context.Context) error {
	_, err := a.dispatchRenewalTasks(ctx)
	return err
}

func (a *Application) dispatchRenewalTasks(ctx context.Context) (bool, error) {
	var candidates []string
	err := a.DB.WithContext(ctx).Raw(`
 SELECT subscription_id FROM (
  SELECT subscription_id,cycle_due_at AS check_at,true AS is_due
  FROM portal_renewal_work WHERE due_pending AND cycle_due_at<=statement_timestamp()
  UNION ALL
  SELECT w.subscription_id,w.next_check_at,false
  FROM portal_renewal_work w WHERE w.next_check_at<=statement_timestamp()
   AND (NOT w.due_pending OR w.cycle_due_at>statement_timestamp())
   AND NOT EXISTS (
    SELECT 1 FROM portal_schedules s JOIN durable_jobs j ON j.id=s.last_job_id
    WHERE s.id='renewal:'||w.subscription_id::text AND j.status IN ('pending','running')
     AND (j.payload->>'cycle_due_at' IS NULL OR (j.payload->>'cycle_due_at')::timestamptz=w.cycle_due_at))
 ) ready ORDER BY is_due DESC,check_at,subscription_id LIMIT ?`, renewalScanLimit).Scan(&candidates).Error
	if err != nil {
		return false, err
	}
	for _, id := range candidates {
		err = errors.Join(err, a.dispatchRenewal(ctx, id))
	}
	return len(candidates) > 0, err
}

func (a *Application) dispatchRenewal(ctx context.Context, id string) error {
	return a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var work renewalWork
		err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Take(&work, "subscription_id=?", id).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		scheduleID := "renewal:" + id
		var scope struct{ OperatorID, CustomerID string }
		if err = tx.Table("commerce_subscriptions").Select("operator_id,customer_id").Where("id=?", id).Take(&scope).Error; err != nil {
			return err
		}
		var now time.Time
		if err = tx.Raw("SELECT clock_timestamp()").Row().Scan(&now); err != nil {
			return err
		}
		stage := renewalAdvance
		if !now.Before(work.CycleDueAt) {
			stage = renewalDue
		}
		firstDue := work.DuePending && stage == renewalDue
		if !firstDue && (work.NextCheckAt == nil || now.Before(*work.NextCheckAt)) {
			return nil
		}
		raw, err := json.Marshal(renewalJobPayload{
			workerPayload: workerPayload{ID: id, OperatorID: scope.OperatorID, CustomerID: scope.CustomerID},
			CycleDueAt:    work.CycleDueAt.UTC(),
			Stage:         stage,
		})
		if err != nil {
			return err
		}
		schedule := scheduledTask{ID: scheduleID, Kind: "renewal", Payload: raw, CreatedAt: now, NextDueAt: now}
		if err = tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&schedule).Error; err != nil {
			return err
		}
		if err = tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&schedule, "id=?", scheduleID).Error; err != nil {
			return err
		}
		if schedule.LastJobID != nil && !firstDue {
			var previous renewalJobPayload
			if err = json.Unmarshal(schedule.Payload, &previous); err != nil {
				return err
			}
			if previous.CycleDueAt.IsZero() || previous.CycleDueAt.Equal(work.CycleDueAt) {
				status, err := a.Jobs.StatusTx(tx, *schedule.LastJobID)
				if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
					return err
				}
				if status == "pending" || status == "running" {
					return nil
				}
			}
		}
		job, err := a.Jobs.EnqueueTx(tx, jobs.Input{
			Queue: "portal-maintenance", Kind: "renewal", BusinessKey: scheduleID + ":" + strconv.FormatInt(now.UnixNano(), 10),
			Payload: raw, AvailableAt: now, MaxAttempts: 12,
		})
		if err != nil {
			return err
		}
		if err = tx.Model(&schedule).Where("id=?", scheduleID).Updates(map[string]any{
			"last_job_id": job.ID, "payload": raw, "next_due_at": now,
		}).Error; err != nil {
			return err
		}
		// Only dispatch consumes a check. A later funding, quote or mandate
		// change sets a fresh check even if this job is still running.
		return tx.Model(&work).Where("subscription_id=?", id).Updates(map[string]any{
			"next_check_at": nil, "due_pending": work.DuePending && stage == renewalAdvance,
		}).Error
	})
}

func (a *Application) nextRenewalCheck(ctx context.Context) (time.Duration, error) {
	const fallback = 30 * time.Second
	var next *time.Time
	var now time.Time
	err := a.DB.WithContext(ctx).Raw(`
 SELECT LEAST(
  (SELECT cycle_due_at FROM portal_renewal_work WHERE due_pending ORDER BY cycle_due_at LIMIT 1),
  (SELECT next_check_at FROM portal_renewal_work WHERE next_check_at>statement_timestamp() ORDER BY next_check_at LIMIT 1)
 ),statement_timestamp()`).Row().Scan(&next, &now)
	if err != nil || next == nil {
		return fallback, err
	}
	return min(fallback, max(time.Second, next.Sub(now))), nil
}

// Coverage can recover without a change to the customer's wallet or mandate.
// Restocking brings this check forward; other changes are found at the retry.
func (a *Application) waitForRenewalCoverage(ctx context.Context, id string, cycle time.Time) error {
	return a.DB.WithContext(ctx).Exec(`UPDATE portal_renewal_work
 SET next_check_at=LEAST(next_check_at,clock_timestamp()+interval '15 minutes')
 WHERE subscription_id=? AND cycle_due_at=? AND NOT due_pending`, id, cycle).Error
}

func (a *Application) runRenewalChecks(ctx context.Context, wake <-chan struct{}, report func(string, error)) {
	for ctx.Err() == nil {
		more, dispatchErr := a.dispatchRenewalTasks(ctx)
		wait, nextErr := a.nextRenewalCheck(ctx)
		report("renewal", errors.Join(dispatchErr, nextErr))
		if more {
			wait = time.Second
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (a *Application) runScheduledRenewal(ctx context.Context, job jobs.Job) error {
	var payload renewalJobPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return err
	}
	if payload.Stage == "" {
		payload.Stage = renewalLegacy
	}
	return a.checkRenewal(ctx, payload)
}
