package portal

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"gorm.io/gorm/logger"
)

// Count statements without printing SQL or arguments. Compare request sizes
// rather than asserting wall times on shared runners.
type statementBudget struct {
	logger.Interface
	queries atomic.Int64
	writes  atomic.Int64
}

func (b *statementBudget) Trace(_ context.Context, _ time.Time, sql func() (string, int64), _ error) {
	b.queries.Add(1)
	statement, _ := sql()
	upper := strings.ToUpper(strings.TrimSpace(statement))
	if strings.HasPrefix(upper, "UPDATE ") || strings.HasPrefix(upper, "INSERT ") || strings.HasPrefix(upper, "DELETE ") {
		b.writes.Add(1)
	}
}

func measureCalls(t *testing.T, f *testApp, label string, call func()) int64 {
	t.Helper()
	call() // exclude initial cache population and last-use updates
	b := &statementBudget{Interface: f.a.DB.Logger}
	f.a.DB.Logger = b
	defer func() { f.a.DB.Logger = b.Interface }()
	times := make([]time.Duration, 5)
	for i := range times {
		start := time.Now()
		call()
		times[i] = time.Since(start)
	}
	slices.Sort(times)
	if b.queries.Load() == 0 || b.writes.Load() != 0 {
		t.Fatalf("%s statements=%d writes=%d", label, b.queries.Load(), b.writes.Load())
	}
	t.Logf("query budget %s: statements/req=%d median=%s writes=%d runs=%d", label, b.queries.Load()/int64(len(times)), times[2], b.writes.Load(), len(times))
	return b.queries.Load() / int64(len(times))
}

func addQueryModels(t *testing.T, f *testApp, start, count int) {
	t.Helper()
	base := "/v1/operators/" + f.a.Installation.OperatorID
	for n := 0; n < count; {
		ids := []string{}
		for ; n < count && len(ids) < 20; n++ {
			ids = append(ids, fmt.Sprintf("query-%03d", start+n))
		}
		code, out, _ := f.call(t, "POST", base+"/public-model-batches", map[string]any{"model_ids": ids}, uuid.NewString())
		mustOK(t, code, out)
	}
}

func TestPostgresOperatorModelPageBudget(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	base := "/v1/operators/" + f.a.Installation.OperatorID
	addQueryModels(t, f, 0, 125)
	for _, part := range []string{"catalog?pool_id=" + catalog.DefaultModelPoolID, "model-pools"} {
		measureCalls(t, f, part, func() {
			status, out, _ := f.call(t, "GET", base+"/"+part, nil, "")
			mustOK(t, status, out)
			if len(out["items"].([]any)) == 0 {
				t.Fatal("expected populated workspace")
			}
		})
	}
}
