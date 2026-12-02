package portal

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
)

const (
	workerQueueFallback = 30 * time.Second
	workerQueueRefill   = 50 * time.Millisecond
	workerQueueRetry    = 2 * time.Second
)

type workerQueue struct {
	name string
	task string
	run  func(context.Context, string) error
}

func (a *Application) generalWorkerQueues() []workerQueue {
	return []workerQueue{
		{"portal-mail", "mail", func(ctx context.Context, owner string) error { return a.RunMailJobs(ctx, owner, 1) }},
		{"portal-delivery", "delivery", func(ctx context.Context, owner string) error { return a.RunDeliveryJobs(ctx, owner, 1) }},
		{"portal-price-check", "price_checks", func(ctx context.Context, owner string) error { return a.RunPriceChecks(ctx, owner, 1) }},
		{"portal-maintenance", "maintenance", func(ctx context.Context, owner string) error { return a.RunMaintenanceJobs(ctx, owner, 1) }},
		{"portal-commerce-notifications", "commerce_notification", func(ctx context.Context, owner string) error {
			return a.runPortalJobs(ctx, "portal-commerce-notifications", owner, 1)
		}},
		{"portal-incentive-notifications", "incentive_notification", func(ctx context.Context, owner string) error {
			return a.runPortalJobs(ctx, "portal-incentive-notifications", owner, 1)
		}},
		{"payments", "payments", func(ctx context.Context, _ string) error { _, err := a.Payments.RunPending(ctx, 1); return err }},
		{"notifications", "notifications", func(ctx context.Context, _ string) error {
			_, err := a.Operations.RunNotifications(ctx, 1)
			return err
		}},
		{"exports", "exports", func(ctx context.Context, _ string) error {
			_, err := a.Operations.RunExports(ctx, 1)
			return err
		}},
		{"replenishment", "replenishment", func(ctx context.Context, _ string) error {
			_, err := a.AutoReplenishments.Run(ctx, 1)
			return err
		}},
	}
}

type workerQueuePlan struct {
	Name  string
	Ready int
	Next  *time.Time
	Now   time.Time
}

// One bounded read finds both available work and the next retry or lease expiry
// for the requested queues. Claims still use the respective services' locking,
// fencing and business rules. An expired final attempt must wake its queue too.
// The replenishment branches mirror Replenisher.Run's authorization and attempt
// checks so a blocked attempt wakes at its next eligible time.
func (a *Application) workerQueuePlans(ctx context.Context, names []string, capacity int) ([]workerQueuePlan, error) {
	var plans []workerQueuePlan
	err := a.DB.WithContext(ctx).Raw(`WITH batch AS (SELECT ?::integer AS capacity)
SELECT q.name, count(*) FILTER (WHERE work.at<=statement_timestamp()) AS ready,
 min(work.at) FILTER (WHERE work.at>statement_timestamp()) AS next, statement_timestamp() AS now
FROM unnest(string_to_array(?, ',')) AS q(name)
LEFT JOIN LATERAL (
 (SELECT available_at AS at FROM durable_jobs
  WHERE q.name LIKE 'portal-%' AND queue=q.name AND status='pending' AND attempts<max_attempts
  ORDER BY available_at LIMIT (SELECT capacity FROM batch))
 UNION ALL
 (SELECT lease_until FROM durable_jobs
  WHERE q.name LIKE 'portal-%' AND queue=q.name AND status='running'
  ORDER BY lease_until LIMIT (SELECT capacity FROM batch))
 UNION ALL
 (SELECT next_attempt_at FROM payments_webhook_inbox WHERE q.name='payments' AND state='pending'
  ORDER BY next_attempt_at LIMIT (SELECT capacity FROM batch))
 UNION ALL
 (SELECT lease_until FROM payments_webhook_inbox WHERE q.name='payments' AND state='processing' AND lease_until IS NOT NULL
  ORDER BY lease_until LIMIT (SELECT capacity FROM batch))
 UNION ALL
 (SELECT fact_recovery_after FROM payments_verified_facts WHERE q.name='payments' AND kind='receipt'
  AND COALESCE(receipt_id,'')='' AND state IN ('awaiting_settlement','verified_pending_receipt','verified')
  ORDER BY fact_recovery_after LIMIT (SELECT capacity FROM batch))
 UNION ALL
 (SELECT next_attempt_at FROM operations_deliveries WHERE q.name='notifications' AND state='pending'
  ORDER BY next_attempt_at LIMIT (SELECT capacity FROM batch))
 UNION ALL
 (SELECT lease_until FROM operations_deliveries WHERE q.name='notifications' AND state='processing' AND lease_until IS NOT NULL
  ORDER BY lease_until LIMIT (SELECT capacity FROM batch))
 UNION ALL
 (SELECT statement_timestamp() FROM operations_exports WHERE q.name='exports' AND state='pending' AND expires_at>statement_timestamp()
  ORDER BY expires_at LIMIT (SELECT capacity FROM batch))
 UNION ALL
 (SELECT lease_until FROM operations_exports WHERE q.name='exports' AND state='processing' AND lease_until<expires_at
  AND expires_at>statement_timestamp() ORDER BY lease_until LIMIT (SELECT capacity FROM batch))
 UNION ALL
 (SELECT CASE WHEN a.updated_at>a.last_checked_at THEN statement_timestamp() ELSE a.last_checked_at+interval '30 seconds' END AS at
  FROM cooperation_replenishment_authorizations a WHERE q.name='replenishment' AND a.enabled
  AND NOT EXISTS (SELECT 1 FROM cooperation_replenishment_attempts j WHERE j.buyer_id=a.buyer_id
   AND j.state NOT IN ('completed','cancelled_unpaid','failed_unpaid'))
  ORDER BY at LIMIT (SELECT capacity FROM batch))
 UNION ALL
 (SELECT GREATEST(j.lease_until, CASE WHEN j.state='prepared' OR j.error_code=''
   OR EXISTS (SELECT 1 FROM cooperation_purchase_orders p WHERE p.id=j.purchase_order_id
     AND (p.status IN ('completed','closed') OR p.status='paid' AND j.error_code<>'verified_payment_delivery_pending'))
   OR EXISTS (SELECT 1 FROM cooperation_purchase_orders p JOIN payments_verified_facts f
     ON f.order_id=p.id::text AND f.operator_id=p.supplier_id::text AND f.kind='receipt'
     WHERE p.id=j.purchase_order_id AND f.receipt_id IS NOT NULL AND f.observed_at>j.updated_at)
   THEN statement_timestamp() ELSE j.updated_at+interval '30 seconds' END) AS at
  FROM cooperation_replenishment_attempts j WHERE q.name='replenishment'
  AND j.state NOT IN ('completed','cancelled_unpaid','failed_unpaid')
  ORDER BY at LIMIT (SELECT capacity FROM batch))
) work ON true
GROUP BY q.name`, capacity, strings.Join(names, ",")).Scan(&plans).Error
	return plans, err
}

