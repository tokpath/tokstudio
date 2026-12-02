package portal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/jobs"
	"github.com/tokpath/tokstudio/backend/internal/platform/db"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func startTestWorkerListener(t *testing.T, a *Application, wake func(string)) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	started, done := make(chan struct{}), make(chan struct{})
	var listenErr error
	go func() {
		defer close(done)
		listenErr = a.listenWorkerWakes(ctx, func(name string) {
			if name == "" {
				close(started)
				return
			}
			wake(name)
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("worker listener did not stop after cancellation")
		}
	})
	select {
	case <-started:
	case <-done:
		t.Fatalf("worker listener exited at startup: %v", listenErr)
	case <-time.After(5 * time.Second):
		t.Fatal("worker listener did not start")
	}
}

type workerProbeLogger struct {
	logger.Interface
	probes chan struct{}
}

func (l workerProbeLogger) Trace(_ context.Context, _ time.Time, statement func() (string, int64), _ error) {
	sql, _ := statement()
	if strings.Contains(sql, "FROM unnest(string_to_array(") {
		signalWorker(l.probes)
	}
}

func TestPostgresWorkerPoolSharesIdleDiscoveryAndDrainsConcurrentBurst(t *testing.T) {
	gdb := dbtest.New(t)
	if err := db.Apply(gdb, AllMigrations()); err != nil {
		t.Fatal(err)
	}
	probes := make(chan struct{}, 1)
	gdb = gdb.Session(&gorm.Session{Logger: workerProbeLogger{Interface: logger.Default, probes: probes}})
	a := &Application{DB: gdb, Jobs: jobs.New(gdb)}
	wake := newWorkerWake()
	startTestWorkerListener(t, a, wake.send)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started := make(chan jobs.Job, 10)
	release := make(chan struct{})
	run := func(ctx context.Context, owner string) error {
		claimed, err := a.Jobs.Claim(ctx, imageTaskQueue, owner, 30*time.Second, 1)
		if err != nil || len(claimed) == 0 {
			return err
		}
		job := claimed[0]
		started <- job
		if job.Kind == "burst" {
			select {
			case <-release:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if job.Kind == "retry" && job.Attempts == 1 {
			return a.Jobs.Fail(ctx, job.ID, owner, job.Fence, "test retry")
		}
		return a.Jobs.Complete(ctx, job.ID, owner, job.Fence)
	}
	workerErrors := make(chan error, 10)
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.runWorkerPool(ctx, "test-image", 4, []workerQueue{{imageTaskQueue, "image_task", run}}, wake, func(task string, err error) {
			if err != nil && ctx.Err() == nil {
				workerErrors <- fmt.Errorf("%s: %w", task, err)
			}
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("worker pool did not stop after cancellation")
		}
	})
	select {
	case <-probes:
	case <-time.After(3 * time.Second):
		t.Fatal("initial queue plan did not run")
	}
	select {
	case err := <-workerErrors:
		t.Fatal(err)
	case <-probes:
		t.Fatal("idle image slots repeated the shared queue probe")
	case <-time.After(2100 * time.Millisecond):
	}

	if err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for index := range 5 {
			if _, err := a.Jobs.EnqueueTx(tx, jobs.Input{Queue: imageTaskQueue, Kind: "burst", BusinessKey: fmt.Sprint(index)}); err != nil {
				return err
			}
		}
		select {
		case <-probes:
			return errors.New("the open transaction woke the worker before commit")
		case <-time.After(100 * time.Millisecond):
			return nil
		}
	}); err != nil {
		t.Fatal(err)
	}
	nextJob := func() jobs.Job {
		t.Helper()
		select {
		case job := <-started:
			return job
		case err := <-workerErrors:
			t.Fatal(err)
		case <-time.After(3 * time.Second):
			t.Fatal("worker missed a committed or newly due job")
		}
		return jobs.Job{}
	}
	seen := make(map[string]bool)
	for range 4 {
		job := nextJob()
		if seen[job.ID] || job.Kind != "burst" {
			t.Fatal("duplicate or unexpected concurrent claim", job.ID)
		}
		seen[job.ID] = true
	}
	select {
	case <-started:
		t.Fatal("the full image pool claimed another job")
	default:
	}
	close(release)
	if job := nextJob(); seen[job.ID] || job.Kind != "burst" {
		t.Fatal("the pool did not refill with the remaining committed job", job.ID)
	}

	retry, err := a.Jobs.Enqueue(ctx, jobs.Input{Queue: imageTaskQueue, Kind: "retry", BusinessKey: "retry"})
	if err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if job := nextJob(); job.ID != retry.ID || job.Attempts != attempt {
			t.Fatal("unexpected retry lease", job.ID, job.Attempts)
		}
	}

	var interrupted jobs.Job
	if err := gdb.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		service := jobs.New(tx)
		if _, err := service.Enqueue(ctx, jobs.Input{Queue: imageTaskQueue, Kind: "restart", BusinessKey: "expired-lease"}); err != nil {
			return err
		}
		claimed, err := service.Claim(ctx, imageTaskQueue, "stopped-worker", time.Second, 1)
		if err != nil {
			return err
		}
		if len(claimed) != 1 {
			return errors.New("could not prepare an interrupted claim")
		}
		interrupted = claimed[0]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if job := nextJob(); job.ID != interrupted.ID || job.Fence != interrupted.Fence+1 || job.Attempts != 2 {
		t.Fatal("worker did not reclaim the expired lease with a new fence", job.ID, job.Fence, job.Attempts)
	}
}

