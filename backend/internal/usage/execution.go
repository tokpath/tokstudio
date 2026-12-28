package usage

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	platformcrypto "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	shortResultRetention    = 5 * time.Minute
	settlementRecoveryGrace = 10 * time.Second
)

// ErrClientDisconnected closes the result stream while the admitted request continues.
var ErrClientDisconnected = errors.New("client disconnected")

var errResultTooLarge = errors.New("temporary result exceeds storage limit")

type AttemptRecord struct {
	SupplierModelID                       string
	ID, RequestID, UpstreamID, ProviderID string
	Definition                            json.RawMessage `gorm:"type:jsonb"`
	State, ProviderRequestID, TaskID      string
	Usage                                 json.RawMessage `gorm:"type:jsonb"`
	ErrorCode                             string
	ProviderStatus                        int
	OutputDelivered                       bool
	StartedAt                             time.Time
	CompletedAt                           *time.Time
	RequestAcceptedAt                     *time.Time `json:"-"`
}

func (AttemptRecord) TableName() string { return "usage_attempts" }

func failureReason(result modelruntime.Result) string {
	return modelruntime.SafeErrorCode(result.ErrorCode)
}

func providerFailureReason(result modelruntime.Result) string {
	if reason := failureReason(result); reason != "" {
		return reason
	}
	return "upstream_error"
}

// One retry decision for both immediate settlement and route selection.
// Even unusable counters can be evidence that a provider accepted a request.
func retryableAttempt(result modelruntime.Result) bool {
	if result.OutputDelivered || result.HasUsageEvidence() || result.TaskID != "" {
		return false
	}
	if result.State == "not_dispatched" {
		return true
	}
	return result.State == "failed" && result.ProviderStatus >= 400 && result.ProviderStatus < 500 &&
		result.ProviderStatus != 408 && result.ProviderStatus != 499
}

type resultRow struct {
	RequestID                             string `gorm:"primaryKey"`
	ContentType, ObjectKey, Digest, State string
	ExpiresAt, CreatedAt                  time.Time
}

func (resultRow) TableName() string { return "usage_results" }

type Execution struct {
	Request Request             `json:"request"`
	Result  modelruntime.Result `json:"-"`
	Replay  bool                `json:"replay"`
}

func (s *Service) Execute(ctx context.Context, key Key, businessKey string, input modelruntime.Request, emit modelruntime.Emit) (Execution, error) {
	ctx, span := otel.Tracer("tokenhub/usage").Start(ctx, "model.execute")
	defer span.End()
	if s.Runtime == nil {
		return Execution{}, ErrNotReady
	}
	req, created, e := s.Admit(ctx, key, businessKey, input)
	if e != nil {
		return Execution{}, e
	}
	span.SetAttributes(attribute.String("tokenhub.request_id", req.ID), attribute.String("tokenhub.model_id", req.ModelID), attribute.String("tokenhub.operation", string(req.Operation)), attribute.Bool("tokenhub.replay", !created))
	if !terminal(req.Status) {
		// A committed admission has its own usage deadline and must finish
		// independently of the connection that submitted it.
		ctx = context.WithoutCancel(ctx)
	}
	return s.executeAdmitted(ctx, req, input, emit, !created)
}

// ReplayResponseTurn looks up an existing WebSocket request before the caller
// needs to expand connection-local history. It never claims a new dispatch.
func (s *Service) ReplayResponseTurn(ctx context.Context, key Key, businessKey string, input modelruntime.Request) (Execution, bool, error) {
	var result Execution
	err := s.DB.WithContext(ctx).Table("usage_requests r").Select("r.*").
		Joins("JOIN usage_keys k ON k.id=r.key_id AND k.status='active' AND k.token_hash=?", key.TokenHash).
		Where("(r.id,r.accepted_at)=(SELECT id,accepted_at FROM usage_request_identities WHERE key_id=? AND source=? AND business_key=?)", key.ID, SourceAPI, businessKey).
		Scopes(KeyHistory(key.BrandID, key.CustomerID, key.ID)).
		Take(&result.Request).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return result, false, nil
	}
	if err != nil {
		return result, false, err
	}
	if result.Request.Fingerprint != s.requestFingerprint(input) {
		return Execution{}, true, ErrConflict
	}
	result.Replay = true
	if !terminal(result.Request.Status) {
		return result, true, ErrInProgress
	}
	result.Result, err = s.readResponseTurn(ctx, result.Request)
	return result, true, err
}