type workerQueueState struct {
	ready   int
	checkAt time.Time
}

type workerQueueResult struct {
	index int
	err   error
}

// Each pool shares one readiness planner. Workers can run any ready queue in
// their pool, but each slot holds at most one claim and rotates among queues.
func (a *Application) runWorkerPool(ctx context.Context, ownerPrefix string, capacity int, queues []workerQueue, wake *workerWake, report func(string, error)) {
	work := make(chan int, capacity)
	done := make(chan workerQueueResult, capacity)
	var workers sync.WaitGroup
	defer workers.Wait()
	for range capacity {
		workers.Go(func() {
			owner := ownerPrefix + ":" + uuid.NewString()
			for ctx.Err() == nil {
				select {
				case <-ctx.Done():
					return
				case index := <-work:
					if ctx.Err() == nil {
						done <- workerQueueResult{index, queues[index].run(ctx, owner)}
					}
				}
			}
		})
	}

	states := make([]workerQueueState, len(queues))
	indices := make(map[string]int, len(queues))
	for index, queue := range queues {
		indices[queue.name] = index
	}
	free, cursor := capacity, 0
	nextFallback := time.Now()
	timer := time.NewTimer(0)
	defer timer.Stop()
	for ctx.Err() == nil {
		now := time.Now()
		hints := wake.take()
		if !now.Before(nextFallback) || hints[""] {
			for index := range states {
				states[index].checkAt = now
			}
			nextFallback = now.Add(workerQueueFallback)
		}
		for name := range hints {
			if index, ok := indices[name]; ok {
				states[index].checkAt = now
			}
		}
		var names []string
		for index, state := range states {
			if !state.checkAt.IsZero() && !now.Before(state.checkAt) {
				names = append(names, queues[index].name)
			}
		}
		if free > 0 && len(names) != 0 {
			plans, err := a.workerQueuePlans(ctx, names, capacity)
			report("job_discovery", err)
			observed := time.Now()
			for _, name := range names {
				states[indices[name]] = workerQueueState{}
				if err != nil {
					states[indices[name]].checkAt = observed.Add(workerQueueRetry)
				}
			}
			if err == nil {
				for _, plan := range plans {
					state := &states[indices[plan.Name]]
					state.ready = min(capacity, plan.Ready)
					if plan.Next != nil {
						state.checkAt = observed.Add(plan.Next.Sub(plan.Now))
					}
				}
			}
		}
		for unavailable := 0; free > 0 && unavailable < len(queues); cursor = (cursor + 1) % len(queues) {
			if states[cursor].ready == 0 {
				unavailable++
				continue
			}
			work <- cursor
			states[cursor].ready--
			free--
			unavailable = 0
		}
		next := nextFallback
		if free > 0 {
			for _, state := range states {
				if !state.checkAt.IsZero() && state.checkAt.Before(next) {
					next = state.checkAt
				}
			}
		}
		timer.Reset(time.Until(next))
		select {
		case <-ctx.Done():
			return
		case <-wake.signal:
		case <-timer.C:
		case result := <-done:
			free++
			state := &states[result.index]
			checkAt := time.Now().Add(workerQueueRefill)
			if result.err != nil {
				report(queues[result.index].task, result.err)
				state.ready = 0
				checkAt = time.Now().Add(workerQueueRetry)
			}
			if state.ready == 0 && (state.checkAt.IsZero() || checkAt.Before(state.checkAt) || result.err != nil) {
				state.checkAt = checkAt
			}
		}
	}
}
