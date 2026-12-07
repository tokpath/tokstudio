package portal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/commerce"
	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/operations"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const imageTaskQueue = "portal-image-tasks"

type scheduledTask struct {
	ID, Kind             string
	Payload              json.RawMessage `gorm:"type:jsonb"`
	LastJobID            *string
	NextDueAt, CreatedAt time.Time
}

func (scheduledTask) TableName() string { return "portal_schedules" }

type workerPayload struct {
	OperatorID string `json:"operator_id,omitempty"`
	CustomerID string `json:"customer_id,omitempty"`
	ID         string `json:"id,omitempty"`
	Cursor     string `json:"cursor,omitempty"`
	Version    int64  `json:"version,omitempty"`
}

func (a *Application) schedule(ctx context.Context, kind, subject string, p workerPayload, interval time.Duration) error {
	id := kind + ":" + subject
	due, err := a.workerCandidate(ctx, `SELECT NOT EXISTS (
 SELECT 1 FROM portal_schedules s WHERE s.id=? AND
 (s.next_due_at>statement_timestamp() OR EXISTS (
  SELECT 1 FROM durable_jobs j WHERE j.id=s.last_job_id AND j.status NOT IN ('completed','dead')
 )))`, id)
	if err != nil || !due {
		return err
	}
	raw, _ := json.Marshal(p)
	return a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var now time.Time
		if e := tx.Raw("SELECT clock_timestamp()").Row().Scan(&now); e != nil {
			return e
		}
		s := scheduledTask{ID: id, Kind: kind, Payload: raw, NextDueAt: now, CreatedAt: now}
		if e := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&s).Error; e != nil {
			return e
		}
		if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&s, "id=?", id).Error; e != nil {
			return e
		}
		if now.Before(s.NextDueAt) {
			return nil
		}
		if s.LastJobID != nil {
			status, e := a.Jobs.StatusTx(tx, *s.LastJobID)
			if e != nil && !errors.Is(e, gorm.ErrRecordNotFound) {
				return e
			}
			if e == nil && status != "completed" && status != "dead" {
				return nil
			}
		}
		queue := "portal-maintenance"
		if kind == "image_task" {
			queue = imageTaskQueue
		}
		job, e := a.Jobs.EnqueueTx(tx, jobs.Input{Queue: queue, Kind: kind, BusinessKey: id + ":" + fmt.Sprint(s.NextDueAt.UnixNano()), Payload: raw, AvailableAt: now, MaxAttempts: 12})
		if e != nil {
			return e
		}
		return tx.Model(&scheduledTask{}).Where("id=?", id).Updates(map[string]any{"payload": raw, "last_job_id": job.ID, "next_due_at": now.Add(interval)}).Error
	})
}
func (a *Application) progress(ctx context.Context, id string) (string, error) {
	var row struct{ Cursor string }
	e := a.DB.WithContext(ctx).Table("portal_worker_progress").Where("id=?", id).Limit(1).Find(&row).Error
	return row.Cursor, e
}
func (a *Application) setProgress(ctx context.Context, id, previous, cursor string) error {
	if cursor == previous {
		return nil
	}
	return a.DB.WithContext(ctx).Exec(`INSERT INTO portal_worker_progress(id,cursor) VALUES(?,?)
 ON CONFLICT(id) DO UPDATE SET cursor=EXCLUDED.cursor
 WHERE portal_worker_progress.cursor IS DISTINCT FROM EXCLUDED.cursor`, id, cursor).Error
}
func (a *Application) DiscoverWorkerTasks(ctx context.Context) error {
	_, err := a.discoverWorkerTasks(ctx, false)
	return err
}

