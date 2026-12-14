package usage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

// SupplierDeletionPendingRequests finds video tasks that still use the
// original credential for polling or downloading a retained result.
func (s *Service) SupplierDeletionPendingRequests(ctx context.Context, tx *gorm.DB, credentialID string) ([]string, error) {
	now := s.wallNow()
	var requests []string
	err := tx.WithContext(ctx).Table("usage_requests r").
		Joins(`JOIN LATERAL (
			SELECT a.definition FROM usage_attempts a WHERE a.request_id=r.id AND a.request_accepted_at=r.accepted_at
				AND (a.task_id<>'' OR a.state='dispatching') ORDER BY a.started_at DESC LIMIT 1
		) a ON a.definition->>'credential_id'=?`, credentialID).
		Where("r.operation=?", modelruntime.Video).
		Where(`r.status IN ('executing','submitted','awaiting_usage') OR
			(r.status='completed' AND r.completed_at>? AND (r.completed_at>? OR EXISTS (
				SELECT 1 FROM usage_results result WHERE result.request_id=r.id AND result.state='ready' AND result.expires_at>?
			)))`, now.Add(-24*time.Hour), now.Add(-s.ResultRetention), now).
		Pluck("r.id", &requests).Error
	return requests, err
}

// RefreshAsync retrieves only the original provider task. It never resubmits a
// generation when submission, polling or a previous worker outcome is unknown.
func (s *Service) RefreshAsync(ctx context.Context, id string) (Request, error) {
	var request Request
	if e := s.DB.WithContext(ctx).First(&request, requestByID, id).Error; e != nil {
		return request, e
	}
	completed := request.Status == "completed"
	if terminal(request.Status) && !completed {
		return request, nil
	}
	if completed {
		if request.Operation != modelruntime.Video || request.CompletedAt == nil || !request.CompletedAt.Add(s.ResultRetention).After(s.wallNow()) {
			return request, nil
		}
		var n int64
		if e := s.DB.WithContext(ctx).Model(&resultRow{}).Where("request_id=? AND state='ready' AND expires_at>?", id, s.wallNow()).Count(&n).Error; e != nil {
			return request, e
		}
		if n > 0 {
			return request, nil
		}
	}
	if !completed && !s.wallNow().Before(request.UsageDeadline) {
		return s.ResolveTimeout(ctx, id)
	}
	if !completed && request.SettlementAttemptID != nil {
		return s.ReconcileSettlement(ctx, id)
	}
	if request.Operation != modelruntime.Video {
		return request, ErrInProgress
	}
	var row AttemptRecord
	if e := s.DB.WithContext(ctx).Where("request_id=? AND request_accepted_at=? AND task_id<>''", id, request.AcceptedAt).Order("started_at DESC").First(&row).Error; e != nil {
		return request, e
	}
	attempt, input, e := s.lifecycleAttempt(request, row, modelruntime.VideoRetrieve)
	if e != nil {
		return request, e
	}
	result, e := s.invoke(ctx, attempt, input, nil)
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	if result.TaskID != "" && result.TaskID != row.TaskID {
		return request, ErrConflict
	}
	if !completed {
		if result.Usage.Reliable {
			var quote catalog.ModelQuote
			if err := json.Unmarshal(request.PriceSnapshot, &quote); err != nil {
				return request, err
			}
			result.Usage.Reliable = quote.HasVerifiedInputContext(result.Usage)
		}
		// A successful lookup can confirm that the task itself failed. An
		// error returned by the lookup only describes that lookup.
		taskFailed := result.TaskFailed || e == nil && result.State == "failed"
		outcome := attemptOutcome{delivered: result.OutputDelivered, pollFailed: e != nil && !taskFailed}
		outcome.settlementEvidence = result.Usage.Reliable && (taskFailed || !outcome.pollFailed && result.State == "completed")
		if taskFailed && !result.Usage.Reliable {
			outcome.releaseReason = providerFailureReason(result)
		}
		finalized, recordErr := s.recordAttempt(recordCtx, id, row.ID, result, outcome)
		if recordErr != nil {
			return request, recordErr
		}
		if finalized != nil {
			return *finalized, nil
		}
		if taskFailed && result.Usage.Reliable {
			return s.Settle(recordCtx, nil, id, result.Usage)
		}
		if result.State == "completed" && !result.Usage.Reliable {
			request, e = s.finishUnmetered(recordCtx, request, result)
			if e == nil && len(result.Output) > 0 {
				e = s.StoreResult(recordCtx, request, result)
			}
			return request, e
		}
	}
	if e != nil {
		return request, e
	}
	if result.Usage.Reliable && result.State == "completed" {
		if !completed {
			request, e = s.Settle(recordCtx, nil, id, result.Usage)
			if e != nil {
				return request, e
			}
			if request.Status != "completed" {
				return request, nil
			}
		}
		if e = s.StoreResult(recordCtx, request, result); e != nil {
			return request, e
		}
	}
	return request, nil
}
func (s *Service) lifecycleAttempt(request Request, row AttemptRecord, operation modelruntime.Operation) (modelruntime.Attempt, modelruntime.Request, error) {
	var attempt modelruntime.Attempt
	if e := json.Unmarshal(row.Definition, &attempt); e != nil {
		return attempt, modelruntime.Request{}, e
	}
	var candidates []catalog.UpstreamModel
	if e := json.Unmarshal(request.Candidates, &candidates); e != nil {
		return attempt, modelruntime.Request{}, e
	}
	found := false
	for _, u := range candidates {
		if u.ID == row.UpstreamID {
			attempt.BaseURL = u.Endpoints[operation]
			attempt.ProviderBaseURL = u.ProviderBaseURL
			found = true
			break
		}
	}
	if !found || row.TaskID == "" {
		return attempt, modelruntime.Request{}, ErrNotReady
	}
	if attempt.BaseURL != "" {
		endpoint, err := modelruntime.ResolveTaskEndpoint(attempt.BaseURL, row.TaskID)
		if err != nil {
			return attempt, modelruntime.Request{}, err
		}
		attempt.BaseURL = endpoint
	}
	attempt.TaskID = row.TaskID
	attempt.Deadline = s.wallNow().Add(2 * time.Minute)
	return attempt, modelruntime.Request{InputFacts: attempt.InputFacts, ID: request.ID, PublicModel: request.CallName(), Operation: operation, Input: json.RawMessage(`{}`), Params: attempt.BillingParams, InputTypes: []string{"text"}}, nil
}
func (s *Service) DownloadAsync(ctx context.Context, customer, id string) (modelruntime.Result, error) {
	request, e := s.GetRequest(ctx, customer, id)
	if e != nil {
		return modelruntime.Result{}, e
	}
	return s.downloadVideo(ctx, request)
}

