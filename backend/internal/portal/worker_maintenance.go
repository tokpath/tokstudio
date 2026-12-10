package portal

import (
	"context"
	"errors"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/operations"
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
		var operators []string
		query := a.DB.WithContext(ctx).Table("organization_operators o").
			Joins("JOIN organization_brands b ON b.id=o.brand_id AND b.status='active'").
			Where("o.kind IN ('oem','channel') AND o.lifecycle IN ('draft','active')").
			Where(`(SELECT count(*) FROM operations_risk_rules r WHERE r.operator_id=o.id AND r.metric IN ?) < ?
			 OR EXISTS (SELECT 1 FROM operations_risk_rules r WHERE r.operator_id=o.id AND r.metric IN ? AND r.enabled)
			 OR EXISTS (SELECT 1 FROM portal_schedules s JOIN durable_jobs j ON j.id=s.last_job_id
			  WHERE s.id='risks:'||o.id::text AND j.status='dead')`, operations.RiskMetrics, len(operations.RiskMetrics), operations.RiskMetrics)
		if cursor != "" {
			query = query.Where("o.id>?", cursor)
		}
		err := query.Order("o.id").Limit(pageSize).Pluck("o.id", &operators).Error
		if err != nil {
			return errors.Join(checkErr, err)
		}
		for _, operator := range operators {
			cursor = operator
			work, cancel := context.WithTimeout(ctx, 30*time.Second)
			_, err := a.Operations.RunRisks(work, operator)
			cancel()
			a.Metrics.Job("risk", err != nil)
			checkErr = errors.Join(checkErr, a.recordWorkerScan(ctx, "risks", operator, workerPayload{OperatorID: operator}, err))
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
	diagnostics, diagnosticErr := purgeModelDiagnostics(ctx, a.DB, a.ObjectStore, now, resultBatch)
	technicalCutoff := now.AddDate(0, 0, -30)
	jobs, jobsErr := a.pruneCompletedMaintenanceJobs(ctx, technicalCutoff, 1000)
	objectJobs, objectsErr := a.pruneTerminalObjectJobs(ctx, technicalCutoff, 1000)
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
	more := result.ExportsPurged == resultBatch || result.ModelResultsPurged > 0 || leases.RowsAffected == leaseBatch || jobs == 1000 || objectJobs >= 1000
	return more || diagnostics == resultBatch, errors.Join(resultErr, transientErr, diagnosticErr, jobsErr, objectsErr, leases.Error)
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

// A terminal business record makes its completed technical jobs disposable.
// Keep the last job with its schedule until all other cycles can be removed;
// exhausted, recent and still-running jobs keep their original review trail.
func (a *Application) pruneTerminalObjectJobs(ctx context.Context, before time.Time, limit int) (int64, error) {
	var removed int64
	err := a.DB.WithContext(ctx).Raw(`WITH eligible AS MATERIALIZED (
 SELECT s.id,s.kind,current.queue,s.last_job_id
 FROM durable_jobs current JOIN portal_schedules s ON s.last_job_id=current.id AND s.kind=current.kind
 CROSS JOIN LATERAL (SELECT CASE WHEN pg_input_is_valid(s.payload->>'id','uuid') THEN (s.payload->>'id')::uuid END AS id) object
 WHERE ((current.queue='portal-maintenance' AND current.kind IN ('usage','registration_reward','delivery'))
        OR (current.queue='portal-image-tasks' AND current.kind='image_task'))
 AND current.status='completed' AND current.exhausted_at IS NULL AND current.completed_at<=?
 AND regexp_replace(current.business_key, ':[0-9]+$', '')=s.id
 AND current.payload->>'id'=s.payload->>'id' AND object.id IS NOT NULL
 AND CASE
  WHEN s.kind IN ('usage','image_task') THEN EXISTS (
   SELECT 1 FROM usage_request_identities i JOIN usage_requests r ON (r.id,r.accepted_at)=(i.id,i.accepted_at)
   WHERE i.id=object.id AND (s.kind='usage' OR r.async_image)
   AND r.status IN ('completed','failed','free','cancelled'))
  WHEN s.kind='registration_reward' THEN EXISTS (
   SELECT 1 FROM incentives_registration_promises p
   WHERE p.intent_id=object.id AND p.status IN ('delivered','released'))
  WHEN s.kind='delivery' THEN EXISTS (
   SELECT 1 FROM commerce_orders o
   WHERE o.id=object.id AND o.status IN ('completed','closed'))
  ELSE false END
 AND NOT EXISTS (
  SELECT 1 FROM portal_schedules other WHERE other.last_job_id=s.last_job_id AND other.id<>s.id)
 AND NOT EXISTS (
  SELECT 1 FROM durable_jobs unfinished WHERE unfinished.queue=current.queue AND unfinished.kind=s.kind
  AND unfinished.kind IN ('usage','image_task','registration_reward','delivery')
  AND regexp_replace(unfinished.business_key, ':[0-9]+$', '')=s.id
  AND (unfinished.status<>'completed' OR unfinished.exhausted_at IS NOT NULL OR unfinished.completed_at IS NULL OR unfinished.completed_at>?))
 ORDER BY current.completed_at,current.id LIMIT ? FOR UPDATE OF s SKIP LOCKED
), old_jobs AS MATERIALIZED (
 SELECT j.id FROM eligible e JOIN durable_jobs j ON j.queue=e.queue AND j.kind=e.kind
  AND regexp_replace(j.business_key, ':[0-9]+$', '')=e.id AND j.id<>e.last_job_id
 WHERE j.kind IN ('usage','image_task','registration_reward','delivery') AND j.status='completed' AND j.exhausted_at IS NULL AND j.completed_at<=?
 AND NOT EXISTS (SELECT 1 FROM portal_schedules s WHERE s.last_job_id=j.id)
 ORDER BY j.completed_at,j.id LIMIT ? FOR UPDATE OF j SKIP LOCKED
), removed_history AS (
 DELETE FROM durable_jobs j USING old_jobs expired WHERE j.id=expired.id RETURNING j.id
), removed_schedules AS (
 DELETE FROM portal_schedules s USING eligible e WHERE s.id=e.id AND s.last_job_id=e.last_job_id
 AND NOT EXISTS (
  SELECT 1 FROM durable_jobs j WHERE j.queue=e.queue AND j.kind=e.kind
  AND j.kind IN ('usage','image_task','registration_reward','delivery')
  AND regexp_replace(j.business_key, ':[0-9]+$', '')=e.id AND j.id<>e.last_job_id
  AND NOT EXISTS (SELECT 1 FROM removed_history r WHERE r.id=j.id))
 RETURNING s.last_job_id
), removed_current AS (
 DELETE FROM durable_jobs j USING removed_schedules s WHERE j.id=s.last_job_id RETURNING j.id
)
SELECT (SELECT count(*) FROM removed_history)+(SELECT count(*) FROM removed_current)`, before, before, limit, before, limit).Row().Scan(&removed)
	return removed, err
}
