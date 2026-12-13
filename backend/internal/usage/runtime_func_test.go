package usage

import (
	"context"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

type testRuntimeFunc func(context.Context, modelruntime.Attempt, modelruntime.Request, modelruntime.Emit) (modelruntime.Result, error)

func (f testRuntimeFunc) Execute(ctx context.Context, a modelruntime.Attempt, r modelruntime.Request, emit modelruntime.Emit) (modelruntime.Result, error) {
	return f(ctx, a, r, emit)
}