// The continuous worker checks signaled sources on their own schedules.
// Explicit discovery still performs each check once.
func (a *Application) discoverWorkerTasks(ctx context.Context, background bool) (bool, error) {
	if e := a.discoverGlobalWorkerTasks(ctx, !background); e != nil {
		return false, e
	}
	if !background {
		if _, e := a.discoverUnpaidOrderWork(ctx); e != nil {
			return false, e
		}
	}
	domains, domainErr := a.Branding.PendingDomainChecks(ctx)
	if domainErr != nil {
		return false, domainErr
	}
	for _, domain := range domains {
		if e := a.schedule(ctx, "brand_domain", domain.ID, workerPayload{ID: domain.ID}, 5*time.Minute); e != nil {
			return false, e
		}
	}
	cursor, e := a.progress(ctx, "operators")
	if e != nil {
		return false, e
	}
	operators, e := a.Operations.DueOperatorReviewsPage(ctx, cursor, 100)
	if e != nil {
		return false, e
	}
	next := ""
	for _, op := range operators {
		payload := workerPayload{OperatorID: op.OperatorID}
		if op.Restriction {
			if e = a.schedule(ctx, "restriction_reviews", op.OperatorID, payload, time.Minute); e != nil {
				return false, e
			}
		}
		if op.Invoice {
			if e = a.schedule(ctx, "invoice_review", op.OperatorID, payload, time.Minute); e != nil {
				return false, e
			}
		}
		next = op.OperatorID
	}
	if len(operators) < 100 {
		next = ""
	}
	if e = a.setProgress(ctx, "operators", cursor, next); e != nil {
		return false, e
	}
	cursor, e = a.progress(ctx, "customers")
	if e != nil {
		return false, e
	}
	customers, e := a.Incentives.DueQualificationPage(ctx, cursor, 100)
	if e != nil {
		return false, e
	}
	next = ""
	for _, customer := range customers {
		if e = a.schedule(ctx, "qualification", customer.OperatorID+":"+customer.CustomerID, workerPayload{OperatorID: customer.OperatorID, CustomerID: customer.CustomerID}, time.Minute); e != nil {
			return false, e
		}
		next = customer.CustomerID
	}
	if len(customers) < 100 {
		next = ""
	}
	if e = a.setProgress(ctx, "customers", cursor, next); e != nil {
		return false, e
	}
	cursor, e = a.progress(ctx, "expiry")
	if e != nil {
		return false, e
	}
	expiring, e := a.Ledger.ExpiringCustomerCreditsPage(ctx, nil, time.Now().UTC(), cursor, 100)
	if e != nil {
		return false, e
	}
	next = ""
	for _, customer := range expiring {
		if e = a.schedule(ctx, "expiry", customer.OperatorID+":"+customer.CustomerID, workerPayload{OperatorID: customer.OperatorID, CustomerID: customer.CustomerID}, time.Minute); e != nil {
			return false, e
		}
		next = customer.OperatorID + ":" + customer.CustomerID
	}
	if len(expiring) < 100 {
		next = ""
	}
	if e = a.setProgress(ctx, "expiry", cursor, next); e != nil {
		return false, e
	}
	if !background {
		if e := a.discoverRenewalTasks(ctx); e != nil {
			return false, e
		}
	}
	if !background {
		if _, e = a.discoverUsageWorkerTasks(ctx); e != nil {
			return false, e
		}
		if _, e = a.discoverDeliveryWorkerTasks(ctx); e != nil {
			return false, e
		}
		if _, e = a.discoverRegistrationRewards(ctx); e != nil {
			return false, e
		}
	}
	return len(operators) == 100 || len(customers) == 100 || len(expiring) == 100, nil
}

func (a *Application) discoverDeliveryWorkerTasks(ctx context.Context) (bool, error) {
	cursor, e := a.progress(ctx, "deliveries")
	if e != nil {
		return false, e
	}
	orders, e := a.Commerce.PendingDeliveriesPage(ctx, nil, cursor, 100)
	if e != nil {
		return false, e
	}
	next := ""
	for _, o := range orders {
		if e = a.schedule(ctx, "delivery", o.ID, workerPayload{ID: o.ID, CustomerID: o.CustomerID, OperatorID: o.OperatorID}, time.Minute); e != nil {
			return false, e
		}
		next = o.ID
	}
	if len(orders) < 100 {
		next = ""
	}
	return len(orders) == 100 || cursor != "", a.setProgress(ctx, "deliveries", cursor, next)
}

func (a *Application) discoverRegistrationRewards(ctx context.Context) (bool, error) {
	cursor, e := a.progress(ctx, "registration_rewards")
	if e != nil {
		return false, e
	}
	promises, e := a.Incentives.PendingRegistrationRewardsPage(ctx, nil, cursor, 100)
	if e != nil {
		return false, e
	}
	next := ""
	for _, id := range promises {
		if e = a.schedule(ctx, "registration_reward", id, workerPayload{ID: id}, time.Minute); e != nil {
			return false, e
		}
		next = id
	}
	if len(promises) < 100 {
		next = ""
	}
	return len(promises) == 100 || cursor != "", a.setProgress(ctx, "registration_rewards", cursor, next)
}