func TestPostgresWorkerNativeAndPricingWakesAreCategorized(t *testing.T) {
	gdb := dbtest.New(t)
	if err := db.Apply(gdb, AllMigrations()); err != nil {
		t.Fatal(err)
	}
	if err := gdb.Exec("UPDATE model_pricing_settings SET sync_requested=false").Error; err != nil {
		t.Fatal(err)
	}
	a := &Application{DB: gdb}
	wakes := make(chan string, 10)
	startTestWorkerListener(t, a, func(name string) { wakes <- name })
	if err := gdb.Transaction(func(tx *gorm.DB) error {
		for _, sql := range []string{
			`INSERT INTO payments_merchants(id,operator_id,driver,definition,credentials_ciphertext,enabled,version)
 VALUES('merchant','operator','manual','{}','',true,1)`,
			`INSERT INTO payments_webhook_inbox(merchant_id,event_id,body_digest,hint,state,received_at,next_attempt_at)
 VALUES('merchant','event','digest','{}','pending',clock_timestamp(),clock_timestamp()+interval '1 minute')`,
			`INSERT INTO operations_exports(id,operator_id,requested_by,kind,from_at,to_at,state,created_at,expires_at)
 VALUES(gen_random_uuid(),gen_random_uuid(),gen_random_uuid(),'financial',now()-interval '1 day',now(),'pending',now(),now()+interval '1 day')`,
			`WITH notification AS (INSERT INTO operations_notifications(id,operator_id,recipient_id,business_key,category,severity,title,body,reference,fingerprint,created_at)
 VALUES(gen_random_uuid(),gen_random_uuid(),gen_random_uuid(),'worker-native','mandatory','info','','','','',now()) RETURNING id)
 INSERT INTO operations_deliveries(notification_id,message_ciphertext,state,next_attempt_at) SELECT id,'','pending',now() FROM notification`,
			`INSERT INTO cooperation_replenishment_authorizations(id,buyer_id,supplier_id,quote_id,trigger_available_atg,period_limit_money,period,
 mode,payment_ciphertext,consent_reference,enabled,version,authorized_by,updated_at)
 VALUES(gen_random_uuid(),gen_random_uuid(),gen_random_uuid(),gen_random_uuid(),1,1,'month','offline','','',true,1,gen_random_uuid(),now())`,
			`INSERT INTO incentives_events(id,operator_id,aggregate_id,kind,payload,created_at)
 VALUES(gen_random_uuid(),gen_random_uuid(),gen_random_uuid(),'fixture','{}',now())`,
			`INSERT INTO remediation_events(id,operator_id,subject_id,action,actor_id,evidence,data,created_at)
 VALUES(gen_random_uuid(),gen_random_uuid(),gen_random_uuid(),'fixture','fixture','','{}',now())`,
			`UPDATE model_pricing_settings SET sync_requested=true WHERE id='platform'`,
		} {
			if err := tx.Exec(sql).Error; err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{
		"payments": true, "notifications": true, "exports": true, "replenishment": true,
		"incentive_events": true, "remediation_events": true, "model_pricing": true,
	}
	deadline := time.After(3 * time.Second)
	for len(want) != 0 {
		select {
		case name := <-wakes:
			if !want[name] {
				t.Fatal("unexpected worker wake", name)
			}
			delete(want, name)
		case <-deadline:
			t.Fatal("missing worker wakes", want)
		}
	}
	plans, err := a.workerQueuePlans(t.Context(), []string{"payments", "notifications", "exports", "replenishment"}, 4)
	if err != nil || len(plans) != 4 {
		t.Fatal("native queue plans", plans, err)
	}
	for _, plan := range plans {
		if plan.Name == "payments" {
			if plan.Ready != 0 || plan.Next == nil || !plan.Next.After(plan.Now.Add(30*time.Second)) {
				t.Fatal("payment retry deadline was not visible", plan)
			}
		} else if plan.Ready != 1 || plan.Next != nil {
			t.Fatal("native source was not ready", plan)
		}
	}
}
