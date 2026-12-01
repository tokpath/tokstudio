package usage

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	platformcrypto "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const shortResultRetention = 5 * time.Minute

type AttemptRecord struct {
	SupplierModelID                       string
	CostObservation                       json.RawMessage `gorm:"type:jsonb"`
	ReferenceCostCurrency                 string
	ReferenceCostAmount                   *string
	ReportedCostCurrency                  string
	ReportedCostAmount                    *string
	ID, RequestID, UpstreamID, ProviderID string
	Definition                            json.RawMessage `gorm:"type:jsonb"`
	State, ProviderRequestID, TaskID      string
	Usage                                 json.RawMessage `gorm:"type:jsonb"`
	CostStatus, ErrorCode                 string
	ProviderStatus                        int
	CostRecordedAt                        *time.Time
	OutputDelivered                       bool
	StartedAt                             time.Time
	CompletedAt                           *time.Time
	RequestAcceptedAt                     *time.Time `json:"-"`
}

func (AttemptRecord) TableName() string { return "usage_attempts" }

func failureReason(result modelruntime.Result) string {
	return modelruntime.SafeErrorCode(result.ErrorCode)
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
	return s.executeAdmitted(ctx, req, input, emit, !created)
}

// ReplayResponseTurn looks up an existing WebSocket request before the caller
// needs to expand connection-local history. It never claims a new dispatch.
func (s *Service) ReplayResponseTurn(ctx context.Context, key Key, businessKey string, input modelruntime.Request) (Execution, bool, error) {
	var result Execution
	err := s.DB.WithContext(ctx).Table("usage_requests r").Select("r.*").
		Joins("JOIN usage_keys k ON k.id=r.key_id AND k.status='active' AND k.token_hash=?", key.TokenHash).
		Where("(r.id,r.accepted_at)=(SELECT id,accepted_at FROM usage_request_identities WHERE key_id=? AND source=? AND business_key=?) AND r.customer_id=? AND r.brand_id=?", key.ID, SourceAPI, businessKey, key.CustomerID, key.BrandID).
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
	if req.Operation == modelruntime.Responses && input.Operation != modelruntime.Responses {
		input, e = modelruntime.ResponsesFromClient(input)
		if e != nil {
			return out, e
		}
	}
	// Persist dispatch intent before external work. A process loss after this
	// point never causes an automatic second generation of the same request.
	claim := s.DB.WithContext(ctx).Model(&Request{}).Where("id=? AND accepted_at=? AND status='accepted' AND cancel_requested=false", req.ID, req.AcceptedAt).
		Updates(map[string]any{"status": "executing", "async_input": ""})
	if claim.Error != nil {
		return out, claim.Error
	}
	if claim.RowsAffected == 0 {
		return out, ErrInProgress
	}
	input.ID = req.ID
	if input.Operation.IsImage() && input.Stream {
		// A client leaving the response stream does not abandon the accepted
		// generation. The request deadline and explicit cancellation still apply.
		ctx = context.WithoutCancel(ctx)
	}
	var candidates []catalog.UpstreamModel
	if e = json.Unmarshal(req.Candidates, &candidates); e != nil {
		return out, e
	}
	executionCtx, cancel := context.WithDeadline(ctx, req.UsageDeadline)
	defer cancel()
	// Cancellation is persisted so a different API instance can cancel the
	// active request. The monitor reads only status, never model content.
	monitorDone := make(chan struct{})
	defer close(monitorDone)
	go func(requestID string, acceptedAt time.Time) {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-monitorDone:
				return
			case <-executionCtx.Done():
				return
			case <-ticker.C:
				var state struct {
					CancelRequested bool
					Status          string
				}
				if s.DB.WithContext(executionCtx).Model(&Request{}).Select("cancel_requested,status").Where("id=? AND accepted_at=?", requestID, acceptedAt).Take(&state).Error == nil && (state.CancelRequested || terminal(state.Status)) {
					cancel()
					return
				}
			}
		}
	}(req.ID, req.AcceptedAt)
	var acceptedQuote catalog.ModelQuote
	if e = json.Unmarshal(req.PriceSnapshot, &acceptedQuote); e != nil {
		return out, e
	}
	costs := make(map[string]json.RawMessage, len(acceptedQuote.Supplier))
	for _, price := range acceptedQuote.Supplier {
		costs[price.UpstreamID] = price.Snapshot
	}
	var last modelruntime.Result
	var lastErr, reservationErr error
	requiresSettlement := false
	excluded := map[string][]string{}