func (a *Application) discoverUsageWorkerTasks(ctx context.Context) (bool, error) {
	cursor, e := a.progress(ctx, "usage")
	if e != nil {
		return false, e
	}
	requests, e := a.Usage.PendingRequestsPage(ctx, cursor, 100)
	if e != nil {
		return false, e
	}
	next := ""
	for _, r := range requests {
		kind := "usage"
		if r.AsyncImage {
			kind = "image_task"
		}
		if e = a.schedule(ctx, kind, r.ID, workerPayload{ID: r.ID, CustomerID: r.CustomerID}, 15*time.Second); e != nil {
			return false, e
		}
		next = r.ID
	}
	if len(requests) < 100 {
		next = ""
	}
	return len(requests) > 0 || cursor != "", a.setProgress(ctx, "usage", cursor, next)
}

func (a *Application) queueCommerceNotifications(ctx context.Context) error {
	_, err := a.discoverCommerceNotifications(ctx)
	return err
}

func (a *Application) queueIncentiveNotifications(ctx context.Context) error {
	_, err := a.discoverIncentiveNotifications(ctx)
	return err
}

func (a *Application) discoverCommerceNotifications(ctx context.Context) (bool, error) {
	return a.queueEventNotifications(ctx, "commerce_events", "portal-commerce-notifications", "commerce_notification", operations.HasCommerceNotification)
}

func (a *Application) discoverIncentiveNotifications(ctx context.Context) (bool, error) {
	return a.queueEventNotifications(ctx, "incentives_events", "portal-incentive-notifications", "incentive_notification", operations.HasIncentiveNotification)
}

// The table and job names are fixed by the two callers above, never user input.
func (a *Application) queueEventNotifications(ctx context.Context, table, queue, kind string, supported func(string) bool) (bool, error) {
	var more bool
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var events []struct{ ID, OperatorID, Kind string }
		if err := tx.Raw(fmt.Sprintf(`SELECT e.id,e.operator_id,e.kind FROM %s e
 WHERE e.published_at IS NULL
   AND NOT EXISTS (SELECT 1 FROM durable_jobs j WHERE j.queue=?
                   AND j.kind=? AND j.business_key=e.id::text)
 ORDER BY e.created_at,e.id LIMIT 100 FOR UPDATE OF e SKIP LOCKED`, table), queue, kind).Scan(&events).Error; err != nil {
			return err
		}
		more = len(events) == 100
		var acknowledged []string
		for _, event := range events {
			if !supported(event.Kind) {
				acknowledged = append(acknowledged, event.ID)
				continue
			}
			payload, _ := json.Marshal(workerPayload{ID: event.ID, OperatorID: event.OperatorID})
			if _, err := a.Jobs.EnqueueTx(tx, jobs.Input{Queue: queue, Kind: kind, BusinessKey: event.ID, Payload: payload, MaxAttempts: 12}); err != nil {
				return err
			}
		}
		if len(acknowledged) != 0 {
			return tx.Table(table).Where("id IN ?", acknowledged).Update("published_at", gorm.Expr("clock_timestamp()")).Error
		}
		return nil
	})
	return more, err
}