func (s *Service) executeAdmitted(ctx context.Context, req Request, input modelruntime.Request, emit modelruntime.Emit, replay bool) (Execution, error) {
	var e error
	out := Execution{Request: req, Replay: replay}
	if terminal(req.Status) {
		if len(input.WebSocketInput) > 0 {
			out.Result, e = s.readResponseTurn(ctx, req)
		} else {
			out.Result, e = s.ReadResult(ctx, req.CustomerID, req.ID)
		}
		return out, e
	}
	var candidates []catalog.UpstreamModel
	if e = json.Unmarshal(req.Candidates, &candidates); e != nil {
		return out, e
	}
	// Persist dispatch intent before external work. A process loss after this
	// point never causes an automatic second generation of the same request.
	executionCtx, cancel := context.WithDeadline(ctx, req.UsageDeadline)
	defer cancel()
	claim := s.DB.WithContext(executionCtx).Model(&Request{}).Where("id=? AND accepted_at=? AND status='accepted'", req.ID, req.AcceptedAt).
		Updates(map[string]any{"status": "executing", "async_input": ""})
	if claim.Error != nil {
		return out, claim.Error
	}
	if claim.RowsAffected == 0 {
		return out, ErrInProgress
	}
	req.Status = "executing"
	out.Request = req
	input.ID = req.ID
	input.PublicModel = req.CallName()
	var acceptedQuote catalog.ModelQuote
	if e = json.Unmarshal(req.PriceSnapshot, &acceptedQuote); e != nil {
		return out, e
	}
	var last modelruntime.Result
	var lastErr error
	requiresSettlement := false
	for _, upstream := range candidates {
		prepared, e := catalog.PrepareRouteRequest(input, req.Operation, upstream.Direct)
		if e != nil {
			continue
		}
		selected, e := catalog.SelectRoute(upstream, prepared)
		if e != nil {
			continue
		}
		billingParams := modelruntime.BillingParameters(selected.Request.Params)
		if executionCtx.Err() != nil {
			break
		}
		attempt := modelruntime.Attempt{
			ID: uuid.NewString(), RequestID: req.ID, UpstreamID: upstream.ID, Provider: upstream.Provider,
			UpstreamModel: upstream.Model, PublicModel: req.CallName(), CredentialID: upstream.CredentialID,
			ClientWire: input.WireProtocol(), BaseURL: upstream.Endpoints[req.Operation], Deadline: req.UsageDeadline, Capability: selected.Capability,
			ProviderBaseURL: upstream.ProviderBaseURL, Direct: upstream.Direct,
			BillingParams: billingParams,
		}
		row := AttemptRecord{SupplierModelID: upstream.SupplierModelID, ID: attempt.ID, RequestID: req.ID, UpstreamID: upstream.ID,
			ProviderID: upstream.ProviderID, State: "dispatching", StartedAt: s.wallNow(), RequestAcceptedAt: &req.AcceptedAt}
		e = s.DB.WithContext(executionCtx).Transaction(func(t *gorm.DB) error {
			cat := s.Catalog.WithDB(t)
			if err := cat.ClaimRoute(executionCtx, upstream.ID, attempt.ID, req.ID, req.UsageDeadline); err != nil {
				return err
			}
			definition, err := json.Marshal(attempt)
			if err != nil {
				return err
			}
			row.Definition = definition
			return t.Create(&row).Error
		})
		if errors.Is(e, catalog.ErrRouteUnavailable) {
			continue
		}
		if e != nil {
			return out, e
		}
		result, finalized, runtimeErr, recordErr := s.executeAttempt(executionCtx, req, acceptedQuote, attempt, selected.Request, emit, upstream.ProviderID)
		if recordErr != nil {
			return out, recordErr
		}
		if finalized != nil {
			out.Request, out.Result = *finalized, result
			return out, runtimeErr
		}
		last, lastErr = result, runtimeErr
		if retryableAttempt(result) {
			continue
		}
		requiresSettlement = true
		break
	}
	finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer finishCancel()
	if !requiresSettlement {
		if last.State == "" {
			out.Request, e = s.failUndispatched(finishCtx, req.ID)
		} else {
			out.Result = last
			out.Request, e = s.failUndispatched(finishCtx, req.ID, failureReason(last))
		}
		if e != nil {
			return out, e
		}
		if lastErr != nil {
			return out, lastErr
		}
		if last.State == "not_dispatched" {
			// An adapter may return a definitive outcome without a transport error.
			// The failed request is final and should not fail the worker job.
			return out, nil
		}
		return out, catalog.ErrRouteUnavailable
	}
	settlesUsage := last.Usage.Reliable && last.State != "submitted"
	retainsResponseTurn := len(input.WebSocketInput) > 0 && settlesUsage && !last.ProviderError && lastErr == nil
	if retainsResponseTurn {
		out.Request, e = s.finishResponseTurn(finishCtx, req, last)
	} else if settlesUsage {
		out.Request, e = s.Settle(finishCtx, nil, req.ID, last.Usage)
	} else {
		if last.State == "submitted" && last.TaskID != "" {
			e = s.DB.WithContext(finishCtx).Model(&Request{}).Where("id=? AND accepted_at=? AND status='executing'", req.ID, req.AcceptedAt).Update("status", "submitted").Error
			if e == nil {
				out.Request, e = s.GetRequest(finishCtx, req.CustomerID, req.ID)
			}
		} else {
			out.Request, e = s.finishUnmetered(finishCtx, req, last)
		}
	}
	if errors.Is(e, modelruntime.ErrUsageUnknown) || errors.Is(e, catalog.ErrPriceUnavailable) || errors.Is(e, modelruntime.ErrBoundExceeded) {
		out.Request, e = s.finishUnmetered(finishCtx, req, last)
	}
	out.Result = last
	if e != nil {
		out.Request = req
		if fresh, readErr := s.GetRequest(finishCtx, req.CustomerID, req.ID); readErr == nil {
			out.Request = fresh
		}
		return out, e
	}
	if req.AsyncImage && out.Request.Status == "free" && out.Request.Reason == resultUnavailableReason {
		return out, nil
	}
	if out.Request.Status == "completed" && !retainsResponseTurn && !retainsImage(req) && (len(last.Output) > 0 || len(last.Binary) > 0) {
		if e = s.StoreResult(finishCtx, out.Request, last); e != nil && req.Operation == modelruntime.Video {
			return out, e
		}
	}
	// Verified usage from a provider interruption can still settle. Preserve
	// the runtime error so the transport can report it to a connected client.
	return out, lastErr
}