// ReadCustomerResult returns the original output for the customer's workspace.
// A video status receipt is not the video's playable content.
func (s *Service) ReadCustomerResult(ctx context.Context, customer, brand, id string) (modelruntime.Result, error) {
	request, e := s.CustomerRequest(ctx, customer, brand, id)
	if e != nil {
		return modelruntime.Result{}, e
	}
	if request.Operation == modelruntime.Video {
		return s.downloadVideo(ctx, request)
	}
	return s.readRequestResult(ctx, request)
}

// ReadCustomerResultPreview reads a retained result without invoking a provider.
// Playable audio and video previews only need the retention record.
func (s *Service) ReadCustomerResultPreview(ctx context.Context, customer, brand, id string) (Request, *ResultInfo, modelruntime.Result, error) {
	request, err := s.CustomerRequest(ctx, customer, brand, id)
	if err != nil {
		return request, nil, modelruntime.Result{}, err
	}
	meta, err := s.resultMetadata(ctx, request)
	if err != nil {
		return request, nil, modelruntime.Result{}, err
	}
	if meta == nil {
		return request, nil, modelruntime.Result{}, ErrResultUnavailable
	}
	if request.Operation == modelruntime.Video || request.Operation == modelruntime.Speech && strings.HasPrefix(meta.ContentType, "audio/") {
		return request, meta, modelruntime.Result{}, nil
	}
	result, err := s.readRequestResult(ctx, request)
	if err == nil && len(result.Output) == 0 && len(result.Binary) == 0 {
		err = ErrResultUnavailable
	}
	return request, meta, result, err
}