func (a *Application) runMaintenance(ctx context.Context, job jobs.Job) error {
	var p workerPayload
	if e := json.Unmarshal(job.Payload, &p); e != nil {
		return e
	}
	switch job.Kind {
	case "brand_domain":
		return a.Branding.CheckPendingDomain(ctx, p.ID, a.DomainVerifier)
	case "catalog_changes":
		_, e := a.CatalogChanges.Run(ctx, 10)
		return e
	case "registration_release":
		_, e := a.Incentives.ReleaseExpiredRegistrationPromises(ctx, nil, 100)
		return e
	case "unpaid_orders":
		orderErr := a.expireUnpaidOrders(ctx, 50)
		campaignErr := a.Incentives.ExpireCampaignReservations(ctx, 50)
		return errors.Join(orderErr, campaignErr, a.reconcileExpiredPayments(ctx))
	case "kvoucher_payments":
		// Pending jobs created by the previous scheduler remain runnable.
		_, e := a.reconcileOpenKVoucher(ctx, 10)
		return e
	case "registration_reward":
		return a.Incentives.DeliverRegistrationRewards(ctx, nil, p.ID)
	case "remediation_events":
		_, e := a.Remediation.RelayEvents(ctx, nil, 100, a.publishRemediationEvent)
		return e
	case "incentive_events":
		return a.queueIncentiveNotifications(ctx)
	case "incentive_notification":
		return a.Incentives.PublishEvent(ctx, nil, p.ID, operations.IncentiveNotifications{Operations: a.Operations, Audience: a.Incentives})
	case "commerce_notification":
		return a.Commerce.PublishEvent(ctx, nil, p.ID, operations.CommerceNotifications{Operations: a.Operations, Audience: a.Commerce})
	case "qualification":
		return a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			own, e := a.Organization.CurrentOwnership(ctx, tx, p.CustomerID)
			if e != nil {
				return e
			}
			if own.OperatorID != p.OperatorID {
				return nil
			}
			var at time.Time
			if e = tx.Raw("SELECT clock_timestamp()").Row().Scan(&at); e != nil {
				return e
			}
			_, e = a.Incentives.Advance(ctx, tx, p.OperatorID, p.CustomerID, at)
			return e
		})
	case "expiry":
		return a.Usage.ExpireCustomerCredits(ctx, p.OperatorID, p.CustomerID)
	case "renewal":
		return a.runScheduledRenewal(ctx, job)
	case "renewal_pause":
		return a.runRenewalPause(ctx, p)
	case "package_change":
		return a.runPackageChange(ctx, p)
	case "usage":
		r, e := a.Usage.GetRequest(ctx, p.CustomerID, p.ID)
		if e != nil {
			return e
		}
		if r.SettlementAttemptID != nil && (r.Status == "executing" || r.Status == "awaiting_usage") {
			_, e = a.Usage.ReconcileSettlement(ctx, r.ID)
			return e
		}
		if r.Status == "completed" && r.Operation == modelruntime.Video {
			_, e = a.Usage.RefreshAsync(ctx, r.ID)
			return e
		}
		if !time.Now().Before(r.UsageDeadline) {
			_, e = a.Usage.ResolveTimeout(ctx, r.ID)
			return e
		}
		if r.Operation == modelruntime.Video {
			_, e = a.Usage.RefreshAsync(ctx, r.ID)
			return e
		}
		return nil
	case "image_task":
		r, e := a.Usage.GetRequest(ctx, p.CustomerID, p.ID)
		if e != nil {
			return e
		}
		return a.Usage.RunImageTask(ctx, r)
	case "delivery":
		o, e := a.Commerce.GetOrder(ctx, nil, p.CustomerID, p.ID)
		if e != nil {
			return e
		}
		return a.deliverPaidCustomerOrder(ctx, o, "system:delivery-recovery")
	case "risks":
		_, e := a.Operations.RunRisks(ctx, p.OperatorID)
		return e
	case "restriction_reviews":
		_, e := a.Operations.RunRestrictionReviews(ctx, p.OperatorID)
		return e
	case "invoice_review":
		_, e := a.Operations.ReviewInvoices(ctx, p.OperatorID, 50)
		return e
	case "retention":
		_, e := a.runRetentionTick(ctx)
		return e
	case "partition_maintenance":
		return db.EnsureMonthlyPartitions(ctx, a.DB)
	}
	return errors.New("unknown maintenance kind")
}
func safeWorkerError(kind string, e error) string {
	switch {
	case errors.Is(e, organization.ErrBusinessClosed):
		return kind + ": business_closed"
	case errors.Is(e, ledger.ErrInsufficient):
		return kind + ": insufficient_asset"
	case errors.Is(e, commerce.ErrNotPaid):
		return kind + ": original_order_not_fully_paid"
	case errors.Is(e, organization.ErrStaleOwnership):
		return kind + ": ownership_changed"
	}
	return kind + ": dependency_or_state_requires_review"
}
func (a *Application) RunMaintenanceJobs(ctx context.Context, owner string, limit int) error {
	return a.runPortalJobs(ctx, "portal-maintenance", owner, limit)
}

func (a *Application) runPortalJobs(ctx context.Context, queue, owner string, limit int) error {
	if limit < 1 || limit > 100 {
		limit = 1
	}
	for i := 0; i < limit; i++ {
		claimed, e := a.Jobs.Claim(ctx, queue, owner, 60*time.Second, 1)
		if e != nil {
			return e
		}
		if len(claimed) == 0 {
			return nil
		}
		job := claimed[0]
		limit := 45 * time.Second
		if job.Kind == "image_task" {
			limit = a.Usage.UsageTimeout
			if e = a.Jobs.ExtendLease(ctx, job.ID, owner, job.Fence, limit+15*time.Second); e != nil {
				return e
			}
		}
		taskCtx, cancel := context.WithTimeout(ctx, limit)
		e = a.runMaintenance(taskCtx, job)
		cancel()
		a.Metrics.Job(job.Kind, e != nil)
		if e != nil {
			if failure := a.Jobs.Fail(ctx, job.ID, owner, job.Fence, safeWorkerError(job.Kind, e)); failure != nil && !errors.Is(failure, jobs.ErrLeaseLost) {
				return failure
			}
			continue
		}
		if e = a.Jobs.Complete(ctx, job.ID, owner, job.Fence); e != nil && !errors.Is(e, jobs.ErrLeaseLost) {
			return e
		}
	}
	return nil
}