func retainsImage(req Request) bool {
	return req.Operation.IsImage() && (req.AsyncImage || req.Streaming)
}

// An adapter may panic while decoding an unexpected successful response.
// Convert only the adapter boundary to a terminal failure. Never expose a
// panic value (it may contain credentials), or dispatch the same call twice.
func (s *Service) invoke(ctx context.Context, attempt modelruntime.Attempt, input modelruntime.Request, emit modelruntime.Emit) (result modelruntime.Result, err error) {
	defer func() {
		if recover() != nil {
			slog.ErrorContext(ctx, "model_adapter_aborted", "request_id", attempt.RequestID, "attempt_id", attempt.ID)
			result = modelruntime.Result{State: "outcome_unknown", ErrorCode: "model_execution_failed"}
			err = &modelruntime.UpstreamFailure{Status: 502}
		}
	}()
	return s.Runtime.Execute(ctx, attempt, input, emit)
}

func (s *Service) executeAttempt(ctx context.Context, req Request, quote catalog.ModelQuote, attempt modelruntime.Attempt, input modelruntime.Request, emit modelruntime.Emit, providerID string) (modelruntime.Result, *Request, error, error) {
	observed, delivered, detached, streamedOutput := false, false, false, false
	var textBytes int64
	var clock attemptClock
	recoverStream := input.Stream && len(input.WebSocketInput) == 0
	wrapped := func(c context.Context, event modelruntime.Event) error {
		if emit == nil {
			return modelruntime.ErrInvalidRequest
		}
		// Timestamp arrival before the downstream write. Reuse the delta scan
		// below so role/usage frames and final message copies do not count.
		arrived := time.Now()
		event.RequestID = attempt.RequestID
		if !detached {
			if e := emit(c, event); e != nil {
				if !errors.Is(e, ErrClientDisconnected) {
					return e
				}
				detached = true
			}
		}
		if len(event.Data) == 0 {
			return nil
		}
		observed = true
		if input.Operation == modelruntime.Chat || input.Operation == modelruntime.Responses {
			size := modelruntime.TextBytes(event.Data, true)
			textBytes += size
			if input.Stream && size > 0 {
				clock.observe(arrived)
			}
		}
		if recoverStream && !detached && !streamedOutput {
			streamedOutput = event.HasDeliverableOutput()
		}
		if !detached && !delivered {
			delivered = true
			if input.Operation.IsImage() {
				stamp, cancel := context.WithTimeout(context.WithoutCancel(c), 5*time.Second)
				defer cancel()
				// A later attempt record can stamp delivery if this write fails.
				_ = s.DB.WithContext(stamp).Model(&Request{}).Where("id=? AND accepted_at=? AND delivered_at IS NULL", req.ID, req.AcceptedAt).Update("delivered_at", s.wallNow()).Error
			}
		}
		return nil
	}
	attemptCtx, span := otel.Tracer("tokenhub/usage").Start(ctx, "model.upstream_attempt")
	span.SetAttributes(attribute.String("tokenhub.attempt_id", attempt.ID), attribute.String("tokenhub.upstream_id", attempt.UpstreamID), attribute.String("tokenhub.provider_id", providerID))
	clock.start = time.Now()
	result, err := s.invoke(attemptCtx, attempt, input, wrapped)
	if result.State == "completed" {
		clock.elapsed = time.Since(clock.start)
	}
	modelruntime.CheckReportedUsage(input, &result, textBytes)
	if err == nil || errors.Is(err, modelruntime.ErrUsageUnknown) {
		result.Usage = modelruntime.RepairPartialUsage(attempt.Capability, input, result, textBytes)
	}
	result.Usage.Reliable = result.Usage.Reliable && quote.HasVerifiedInputContext(result.Usage)
	if result.State == "completed" && !result.Usage.Reliable && (err == nil || errors.Is(err, modelruntime.ErrUsageUnknown)) {
		result.Usage = modelruntime.FallbackUsage(attempt.Capability, input, result, textBytes)
		modelruntime.CheckReportedUsage(input, &result, textBytes)
		if len(result.Output) > 0 || len(result.Binary) > 0 || streamedOutput {
			err = nil
		}
		if !result.Usage.Reliable {
			result.ErrorCode = "usage_unavailable"
		}
	}
	result.ErrorCode = modelruntime.SafeErrorCode(result.ErrorCode)
	result.ProviderStatus = modelruntime.SafeProviderStatus(result.ProviderStatus)
	if result.ErrorCode == "" && err != nil {
		result.ErrorCode = modelruntime.Diagnostic(err)
	}
	span.SetAttributes(attribute.String("tokenhub.outcome", result.State), attribute.Bool("tokenhub.usage_reliable", result.Usage.Reliable))
	span.End()
	// Provider output informs settlement even after the response connection
	// closes. Only data passed to the client records a streamed delivery time.
	result.OutputDelivered = result.OutputDelivered || observed ||
		err == nil && (result.State == "completed" || result.State == "submitted" && result.TaskID != "")
	// Record the upstream result even if the downstream disconnected. A successful
	// WebSocket turn is special: it must have a replayable response before debit.
	settlementEvidence := result.Usage.Reliable && result.State != "submitted" &&
		(len(input.WebSocketInput) == 0 || result.ProviderError || err != nil)
	if settlementEvidence {
		_, quantityErr := quantities(result.Usage)
		settlementEvidence = quantityErr == nil
	}
	// Record the attempt before publishing a recoverable result.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	end := attemptOutcome{delivered: delivered || !input.Stream && result.OutputDelivered, settlementEvidence: settlementEvidence, timing: clock}
	canRetry := retryableAttempt(result)
	if result.ProviderError && !result.Usage.Reliable && !canRetry && result.State != "submitted" {
		end.releaseReason = providerFailureReason(result)
	}
	finalized, recordErr := s.recordAttempt(recordCtx, attempt.RequestID, attempt.ID, result, end)
	cancel()
	if recordErr != nil {
		return result, nil, err, recordErr
	}
	if finalized != nil {
		return result, finalized, err, nil
	}
	if retainsImage(req) && (result.State == "completed" || result.OutputDelivered) && len(result.Output) > 0 {
		ready := s.wallNow()
		req.Status, req.CompletedAt = "completed", &ready
		if storeErr := s.storeImageResult(ctx, req, result); storeErr != nil && err == nil {
			err = storeErr
			result.ErrorCode = "model_execution_failed"
		}
	}
	return result, nil, err, nil
}