routes:
	for _, upstream := range candidates {
		selected, e := catalog.SelectRoute(upstream, input)
		if e != nil {
			continue
		}
		billingParams := modelruntime.BillingParameters(selected.Request.Params)
		for executionCtx.Err() == nil {
			attempt := modelruntime.Attempt{
				ID: uuid.NewString(), RequestID: req.ID, UpstreamID: upstream.ID, Provider: upstream.Provider,
				UpstreamModel: upstream.Model, PublicModel: req.ModelID, CredentialID: upstream.CredentialID,
				BaseURL: upstream.Endpoints[input.Operation], Deadline: req.UsageDeadline, Capability: selected.Capability,
				BillingParams: billingParams, CostSnapshot: costs[upstream.ID],
				SubscriptionKind: upstream.SubscriptionKind, SubscriptionOutputLimit: upstream.SubscriptionOutputLimit,
			}
			row := AttemptRecord{SupplierModelID: upstream.SupplierModelID, ID: attempt.ID, RequestID: req.ID, UpstreamID: upstream.ID,
				ProviderID: upstream.ProviderID, State: "dispatching", CostStatus: "pending", StartedAt: s.wallNow(), RequestAcceptedAt: &req.AcceptedAt}
			if attempt.SubscriptionKind != "" {
				row.CostStatus = "subscription"
				row.CostObservation = json.RawMessage(`{"source":"subscription"}`)
			}
			updated := req
			e = s.DB.WithContext(executionCtx).Transaction(func(t *gorm.DB) error {
				if err := s.reserveSubscriptionRoute(executionCtx, t, &updated, acceptedQuote, selected); err != nil {
					return err
				}
				cat := s.Catalog.WithDB(t)
				if err := cat.ClaimRoute(executionCtx, upstream.ID, attempt.ID, req.ID, req.UsageDeadline); err != nil {
					return err
				}
				if err := cat.ClaimSubscriptionAccount(executionCtx, &attempt, excluded[upstream.CredentialID]); err != nil {
					return err
				}
				definition, err := json.Marshal(attempt)
				if err != nil {
					return err
				}
				row.Definition = definition
				return t.Create(&row).Error
			})
			if errors.Is(e, catalog.ErrRouteUnavailable) || errors.Is(e, catalog.ErrSubscriptionUnavailable) {
				break
			}
			if errors.Is(e, ErrBudget) || errors.Is(e, ledger.ErrInsufficient) {
				reservationErr = e
				break
			}
			if e != nil {
				return out, e
			}
			req = updated
			result, runtimeErr, recordErr := s.executeAttempt(executionCtx, req, attempt, selected.Request, emit, upstream.ProviderID)
			if recordErr != nil {
				return out, recordErr
			}
			if attempt.SubscriptionKind != "" && result.State == "failed" && result.ProviderStatus == 403 && !result.OutputDelivered && !result.Usage.Reliable {
				if !requiresSettlement {
					last, lastErr = result, runtimeErr
				}
				break routes
			}
			rejected := attempt.SubscriptionAccountID != "" && modelruntime.SubscriptionRejection(result)
			if rejected {
				excluded[upstream.CredentialID] = append(excluded[upstream.CredentialID], attempt.SubscriptionAccountID)
				if !requiresSettlement {
					last, lastErr = result, runtimeErr
				}
				continue
			}
			if result.State == "not_dispatched" && !result.OutputDelivered && !result.Usage.Reliable {
				if !requiresSettlement {
					last, lastErr = result, runtimeErr
				}
				break
			}
			last, lastErr = result, runtimeErr
			requiresSettlement = true
			if last.State == "submitted" || last.State == "outcome_unknown" || last.OutputDelivered || attempt.SubscriptionKind != "" && last.Usage.Reliable || lastErr == nil {
				break routes
			}
			// A failed, undelivered attempt can move to the next verified route.
			break
		}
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
		if reservationErr != nil {
			return out, reservationErr
		}
		if last.State == "not_dispatched" {
			// An adapter may return a definitive outcome without a transport error.
			// The failed request is final and should not fail the worker job.
			return out, nil
		}
		return out, catalog.ErrRouteUnavailable
	}
	settlesUsage := last.Usage.Reliable && (last.State == "completed" || last.OutputDelivered)
	retainsResponseTurn := len(input.WebSocketInput) > 0 && settlesUsage
	if retainsResponseTurn {
		out.Request, e = s.finishResponseTurn(finishCtx, req, last)
	} else if settlesUsage {
		out.Request, e = s.Settle(finishCtx, nil, req.ID, last.Usage)
	} else {
		state := "awaiting_usage"
		if last.State == "submitted" {
			state = "submitted"
		}
		reason := failureReason(last)
		if reason == "" {
			reason = "upstream_outcome_pending"
		}
		e = s.DB.WithContext(finishCtx).Model(&Request{}).Where("id=? AND accepted_at=? AND status='executing'", req.ID, req.AcceptedAt).Updates(map[string]any{"status": state, "reason": reason}).Error
		if e == nil {
			out.Request, e = s.GetRequest(finishCtx, req.CustomerID, req.ID)
		}
	}
	out.Result = last
	if e != nil {
		return out, e
	}
	if out.Request.Status == "completed" && !retainsResponseTurn && !retainsImage(req) && (len(last.Output) > 0 || len(last.Binary) > 0) {
		if e = s.StoreResult(finishCtx, out.Request, last); e != nil && req.Operation == modelruntime.Video {
			return out, e
		}
	}
	// Reliable usage can be charged on an interrupted stream. The HTTP handler
	// still receives its original runtime error and never sends a replacement.
	return out, lastErr
}

