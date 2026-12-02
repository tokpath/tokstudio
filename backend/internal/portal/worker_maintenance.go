package portal

import (
	"context"
	"errors"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func (a *Application) workerCandidate(ctx context.Context, query string, args ...any) (bool, error) {
	var ready bool
	err := a.DB.WithContext(ctx).Raw(query, args...).Row().Scan(&ready)
	return ready, err
}

func (a *Application) discoverGlobalWorkerTasks(ctx context.Context, includeEvents bool) error {
	checks := []struct {
		kind  string
		ready func(context.Context) (bool, error)
	}{
		{"registration_release", func(ctx context.Context) (bool, error) {
			return a.workerCandidate(ctx, `SELECT EXISTS (SELECT 1 FROM incentives_registration_promises
 WHERE status='reserved' AND expires_at<=statement_timestamp())`)
		}},
		{"unpaid_orders", a.hasUnpaidOrderWork},
		{"catalog_changes", a.CatalogChanges.HasDueChanges},
	}
	for _, check := range checks {
		ready, err := check.ready(ctx)
		if err != nil {
			return err
		}
		if ready {
			if err = a.schedule(ctx, check.kind, "global", workerPayload{}, time.Minute); err != nil {
				return err
			}
		}
	}
	if err := a.schedule(ctx, "partition_maintenance", "global", workerPayload{}, 24*time.Hour); err != nil {
		return err
	}
	if includeEvents {
		if _, err := a.discoverRemediationWorkerTasks(ctx); err != nil {
			return err
		}
		return errors.Join(a.queueCommerceNotifications(ctx), a.queueIncentiveNotifications(ctx))
	}
	return nil
}

func (a *Application) discoverRemediationWorkerTasks(ctx context.Context) (bool, error) {
	ready, err := a.workerCandidate(ctx, `SELECT EXISTS (SELECT 1 FROM remediation_events e
 WHERE NOT EXISTS (SELECT 1 FROM remediation_event_publications p WHERE p.event_id=e.id))`)
	if err != nil || !ready {
		return false, err
	}
	return true, a.schedule(ctx, "remediation_events", "global", workerPayload{}, time.Minute)
}

func (a *Application) discoverOperatorWorkerTasks(ctx context.Context, op organization.Operator) error {
	payload := workerPayload{OperatorID: op.ID}
	if ready, err := a.Operations.HasDueRestrictionReviews(ctx, op.ID); err != nil {
		return err
	} else if ready {
		if err = a.schedule(ctx, "restriction_reviews", op.ID, payload, time.Minute); err != nil {
			return err
		}
	}
	ready, err := a.Operations.HasDueInvoiceReviews(ctx, op.ID)
	if err != nil || !ready {
		return err
	}
	return a.schedule(ctx, "invoice_review", op.ID, payload, time.Minute)
}

// Routine scans use their source data as the recovery checkpoint. A failed
// scan still enters the task exception workflow, and its first successful
// check after exhaustion records a durable outcome so the exception can close.
func (a *Application) recordWorkerScan(ctx context.Context, kind, subject string, payload workerPayload, scanErr error) error {
	if ctx.Err() != nil {
		return scanErr
	}
	if scanErr != nil {
		return errors.Join(scanErr, a.schedule(ctx, kind, subject, payload, time.Minute))
	}
	exhausted, err := a.workerCandidate(ctx, `SELECT EXISTS (
 SELECT 1 FROM portal_schedules s JOIN durable_jobs j ON j.id=s.last_job_id
 WHERE s.id=? AND j.status='dead')`, kind+":"+subject)
	if err != nil || !exhausted {
		return err
	}
	return a.schedule(ctx, kind, subject, payload, time.Minute)
}

func (a *Application) runRiskChecks(ctx context.Context) error {
	const pageSize = 100
	var checkErr error
	cursor := ""
	for ctx.Err() == nil {
		operators, err := a.Organization.OperatorPage(ctx, nil, cursor, pageSize)
		if err != nil {
			return errors.Join(checkErr, err)
		}
		for _, op := range operators {
			cursor = op.ID
			if op.Kind == organization.Platform {
				continue
			}
			work, cancel := context.WithTimeout(ctx, 30*time.Second)
			_, err := a.Operations.RunRisks(work, op.ID)
			cancel()
			a.Metrics.Job("risk", err != nil)
			checkErr = errors.Join(checkErr, a.recordWorkerScan(ctx, "risks", op.ID, workerPayload{OperatorID: op.ID}, err))
		}
		if len(operators) < pageSize {
			break
		}
	}
	return checkErr
}

func (a *Application) runRetentionTick(ctx context.Context) (bool, error) {
	const resultBatch = 100
	const leaseBatch = 1000
	now := time.Now().UTC()
	result, resultErr := a.Operations.RunRetention(ctx, now, resultBatch)
	transientErr := a.purgeExpiredTransientPortalData(ctx, now, 1000)
	jobs, jobsErr := a.pruneCompletedMaintenanceJobs(ctx, now.AddDate(0, 0, -30), 1000)
	// Request and attempt history outlive their route leases. Let late runtime
	// observations finish before dropping leases of terminal or absent requests.
	leases := a.DB.WithContext(ctx).Exec(`WITH expired AS (
 SELECT l.attempt_id FROM tokenhub_route_leases l
 WHERE l.expires_at<=? AND (l.finished_at IS NULL OR l.finished_at<=?)
 AND NOT EXISTS (
  SELECT 1 FROM usage_request_identities i JOIN usage_requests r ON r.id=i.id AND r.accepted_at=i.accepted_at
  WHERE i.id=CASE WHEN pg_input_is_valid(l.request_id,'uuid') THEN l.request_id::uuid END
  AND r.status NOT IN ('completed','failed','free','cancelled'))
 ORDER BY l.expires_at,l.attempt_id LIMIT ? FOR UPDATE OF l SKIP LOCKED
) DELETE FROM tokenhub_route_leases l USING expired WHERE l.attempt_id=expired.attempt_id`, now.Add(-24*time.Hour), now.Add(-24*time.Hour), leaseBatch)
	more := result.ExportsPurged == resultBatch || result.ModelResultsPurged > 0 || leases.RowsAffected == leaseBatch || jobs == 1000
	return more, errors.Join(resultErr, transientErr, jobsErr, leases.Error)
}

// Completed scan cycles have no external caller or business command to replay.
// Preserve current jobs, exhausted attempts, and the last recorded outcome of
// each schedule, which the exception page uses to recognize recovery.
func (a *Application) pruneCompletedMaintenanceJobs(ctx context.Context, before time.Time, limit int) (int64, error) {
	result := a.DB.WithContext(ctx).Exec(`WITH expired AS (
 SELECT j.id FROM durable_jobs j JOIN portal_schedules s
  ON s.id=regexp_replace(j.business_key, ':[0-9]+$', '') AND s.kind=j.kind
 WHERE j.queue='portal-maintenance' AND j.status='completed' AND j.exhausted_at IS NULL AND j.completed_at<=?
 AND j.kind IN ('registration_release','unpaid_orders','kvoucher_payments','incentive_events','remediation_events',
  'catalog_changes','retention','partition_maintenance','risks','invoice_review','restriction_reviews')
 AND NOT EXISTS (SELECT 1 FROM portal_schedules current WHERE current.last_job_id=j.id)
 AND EXISTS (SELECT 1 FROM durable_jobs later WHERE later.queue='portal-maintenance'
  AND regexp_replace(later.business_key, ':[0-9]+$', '')=s.id
  AND (later.status='completed' OR later.exhausted_at IS NOT NULL)
  AND (later.created_at,later.id)>(j.created_at,j.id))
 ORDER BY j.completed_at,j.id LIMIT ? FOR UPDATE OF j SKIP LOCKED
) DELETE FROM durable_jobs j USING expired WHERE j.id=expired.id`, before, limit)
	return result.RowsAffected, result.Error
}