type attemptOutcome struct {
	timing             attemptClock
	delivered          bool
	settlementEvidence bool
	pollFailed         bool
	releaseReason      string
}

// RecordAttempt records supplier outcomes without requiring a cost sheet.
func (s *Service) RecordAttempt(ctx context.Context, requestID, attemptID string, result modelruntime.Result) error {
	_, err := s.recordAttempt(ctx, requestID, attemptID, result, attemptOutcome{delivered: result.OutputDelivered})
	return err
}

func (s *Service) recordAttempt(ctx context.Context, requestID, attemptID string, result modelruntime.Result, outcome attemptOutcome) (*Request, error) {
	var finalized *Request
	err := s.within(ctx, nil, func(t *gorm.DB) error {
		requestQuery := t
		if outcome.releaseReason == "" {
			// Keep request and attempt locks in the same order as finalization.
			requestQuery = requestQuery.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		var request Request
		if e := requestQuery.First(&request, requestByID, requestID).Error; e != nil {
			return e
		}
		if outcome.releaseReason != "" && !terminal(request.Status) {
			locked, err := s.lockSettlementRequest(ctx, t, request)
			if err != nil {
				return err
			}
			request = locked
		}
		if outcome.releaseReason != "" && terminal(request.Status) {
			finalized = &request
		}
		var row AttemptRecord
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id=? AND request_id=? AND request_accepted_at=?", attemptID, requestID, request.AcceptedAt).Error; e != nil {
			return e
		}
		// A follow-up query that never left the worker is not evidence that the
		// original task was never dispatched.
		if result.State == "not_dispatched" && row.State != "dispatching" {
			return nil
		}
		var err error
		// A failed status lookup cannot change the original task's outcome.
		if outcome.pollFailed || request.SettlementAttemptID != nil || row.State == "completed" && !result.Usage.Reliable {
			return nil
		}
		if result.TaskID == "" {
			result.TaskID = row.TaskID
		}
		if result.ProviderRequestID == "" {
			result.ProviderRequestID = row.ProviderRequestID
		}
		now := s.wallNow()
		if outcome.settlementEvidence {
			now, err = s.businessTime(t)
			if err != nil {
				return err
			}
		}
		updates := map[string]any{"state": result.State, "provider_request_id": result.ProviderRequestID, "task_id": result.TaskID, "error_code": modelruntime.SafeErrorCode(result.ErrorCode), "provider_status": modelruntime.SafeProviderStatus(result.ProviderStatus), "output_delivered": row.OutputDelivered || result.OutputDelivered, "completed_at": now}
		if result.InputFacts != nil {
			var definition modelruntime.Attempt
			if e := json.Unmarshal(row.Definition, &definition); e != nil {
				return e
			}
			definition.InputFacts = result.InputFacts
			encoded, _ := json.Marshal(definition)
			updates["definition"] = encoded
		}
		if result.Usage.Reliable || len(result.Usage.Measurements) > 0 {
			raw, _ := json.Marshal(outcome.timing.observation(result.Usage))
			updates["usage"] = raw
		} else if outcome.timing.elapsed > 0 {
			// Preserve only timings when the usage could not be verified.
			raw, _ := json.Marshal(outcome.timing.observation(modelruntime.Usage{}))
			updates["usage"] = raw
		}
		if e := t.Model(&AttemptRecord{}).Where("id=? AND request_accepted_at=?", row.ID, request.AcceptedAt).Updates(updates).Error; e != nil {
			return e
		}
		if outcome.settlementEvidence && now.Before(request.UsageDeadline) {
			// The same row lock fences timeout release. A terminal request never
			// gains a new settlement attempt, even when usage arrives later.
			evidence := map[string]any{"settlement_attempt_id": attemptID, "settlement_recover_at": now.Add(settlementRecoveryGrace)}
			if result.State != "completed" || result.ProviderError {
				evidence["reason"] = providerFailureReason(result)
			}
			if request.Status == "submitted" {
				evidence["status"] = "awaiting_usage"
			}
			if e := t.Model(&Request{}).Where("id=? AND accepted_at=? AND status IN ('executing','submitted','awaiting_usage') AND settlement_attempt_id IS NULL", requestID, request.AcceptedAt).
				Updates(evidence).Error; e != nil {
				return e
			}
		}
		if outcome.delivered && request.DeliveredAt == nil && !terminal(request.Status) {
			if e := t.Model(&Request{}).Where("id=? AND accepted_at=? AND delivered_at IS NULL", requestID, request.AcceptedAt).Update("delivered_at", now).Error; e != nil {
				return e
			}
			request.DeliveredAt = &now
		}
		if outcome.releaseReason != "" && finalized == nil && request.SettlementAttemptID == nil {
			var observedUsage bool
			e := t.Raw("SELECT EXISTS (SELECT 1 FROM usage_attempts WHERE request_id=? AND request_accepted_at=? AND usage->>'reliable'='true')", requestID, request.AcceptedAt).Scan(&observedUsage).Error
			if e != nil {
				return e
			}
			if !observedUsage {
				if e = s.release(t, ctx, &request, outcome.releaseReason, "failed"); e != nil {
					return e
				}
				finalized = &request
			}
		}
		return s.Catalog.WithDB(t).ObserveRoute(ctx, attemptID, result)
	})
	return finalized, err
}

