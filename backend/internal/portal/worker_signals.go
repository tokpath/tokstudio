package portal

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// Keep every distinct category even when multiple transactions commit before
// the scheduler can read the first notification.
type workerWake struct {
	mu      sync.Mutex
	pending map[string]bool
	signal  chan struct{}
}

func newWorkerWake() *workerWake {
	return &workerWake{signal: make(chan struct{}, 1)}
}

func signalWorker(wake chan<- struct{}) {
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (w *workerWake) send(name string) {
	w.mu.Lock()
	if w.pending == nil {
		w.pending = make(map[string]bool)
	}
	w.pending[name] = true
	w.mu.Unlock()
	signalWorker(w.signal)
}

func (w *workerWake) take() map[string]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	pending := w.pending
	w.pending = nil
	return pending
}

func (a *Application) listenWorkerWakes(ctx context.Context, notify func(string)) error {
	pool, err := a.DB.DB()
	if err != nil {
		return err
	}
	connection, err := pool.Conn(ctx)
	if err != nil {
		return err
	}
	defer connection.Close()
	return connection.Raw(func(connection any) error {
		adapter, ok := connection.(*stdlib.Conn)
		if !ok {
			return errors.New("worker notifications require a PostgreSQL connection")
		}
		client := adapter.Conn()
		var channel string
		if err := client.QueryRow(ctx, `SELECT 'tokenhub_worker_'||md5(current_schema())`).Scan(&channel); err != nil {
			return err
		}
		identifier := pgx.Identifier{channel}.Sanitize()
		if _, err := client.Exec(ctx, "LISTEN "+identifier); err != nil {
			return err
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			if _, err := client.Exec(cleanup, "UNLISTEN "+identifier); err != nil {
				_ = client.Close(cleanup)
			}
		}()
		// Check after registering as well as at startup, including when the
		// worker has missed commits while its connection was unavailable.
		notify("")
		for {
			message, err := client.WaitForNotification(ctx)
			if err != nil {
				return err
			}
			notify(message.Payload)
		}
	})
}

const (
	workerDiscoveryFallback = 30 * time.Second
	workerDiscoveryActive   = 5 * time.Second
	workerDiscoverySpacing  = 250 * time.Millisecond
)

type workerDiscoveryCheck struct {
	name, task            string
	run                   func(context.Context) (bool, error)
	activeInterval        time.Duration
	next, lastRun, lastOK time.Time
}

func (a *Application) runWorkerDiscovery(ctx context.Context, wake *workerWake, report func(string, error)) {
	checks := []workerDiscoveryCheck{
		{name: "unpaid_orders", task: "unpaid_order_discovery", run: a.discoverUnpaidOrderWork, activeInterval: workerDiscoveryActive},
		{name: "usage", task: "usage_discovery", run: a.discoverUsageWorkerTasks, activeInterval: workerDiscoveryActive},
		{name: "commerce_events", task: "commerce_event_discovery", run: a.discoverCommerceNotifications, activeInterval: workerDiscoverySpacing},
		{name: "incentive_events", task: "incentive_event_discovery", run: a.discoverIncentiveNotifications, activeInterval: workerDiscoverySpacing},
		{name: "remediation_events", task: "remediation_event_discovery", run: a.discoverRemediationWorkerTasks, activeInterval: workerDiscoveryActive},
		{name: "delivery_recovery", task: "delivery_discovery", run: a.discoverDeliveryWorkerTasks, activeInterval: workerDiscoveryActive},
		{name: "registration_rewards", task: "registration_discovery", run: a.discoverRegistrationRewards, activeInterval: workerDiscoveryActive},
		{task: "discovery", run: func(ctx context.Context) (bool, error) { return a.discoverWorkerTasks(ctx, true) }, activeInterval: workerDiscoveryActive},
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for ctx.Err() == nil {
		hints := wake.take()
		next := time.Now().Add(workerDiscoveryFallback)
		oldestSuccess := time.Now()
		for i := range checks {
			check := &checks[i]
			now := time.Now()
			if hints[""] || hints[check.name] {
				check.next = minTime(check.next, check.lastRun.Add(workerDiscoverySpacing))
			}
			if !now.Before(check.next) {
				more, err := check.run(ctx)
				check.lastRun = time.Now()
				delay := workerDiscoveryFallback
				if err != nil {
					delay = workerDiscoveryActive
				} else {
					check.lastOK = check.lastRun
					if more {
						delay = check.activeInterval
					}
				}
				check.next = check.lastRun.Add(delay)
				report(check.task, err)
			}
			next = minTime(next, check.next)
			oldestSuccess = minTime(oldestSuccess, check.lastOK)
		}
		if !oldestSuccess.IsZero() {
			a.workerHeartbeat.Store(oldestSuccess.UnixNano())
		}
		timer.Reset(time.Until(next))
		select {
		case <-ctx.Done():
			return
		case <-wake.signal:
		case <-timer.C:
		}
	}
}

func minTime(first, second time.Time) time.Time {
	if second.Before(first) {
		return second
	}
	return first
}

func runModelReferenceSync(ctx context.Context, task string, wake <-chan struct{}, report func(string, error), nextSyncAt func(context.Context) (time.Time, error), runSync func(context.Context) error) {
	const fallback = time.Minute
	for ctx.Err() == nil {
		wait := fallback
		next, err := nextSyncAt(ctx)
		if err == nil && !time.Now().Before(next) {
			err = runSync(ctx)
			wait = workerDiscoveryActive
		} else if err == nil {
			wait = min(wait, time.Until(next))
		} else {
			wait = workerDiscoveryActive
		}
		report(task, err)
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
