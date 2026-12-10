package usage

import "context"

// ModelAdmission identifies an admitted request or image batch after its
// transaction commits. An idempotent submission reports the original ID.
type ModelAdmission struct {
	RequestID string
	BatchID   string
	KeyID     string
}

type modelAdmissionObserverKey struct{}

// WithModelAdmissionObserver attaches a non-blocking observer to a submission.
// The observer runs after admission and before dispatch or result lookup.
func WithModelAdmissionObserver(ctx context.Context, observe func(ModelAdmission)) context.Context {
	return context.WithValue(ctx, modelAdmissionObserverKey{}, observe)
}

func observeModelAdmission(ctx context.Context, admission ModelAdmission) {
	if observe, ok := ctx.Value(modelAdmissionObserverKey{}).(func(ModelAdmission)); ok {
		observe(admission)
	}
}
