package catalog

import (
	"context"
	"encoding/json"
	"time"
)

type operationGuardKey struct{}

// Only a shared, scope-limited publication needs a guard. Store no credential
// or request body. The normal catalog write lock serializes admission of new
// affected parties with both publication and activation.
func WithOperationGuard(ctx context.Context, id, pool string, allowed []string) context.Context {
	value, _ := json.Marshal(map[string]any{"operation_id": id, "pool_id": pool, "allowed": allowed})
	return context.WithValue(ctx, operationGuardKey{}, json.RawMessage(value))
}

func changeGuard(ctx context.Context) json.RawMessage {
	raw, _ := ctx.Value(operationGuardKey{}).(json.RawMessage)
	return raw
}

func guardPrice(ctx context.Context, row map[string]any) {
	if raw := changeGuard(ctx); len(raw) > 0 {
		row["operation_guard"] = string(raw)
	}
}

// Price versions may be queried directly at effective_at with no worker.
// Invalidate out-of-scope plans at the point the extra audience is added,
// including a scheduled grant. Keep the version and its revision for audit.
func (s CommerceCatalog) stopOutOfScope(ctx context.Context, pool, target string, now time.Time) error {
	if target == s.PlatformOperatorID {
		return nil
	}
	tx := s.DB.WithContext(ctx)
	const predicate = `operation_guard IS NOT NULL AND operation_guard->>'pool_id'=? AND NOT jsonb_exists(operation_guard->'allowed',?)`
	if e := tx.Exec(`UPDATE tokenhub_model_price_versions SET definition=jsonb_set(definition,'{published}','false'),
 operation_guard=jsonb_set(operation_guard,'{error_code}','"impact_out_of_scope"')
 WHERE `+predicate+` AND effective_at>? AND definition->>'published'='true'`, pool, target, now).Error; e != nil {
		return e
	}
	return tx.Exec(`UPDATE tokenhub_catalog_changes SET state='superseded',error_code='impact_out_of_scope'
 WHERE `+predicate+` AND (state IN ('announcing','announced') OR (kind='price' AND state='applied' AND effective_at>?))`, pool, target, now).Error
}
