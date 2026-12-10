package portal

import (
	"context"
	"encoding/json"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"net/netip"
	"regexp"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/platform/observability"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

const (
	modelDiagnosticContextKey = "model_diagnostic_capture"
	modelDiagnosticWorkers    = 4
	modelDiagnosticQueueDepth = 128
	modelDiagnosticQueueBytes = 64 << 20
	modelDiagnosticWriteLimit = 10 * time.Second
)

var (
	modelDiagnosticRay   = regexp.MustCompile(`^[A-Fa-f0-9]{16,32}(-[A-Z]{3})?$`)
	modelDiagnosticModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$`)
)

type modelDiagnosticProtocol struct {
	Model        string `json:"model,omitempty"`
	Action       string `json:"action,omitempty"`
	Alt          string `json:"alt,omitempty"`
	Voice        string `json:"voice_id,omitempty"`
	OutputFormat string `json:"output_format,omitempty"`
}

type modelDiagnosticJob struct {
	record    modelDiagnostic
	protocol  modelDiagnosticProtocol
	payload   []byte
	sanitized bool
}

type modelDiagnosticQueue struct {
	mu      sync.Mutex
	closed  bool
	bytes   int
	shards  [modelDiagnosticWorkers]chan modelDiagnosticJob
	stop    context.CancelFunc
	done    chan struct{}
	metrics *observability.Metrics
}

func newModelDiagnosticQueue(metrics *observability.Metrics, write func(context.Context, modelDiagnostic, []byte) error) *modelDiagnosticQueue {
	ctx, stop := context.WithCancel(context.Background())
	queue := &modelDiagnosticQueue{stop: stop, done: make(chan struct{}), metrics: metrics}
	var workers sync.WaitGroup
	for i := range queue.shards {
		queue.shards[i] = make(chan modelDiagnosticJob, modelDiagnosticQueueDepth)
		jobs := queue.shards[i]
		workers.Go(func() {
			for job := range jobs {
				if ctx.Err() != nil {
					return
				}
				queue.write(ctx, write, job)
			}
		})
	}
	go func() {
		workers.Wait()
		close(queue.done)
	}()
	return queue
}

func (q *modelDiagnosticQueue) enqueue(shard int, job modelDiagnosticJob) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		q.metrics.ModelDiagnostic("queue_closed")
		return false
	}
	if q.bytes+cap(job.payload) > modelDiagnosticQueueBytes {
		q.metrics.ModelDiagnostic("payload_capacity")
		job.payload = nil
	}
	select {
	case q.shards[shard] <- job:
		q.bytes += cap(job.payload)
		return true
	default:
		q.metrics.ModelDiagnostic("queue_full")
		return false
	}
}

func (q *modelDiagnosticQueue) write(ctx context.Context, persist func(context.Context, modelDiagnostic, []byte) error, job modelDiagnosticJob) {
	defer func() {
		q.mu.Lock()
		q.bytes -= cap(job.payload)
		q.mu.Unlock()
	}()
	defer recoverModelDiagnostic(q.metrics)
	snapshot := job.payload
	if len(snapshot) > 0 && !job.sanitized {
		var err error
		snapshot, err = modelDiagnosticPayload("application/json", job.payload)
		if err != nil {
			q.metrics.ModelDiagnostic("payload_unavailable")
			snapshot = nil
		}
	}
	if len(snapshot) > 0 && job.protocol != (modelDiagnosticProtocol{}) {
		var err error
		snapshot, err = json.Marshal(struct {
			Body     json.RawMessage         `json:"body"`
			Protocol modelDiagnosticProtocol `json:"protocol"`
		}{snapshot, job.protocol})
		if err != nil {
			q.metrics.ModelDiagnostic("payload_unavailable")
			snapshot = nil
		}
	}
	writeCtx, cancel := context.WithTimeout(ctx, modelDiagnosticWriteLimit)
	defer cancel()
	if err := persist(writeCtx, job.record, snapshot); err != nil {
		q.metrics.ModelDiagnostic("store_failed")
	}
}

func recoverModelDiagnostic(metrics *observability.Metrics) {
	if recover() != nil {
		metrics.ModelDiagnostic("capture_panicked")
		slog.Error("model_diagnostic_capture_panicked")
	}
}

func (q *modelDiagnosticQueue) close(ctx context.Context) {
	q.mu.Lock()
	if !q.closed {
		q.closed = true
		for _, jobs := range q.shards {
			close(jobs)
		}
	}
	q.mu.Unlock()
	select {
	case <-q.done:
	case <-ctx.Done():
		q.metrics.ModelDiagnostic("shutdown_timeout")
		slog.Warn("model_diagnostic_shutdown_timeout")
	}
	q.stop()
}

type modelDiagnosticCapture struct {
	queue    *modelDiagnosticQueue
	shard    int
	record   modelDiagnostic
	protocol modelDiagnosticProtocol
	last     modelDiagnostic
}

func (a *Application) startModelDiagnostics() {
	if a.ObjectStore != nil {
		a.modelDiagnosticOnce.Do(func() {
			a.modelDiagnostics = newModelDiagnosticQueue(a.Metrics, a.storeModelDiagnostic)
		})
	}
}

func (a *Application) captureModelDiagnostic(c *gin.Context, customer, key string, turn int) *modelDiagnosticCapture {
	if a.modelDiagnostics == nil {
		return nil
	}
	id := uuid.New()
	httpID, err := uuid.Parse(c.Writer.Header().Get("X-Request-ID"))
	if err != nil {
		httpID = id
	}
	contentType, _, _ := mime.ParseMediaType(c.GetHeader("Content-Type"))
	switch contentType {
	case "multipart/form-data", "application/json", "application/octet-stream", "text/plain":
	default:
		contentType = ""
	}
	if turn != 0 {
		contentType = "application/json"
	}
	capture := &modelDiagnosticCapture{
		queue: a.modelDiagnostics,
		shard: int(id[0]) % modelDiagnosticWorkers,
		record: modelDiagnostic{
			ID: id.String(), HTTPRequestID: httpID.String(), CustomerID: customer, KeyID: key,
			Route: c.FullPath(), Method: c.Request.Method, ContentType: contentType,
			Phase: "headers", CreatedAt: time.Now().UTC(), Turn: turn, CFRay: a.modelDiagnosticCFRay(c),
		},
	}
	if turn == 0 {
		c.Set(modelDiagnosticContextKey, capture)
	}
	return capture
}

func (a *Application) modelDiagnosticCFRay(c *gin.Context) string {
	ray := c.GetHeader("CF-Ray")
	if !modelDiagnosticRay.MatchString(ray) {
		return ""
	}
	remote, err := netip.ParseAddr(c.RemoteIP())
	if err != nil {
		return ""
	}
	for _, proxy := range a.Config.TrustedProxies {
		if prefix, err := netip.ParsePrefix(proxy); err == nil && (prefix.Contains(remote) || prefix.Contains(remote.Unmap())) {
			return ray
		}
		if addr, err := netip.ParseAddr(proxy); err == nil && addr.Unmap() == remote.Unmap() {
			return ray
		}
	}
	return ""
}

func (a *Application) finishModelDiagnosticHTTP(c *gin.Context) {
	c.Next()
	capture, _ := c.Get(modelDiagnosticContextKey)
	if d, ok := capture.(*modelDiagnosticCapture); ok {
		status := c.Writer.Status()
		if c.Request.Context().Err() != nil {
			d.phase("disconnected")
			if !c.Writer.Written() {
				status = 0
			}
		}
		d.finish(status)
	}
}

func (d *modelDiagnosticCapture) phase(phase string) {
	if d != nil {
		d.record.Phase = phase
	}
}

func (d *modelDiagnosticCapture) queueRecord(body []byte, sanitized bool) {
	if len(body) == 0 && d.record == d.last {
		return
	}
	if d.queue.enqueue(d.shard, modelDiagnosticJob{record: d.record, protocol: d.protocol, payload: body, sanitized: sanitized}) {
		d.last = d.record
	}
}

func (d *modelDiagnosticCapture) body(raw []byte) {
	if d != nil {
		d.phase("decode")
		d.queueRecord(raw, false)
	}
}

func (d *modelDiagnosticCapture) multipart(form *multipart.Form) {
	if d != nil {
		defer recoverModelDiagnostic(d.queue.metrics)
		d.phase("decode")
		snapshot, err := modelDiagnosticMultipart(form)
		if err != nil {
			d.queue.metrics.ModelDiagnostic("payload_unavailable")
			return
		}
		d.queueRecord(snapshot, true)
	}
}

func (d *modelDiagnosticCapture) admission(ctx context.Context) context.Context {
	if d == nil {
		return ctx
	}
	d.phase("admission")
	return usage.WithModelAdmissionObserver(ctx, d.admitted)
}

func (d *modelDiagnosticCapture) admitted(admission usage.ModelAdmission) {
	if d == nil {
		return
	}
	d.record.UsageRequestID = admission.RequestID
	d.record.BatchID = admission.BatchID
	d.record.KeyID = admission.KeyID
	d.phase("admitted")
	d.queueRecord(nil, false)
}

func (d *modelDiagnosticCapture) finish(status int) {
	if d != nil {
		if d.record.Phase == "admitted" && status != http.StatusAccepted {
			d.phase("execution")
		}
		d.record.Status = status
		d.queueRecord(nil, false)
	}
}