func (s *Service) downloadVideo(ctx context.Context, request Request) (modelruntime.Result, error) {
	if request.Operation != modelruntime.Video || request.Status != "completed" {
		return modelruntime.Result{}, ErrInProgress
	}
	id := request.ID
	// A result record is the retention gate; a vendor retaining a task longer
	// does not extend the retention promise displayed by this service.
	var retained resultRow
	if e := s.DB.WithContext(ctx).First(&retained, "request_id=? AND state='ready' AND expires_at>?", id, s.wallNow()).Error; e != nil {
		if errors.Is(e, gorm.ErrRecordNotFound) {
			if request.CompletedAt != nil && request.CompletedAt.Add(s.ResultRetention).After(s.wallNow()) {
				return modelruntime.Result{}, ErrNotReady
			}
			return modelruntime.Result{}, ErrResultUnavailable
		}
		return modelruntime.Result{}, e
	}
	result, e := s.readRequestResult(ctx, request)
	if e != nil || len(result.Binary) > 0 {
		return result, e
	}
	var row AttemptRecord
	if e = s.DB.WithContext(ctx).Where("request_id=? AND request_accepted_at=? AND task_id<>''", id, request.AcceptedAt).Order("started_at DESC").First(&row).Error; e != nil {
		return modelruntime.Result{}, e
	}
	a, input, e := s.lifecycleAttempt(request, row, modelruntime.VideoDownload)
	if e != nil {
		return modelruntime.Result{}, e
	}
	return s.invoke(ctx, a, input, nil)
}
func (s *Service) RequestForKey(ctx context.Context, key Key, id string) (Request, error) {
	request, e := s.GetRequest(ctx, key.CustomerID, id)
	if e != nil {
		return request, e
	}
	if request.Source != SourceAPI {
		return Request{}, ErrKey
	}
	if err := checkKeyOwnership(s.DB.WithContext(ctx), key, request); err != nil {
		return Request{}, err
	}
	return request, nil
}

func checkKeyOwnership(db *gorm.DB, key Key, r Request) error {
	if r.CustomerID != key.CustomerID || r.KeyID != key.ID {
		return ErrKey
	}
	if r.BrandID == key.BrandID {
		return nil
	}
	var n int64
	if err := db.Table("usage_requests r").Scopes(KeyHistory(key.BrandID, key.CustomerID, key.ID)).
		Where("r.id=? AND r.accepted_at=?", r.ID, r.AcceptedAt).Count(&n).Error; err != nil {
		return err
	}
	if n != 1 {
		return ErrKey
	}
	return nil
}

type ResultInfo struct {
	RequestID   string    `json:"request_id"`
	ExpiresAt   time.Time `json:"expires_at"`
	ContentType string    `json:"content_type"`
}

func (s *Service) ResultMetadata(ctx context.Context, customer, id string) (*ResultInfo, error) {
	request, e := s.GetRequest(ctx, customer, id)
	if e != nil {
		return nil, e
	}
	return s.resultMetadata(ctx, request)
}

func (s *Service) resultMetadata(ctx context.Context, request Request) (*ResultInfo, error) {
	if request.Status != "completed" || isResponseTurn(request) && !s.withinResponseReplayPeriod(request) {
		return nil, nil
	}
	id := request.ID
	var row resultRow
	e := s.DB.WithContext(ctx).First(&row, "request_id=? AND state='ready' AND expires_at>?", id, s.wallNow()).Error
	if errors.Is(e, gorm.ErrRecordNotFound) {
		if s.canReadResponseReplay(request) {
			cacheCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if found, err := s.ResponseReplayCache.Exists(cacheCtx, responseReplayKey(id)).Result(); err == nil && found == 1 {
				return &ResultInfo{id, request.CompletedAt.Add(shortResultRetention), "application/json"}, nil
			}
		}
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	return &ResultInfo{row.RequestID, row.ExpiresAt, row.ContentType}, nil
}

// PendingRequests is a worker read. Reconciliation methods are idempotent; two
// workers may query the same provider task but can never debit it twice.
func (s *Service) PendingRequests(ctx context.Context, limit int) ([]Request, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	var rows []Request
	e := s.DB.WithContext(ctx).Omit("async_input").Where("status IN ('accepted','executing','submitted','awaiting_usage')").Order("usage_deadline,id").Limit(limit).Find(&rows).Error
	return rows, e
}
