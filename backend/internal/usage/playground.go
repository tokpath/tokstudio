package usage

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"gorm.io/gorm"
)

const playgroundResponseWait = time.Second

// ExecutePlayground authenticates a key selection through the browser session's
// customer and brand. It does not need to read or decrypt the key's secret.
func (s *Service) ExecutePlayground(ctx context.Context, customer, brand, keyID, businessKey string, input modelruntime.Request) (Execution, error) {
	ctx, span := otel.Tracer("tokenhub/usage").Start(ctx, "model.execute_playground")
	defer span.End()
	if s.Runtime == nil {
		return Execution{}, ErrNotReady
	}
	id, err := uuid.Parse(keyID)
	if err != nil {
		return Execution{}, ErrKey
	}
	var key Key
	err = s.DB.WithContext(ctx).Omit("secret_ciphertext").Take(&key,
		"id=? AND customer_id=? AND brand_id=? AND kind='api' AND status='active'", id.String(), customer, brand).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Execution{}, ErrKey
	}
	if err != nil {
		return Execution{}, err
	}
	request, created, err := s.admit(ctx, nil, key, SourcePlayground, businessKey, input, time.Time{})
	if err != nil {
		return Execution{}, err
	}
	observeModelAdmission(ctx, ModelAdmission{RequestID: request.ID, KeyID: key.ID})
	span.SetAttributes(attribute.String("tokenhub.request_id", request.ID), attribute.String("tokenhub.model_id", request.ModelID), attribute.String("tokenhub.operation", string(request.Operation)), attribute.Bool("tokenhub.replay", !created))
	accepted := Execution{Request: request, Replay: !created}
	if !created {
		return accepted, nil
	}

	// The browser can close as soon as admission commits. Only the caller
	// that created the record may dispatch it, and its business deadline still applies.
	dispatchCtx, cancelDispatch := context.WithDeadline(context.WithoutCancel(ctx), request.UsageDeadline)
	finished := make(chan Execution, 1)
	go func() {
		defer cancelDispatch()
		finished <- s.dispatchPlayground(dispatchCtx, request, input)
	}()
	wait := time.NewTimer(playgroundResponseWait)
	defer wait.Stop()
	select {
	case out := <-finished:
		return out, nil
	case <-wait.C:
		return accepted, nil
	case <-ctx.Done():
		return accepted, nil
	}
}

func (s *Service) dispatchPlayground(ctx context.Context, request Request, input modelruntime.Request) (out Execution) {
	var runErr error
	defer func() {
		panicked := recover() != nil
		if panicked {
			// Panic details may include supplier or request content. Leave the
			// dispatch record for the normal usage reconciliation deadline.
			slog.ErrorContext(ctx, "playground_dispatch_panicked", "request_id", request.ID)
		}
		if !panicked && runErr == nil {
			return
		}
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), playgroundResponseWait)
		defer cancel()
		out = Execution{Request: request}
		if current, err := s.GetRequest(readCtx, request.CustomerID, request.ID); err == nil {
			out.Request = current
		}
	}()
	out, runErr = s.executeAdmitted(ctx, request, input, nil, false)
	return out
}

// GetPlaygroundRequest recovers the committed record even if its key was
// disabled after admission. The lookup does not claim or reconcile work.
func (s *Service) GetPlaygroundRequest(ctx context.Context, customer, brand, keyID, businessKey string) (Request, error) {
	id, err := uuid.Parse(keyID)
	if err != nil {
		return Request{}, modelruntime.ErrInvalidRequest
	}
	if _, err = uuid.Parse(businessKey); err != nil {
		return Request{}, modelruntime.ErrInvalidRequest
	}
	var row Request
	err = s.DB.WithContext(ctx).Table("usage_requests AS r").Select("r.id,r.customer_id,r.operation,r.status,r.charged_atg,r.reason").
		Scopes(KeyHistory(brand, customer, id.String())).
		Where(requestByBusinessKey, id.String(), SourcePlayground, businessKey).Take(&row).Error
	return row, err
}