func retainsImage(req Request) bool {
	return req.Operation.IsImage() && (req.AsyncImage || req.Streaming)
}

func (s *Service) executeAttempt(ctx context.Context, req Request, attempt modelruntime.Attempt, input modelruntime.Request, emit modelruntime.Emit, providerID string) (modelruntime.Result, error, error) {
	delivered := false
	detached := false
	wrapped := func(c context.Context, event modelruntime.Event) error {
		if emit == nil {
			return modelruntime.ErrInvalidRequest
		}
		event.RequestID = attempt.RequestID
		if detached {
			return nil
		}
		if e := emit(c, event); e != nil {
			if !input.Operation.IsImage() {
				return e
			}
			detached = true
			return nil
		}
		if !delivered && len(event.Data) > 0 {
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
	result, err := s.Runtime.Execute(attemptCtx, attempt, input, wrapped)
	result.ErrorCode = modelruntime.SafeErrorCode(result.ErrorCode)
	result.ProviderStatus = modelruntime.SafeProviderStatus(result.ProviderStatus)
	if result.ErrorCode == "" && err != nil {
		result.ErrorCode = modelruntime.Diagnostic(err)
	}
	span.SetAttributes(attribute.String("tokenhub.outcome", result.State), attribute.Bool("tokenhub.usage_reliable", result.Usage.Reliable))
	span.End()
	result.OutputDelivered = result.OutputDelivered || delivered ||
		err == nil && (result.State == "completed" || result.State == "submitted" && result.TaskID != "")
	if input.Operation.IsImage() && input.Stream && detached && !delivered {
		result.OutputDelivered = false
	}
	if retainsImage(req) && result.Usage.Reliable && (result.State == "completed" || result.OutputDelivered) && len(result.Output) > 0 {
		storeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		ready := s.wallNow()
		req.Status, req.CompletedAt = "completed", &ready
		if storeErr := s.StoreResult(storeCtx, req, result); storeErr != nil && err == nil {
			err = storeErr
		}
		cancel()
	}
	// Keep attempt recording independent of caller cancellation.
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return result, err, s.RecordAttempt(recordCtx, attempt.RequestID, attempt.ID, result)
}

// RecordAttempt books every reliably observed vendor cost independently of
// customer success. Unknown costs remain pending instead of appearing as zero.
func (s *Service) RecordAttempt(ctx context.Context, requestID, attemptID string, result modelruntime.Result) error {
	return s.within(ctx, nil, func(t *gorm.DB) error {
		var request Request
		if e := t.First(&request, requestByID, requestID).Error; e != nil {
			return e
		}
		var row AttemptRecord
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id=? AND request_id=? AND request_accepted_at=?", attemptID, requestID, request.AcceptedAt).Error; e != nil {
			return e
		}
		if row.State == "completed" && !result.Usage.Reliable {
			return nil
		}
		if result.TaskID == "" {
			result.TaskID = row.TaskID
		}
		if result.ProviderRequestID == "" {
			result.ProviderRequestID = row.ProviderRequestID
		}
		now := s.wallNow()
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
		if result.Usage.Reliable {
			raw, _ := json.Marshal(result.Usage)
			updates["usage"] = raw
		}
		if result.State == "not_dispatched" {
			result.Cost = &modelruntime.CostObservation{Source: "not_dispatched"}
		}
		// Observations are source facts, never automatic financial postings. A
		// reference and a reported amount may coexist without being added together.
		if row.CostStatus == "pending" && result.Cost != nil {
			raw, _ := json.Marshal(result.Cost)
			updates["cost_observation"] = raw
			known := result.State == "not_dispatched"
			for _, item := range []struct {
				Prefix string
				Money  *modelruntime.Money
			}{
				{"reference_cost", result.Cost.ReferenceCost}, {"reported_cost", result.Cost.ReportedCost},
			} {
				if item.Money == nil {
					continue
				}
				if !validObservedMoney(*item.Money) {
					return ErrConflict
				}
				updates[item.Prefix+"_currency"] = item.Money.Currency
				updates[item.Prefix+"_amount"] = item.Money.Amount
				known = true
			}
			if known {
				updates["cost_status"] = "confirmed"
				if row.CostRecordedAt == nil {
					at, err := s.businessTime(t)
					if err != nil {
						return err
					}
					updates["cost_recorded_at"] = at
				}
			}
		}
		if e := t.Model(&AttemptRecord{}).Where("id=? AND request_accepted_at=?", row.ID, request.AcceptedAt).Updates(updates).Error; e != nil {
			return e
		}
		if result.OutputDelivered && request.DeliveredAt == nil {
			if e := t.Model(&Request{}).Where("id=? AND accepted_at=? AND delivered_at IS NULL", requestID, request.AcceptedAt).Update("delivered_at", now).Error; e != nil {
				return e
			}
		}
		return s.Catalog.WithDB(t).ObserveRoute(ctx, attemptID, result)
	})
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

func (s *Service) storeTemporaryResult(ctx context.Context, r Request, result modelruntime.Result, expiresAt time.Time) error {
	if s.ResultStore == nil {
		return ErrNotReady
	}
	if len(result.Output)+len(result.Binary) > 32<<20 {
		return errors.New("temporary result exceeds storage limit")
	}
	data := struct {
		Output      json.RawMessage `json:"output,omitempty"`
		Binary      string          `json:"binary,omitempty"`
		ContentType string          `json:"content_type"`
		TaskID      string          `json:"task_id,omitempty"`
	}{Output: result.Output, Binary: base64.StdEncoding.EncodeToString(result.Binary), ContentType: result.ContentType, TaskID: result.TaskID}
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
	var data struct {
		Output                      json.RawMessage `json:"output"`
		Binary, ContentType, TaskID string
	}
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
func (s *Service) RequestCancellation(ctx context.Context, customer, id string) (Request, error) {
	var row Request
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, requestByID+" AND customer_id=?", id, customer).Error; e != nil {
			return e
		}
		if terminal(row.Status) {
			return nil
		}
		row.CancelRequested = true
		return t.Model(&Request{}).Where("id=? AND accepted_at=?", id, row.AcceptedAt).Update("cancel_requested", true).Error
	})
	return row, e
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

func validObservedMoney(m modelruntime.Money) bool {
	if len(m.Currency) < 2 || len(m.Currency) > 12 || len(m.Amount) == 0 || len(m.Amount) > 100 {
		return false
	}
	for _, c := range m.Currency {
		if c < 'A' || c > 'Z' {
			return false
		}
	}
	digits, dots := 0, 0
	for _, c := range m.Amount {
		if c == '.' {
			dots++
			if dots > 1 {
				return false
			}
		} else if c >= '0' && c <= '9' {
			digits++
		} else {
			return false
		}
	}
	return digits > 0 && m.Amount[0] != '.' && m.Amount[len(m.Amount)-1] != '.'
}