func (s *Service) StoreResult(ctx context.Context, r Request, result modelruntime.Result) error {
	if r.Status != "completed" || r.CompletedAt == nil {
		return ErrInProgress
	}
	ttl := shortResultRetention
	if r.Operation == modelruntime.Video || r.AsyncImage || r.Operation.IsImage() && r.Streaming {
		ttl = s.ResultRetention
	}
	return s.storeTemporaryResult(ctx, r, result, r.CompletedAt.Add(ttl))
}

type storedModelResult struct {
	Output      json.RawMessage `json:"output,omitempty"`
	Binary      string          `json:"binary,omitempty"`
	ContentType string          `json:"content_type"`
	TaskID      string          `json:"task_id,omitempty"`
}

func (s *Service) storeTemporaryResult(ctx context.Context, r Request, result modelruntime.Result, expiresAt time.Time) error {
	if s.ResultStore == nil {
		return ErrNotReady
	}
	if len(result.Output)+len(result.Binary) > 32<<20 {
		return errResultTooLarge
	}
	data := storedModelResult{Output: result.Output, Binary: base64.StdEncoding.EncodeToString(result.Binary), ContentType: result.ContentType, TaskID: result.TaskID}
	b, e := json.Marshal(data)
	if e != nil {
		return e
	}
	sealed, e := platformcrypto.Seal(s.EncryptionKey, string(b))
	if e != nil {
		return e
	}
	now := s.wallNow()
	if !expiresAt.After(now) {
		return ErrResultUnavailable
	}
	digest := sha256.Sum256(b)
	hash := hex.EncodeToString(digest[:])
	row := resultRow{RequestID: r.ID, ContentType: result.ContentType, ObjectKey: "temporary-results/" + r.BrandID + "/" + r.CustomerID + "/" + r.ID + "/" + hash, Digest: hash, State: "pending", ExpiresAt: expiresAt, CreatedAt: now}
	// Record upload intent before S3 I/O. Retries never extend the original TTL
	// and never overwrite an earlier, different result under the same request.
	if e = s.DB.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row).Error; e != nil {
		return e
	}
	var stored resultRow
	if e = s.DB.WithContext(ctx).First(&stored, "request_id=?", r.ID).Error; e != nil {
		return e
	}
	if stored.Digest != hash {
		return ErrConflict
	}
	if !stored.ExpiresAt.After(now) {
		return ErrResultUnavailable
	}
	if stored.State == "ready" {
		return nil
	}
	if e = s.ResultStore.Put(ctx, stored.ObjectKey, []byte(sealed), "application/octet-stream", stored.ExpiresAt); e != nil {
		return e
	}
	updated := s.DB.WithContext(ctx).Model(&resultRow{}).Where("request_id=? AND digest=? AND expires_at>?", r.ID, hash, s.wallNow()).Update("state", "ready")
	if updated.Error != nil {
		return updated.Error
	}
	if updated.RowsAffected != 1 {
		if e = s.ResultStore.Delete(ctx, stored.ObjectKey); e != nil {
			return e
		}
		return ErrResultUnavailable
	}
	return nil
}
func (s *Service) ReadResult(ctx context.Context, customer, id string) (modelruntime.Result, error) {
	request, e := s.GetRequest(ctx, customer, id)
	if e != nil {
		return modelruntime.Result{}, e
	}
	return s.readRequestResult(ctx, request)
}