func pollWorker(ctx context.Context, minimum, maximum time.Duration, run func() bool) {
	delay := minimum
	for ctx.Err() == nil {
		if run() {
			delay = minimum
		} else {
			delay = min(2*delay, maximum)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// RunWorker runs the new application's queues. External I/O is performed only
// by APIs with their own durable intent/claim or by the currently leased job.
func (a *Application) RunWorker(ctx context.Context, concurrency int, onError func(string, error)) {
	if concurrency < 1 {
		concurrency = 4
	}
	if concurrency > 64 {
		concurrency = 64
	}
	report := func(kind string, e error) {
		if e != nil && ctx.Err() == nil && onError != nil {
			onError(kind, e)
		}
	}
	var workers sync.WaitGroup
	generalWake, imageWake, discoveryWake := newWorkerWake(), newWorkerWake(), newWorkerWake()
	pricingWake, renewalsWake := make(chan struct{}, 1), make(chan struct{}, 1)
	directoryWake := make(chan struct{}, 1)
	generalQueues := a.generalWorkerQueues()
	imageQueues := []workerQueue{{imageTaskQueue, "image_task", func(ctx context.Context, owner string) error {
		return a.runPortalJobs(ctx, imageTaskQueue, owner, 1)
	}}}
	workers.Go(func() { a.runWorkerPool(ctx, "worker", concurrency, generalQueues, generalWake, report) })
	workers.Go(func() { a.runWorkerPool(ctx, "image-worker", min(concurrency, 4), imageQueues, imageWake, report) })
	workers.Go(func() { a.runWorkerDiscovery(ctx, discoveryWake, report) })
	workers.Go(func() {
		a.runRenewalChecks(ctx, renewalsWake, func(task string, err error) {
			if err == nil {
				a.workerRenewalHeartbeat.Store(time.Now().UnixNano())
			}
			report(task, err)
		})
	})
	workers.Go(func() {
		pollWorker(ctx, 5*time.Second, time.Minute, func() bool {
			err := a.listenWorkerWakes(ctx, func(name string) {
				switch name {
				case "":
					generalWake.send(name)
					imageWake.send(name)
					discoveryWake.send(name)
					signalWorker(pricingWake)
					signalWorker(directoryWake)
					signalWorker(renewalsWake)
				case imageTaskQueue:
					imageWake.send(name)
				case "unpaid_orders", "usage", "commerce_events", "incentive_events", "remediation_events", "delivery_recovery", "registration_rewards":
					discoveryWake.send(name)
				case "model_pricing":
					signalWorker(pricingWake)
				case "model_directory":
					signalWorker(directoryWake)
				case "renewals":
					signalWorker(renewalsWake)
				default:
					for _, queue := range generalQueues {
						if name == queue.name {
							generalWake.send(name)
							return
						}
					}
				}
			})
			report("worker_wakeup", err)
			return false
		})
	})
	if a.ModelPricing != nil {
		workers.Go(func() {
			runModelReferenceSync(ctx, "model_pricing", pricingWake, report, a.ModelPricing.NextSyncAt, a.ModelPricing.RunSync)
		})
		workers.Go(func() {
			runModelReferenceSync(ctx, "model_directory", directoryWake, report, a.ModelPricing.NextDirectoryWorkAt, func(ctx context.Context) error {
				return a.ModelPricing.RunDirectoryWork(ctx, a.RefreshOfficialPoolPrices)
			})
		})
	}
	kvoucherWake := make(chan struct{}, 1)
	workers.Go(func() {
		pollWorker(ctx, 5*time.Second, time.Minute, func() bool {
			report("kvoucher_wakeup", a.listenKVoucherChecks(ctx, kvoucherWake))
			return false
		})
	})
	workers.Go(func() { a.runKVoucherChecks(ctx, kvoucherWake, report) })
	workers.Go(func() {
		pollWorker(ctx, time.Minute, time.Minute, func() bool {
			report("risk_checks", a.runRiskChecks(ctx))
			return false
		})
	})
	workers.Go(func() {
		pollWorker(ctx, time.Minute, time.Minute, func() bool {
			report("payment_quote_rates", a.Payments.RefreshQuoteRates(ctx))
			return false
		})
	})
	workers.Go(func() {
		pollWorker(ctx, 2*time.Second, time.Minute, func() bool {
			work, cancel := context.WithTimeout(ctx, 45*time.Second)
			more, err := a.runRetentionTick(work)
			cancel()
			report("retention", a.recordWorkerScan(ctx, "retention", "global", workerPayload{}, err))
			return more
		})
	})

	<-ctx.Done()
	workers.Wait()
}