func (s *Service) readRequestResult(ctx context.Context, request Request) (modelruntime.Result, error) {
	if request.Status != "completed" || isResponseTurn(request) && !s.withinResponseReplayPeriod(request) {
		return modelruntime.Result{}, ErrResultUnavailable
	}
	result, err := s.readObjectResult(ctx, request.ID)
	if err == nil || !s.canReadResponseReplay(request) {
		return result, err
	}
	if cached, ok := s.readCachedResponseTurn(ctx, request.ID); ok {
		return cached, nil
	}
	return result, err
}

func (s *Service) readObjectResult(ctx context.Context, id string) (modelruntime.Result, error) {
	var row resultRow
	if e := s.DB.WithContext(ctx).First(&row, "request_id=? AND state='ready' AND expires_at>?", id, s.wallNow()).Error; e != nil {
		if errors.Is(e, gorm.ErrRecordNotFound) {
			return modelruntime.Result{}, ErrResultUnavailable
		}
		return modelruntime.Result{}, e
	}
	if s.ResultStore == nil {
		return modelruntime.Result{}, ErrNotReady
	}
	ciphertext, e := s.ResultStore.Get(ctx, row.ObjectKey)
	if e != nil {
		return modelruntime.Result{}, e
	}
	raw, e := platformcrypto.Open(s.EncryptionKey, string(ciphertext))
	if e != nil {
		return modelruntime.Result{}, e
	}
	var data storedModelResult
	if e = json.Unmarshal([]byte(raw), &data); e != nil {
		return modelruntime.Result{}, e
	}
	binary, e := base64.StdEncoding.DecodeString(data.Binary)
	if e != nil {
		return modelruntime.Result{}, e
	}
	return modelruntime.Result{State: "completed", Output: data.Output, Binary: binary, ContentType: data.ContentType, TaskID: data.TaskID}, nil
}
func (s *Service) GetRequest(ctx context.Context, customer, id string) (Request, error) {
	var row Request
	e := s.DB.WithContext(ctx).Omit("async_input").First(&row, requestByID+" AND customer_id=?", id, customer).Error
	return row, e
}
func (s *Service) ListRequests(ctx context.Context, customer string, limit int, before *time.Time) ([]Request, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	q := s.DB.WithContext(ctx).Omit("async_input").Where("customer_id=?", customer)
	if before != nil {
		q = q.Where("accepted_at<?", *before)
	}
	var rows []Request
	e := q.Order("accepted_at DESC,id DESC").Limit(limit).Find(&rows).Error
	return rows, e
}
func (s *Service) DeleteExpiredResults(ctx context.Context) (int64, error) {
	return s.purgeExpiredResults(ctx, s.wallNow(), 100)
}
func (s *Service) purgeExpiredResults(ctx context.Context, at time.Time, limit int) (int64, error) {
	var count int64
	var after resultRow
	var cleanupErr error
	// Delete object first; an S3 outage keeps the durable reference for retry.
	// Each transaction handles one item so a slow object does not lock a batch.
	for range limit {
		found, removed := false, false
		e := s.DB.WithContext(ctx).Transaction(func(t *gorm.DB) error {
			query := t.Where("expires_at<=?", at)
			if after.RequestID != "" {
				query = query.Where("(expires_at,request_id)>(?,?)", after.ExpiresAt, after.RequestID)
			}
			var row resultRow
			e := query.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Order("expires_at,request_id").First(&row).Error
			if errors.Is(e, gorm.ErrRecordNotFound) {
				return nil
			}
			if e != nil {
				return e
			}
			if s.ResultStore == nil {
				return ErrNotReady
			}
			found = true
			after = row
			if e = s.ResultStore.Delete(ctx, row.ObjectKey); e != nil {
				cleanupErr = errors.Join(cleanupErr, e)
				return nil
			}
			if e = t.Delete(&row).Error; e != nil {
				return e
			}
			removed = true
			return nil
		})
		if e != nil {
			return count, errors.Join(cleanupErr, e)
		}
		if !found {
			break
		}
		if removed {
			count++
		}
	}
	return count, cleanupErr
}
