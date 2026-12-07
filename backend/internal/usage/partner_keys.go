package usage

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrPartnerKeyOccupied = errors.New("usage: model key secret is already assigned")

// Partner mutations run inside the authorized caller's transaction, which
// commits the idempotency snapshot and Key change together.
func (s *Service) CreatePartnerKey(ctx context.Context, tx *gorm.DB, customer string, input KeyInput, secret string) (KeySecret, error) {
	if tx == nil || input.PoolID != "" || (secret != "" && (len(secret) < 24 || len(secret) > 256)) {
		return KeySecret{}, ErrKey
	}
	if err := validateKey(input); err != nil {
		return KeySecret{}, err
	}
	result, err := s.createModelKey(ctx, tx.WithContext(ctx), customer, input, secret)
	var duplicate *pgconn.PgError
	if secret != "" && errors.As(err, &duplicate) && duplicate.Code == "23505" && duplicate.ConstraintName == "usage_keys_token_hash_key" {
		return KeySecret{}, ErrPartnerKeyOccupied
	}
	return result, err
}

func (s *Service) SetPartnerKeyState(ctx context.Context, tx *gorm.DB, customer, id, state string) (Key, error) {
	if tx == nil || (state != "active" && state != "disabled") {
		return Key{}, ErrKey
	}
	return s.setKeyState(ctx, tx, customer, id, state, nil, catalog.DefaultModelPoolID)
}

func (s *Service) RotatePartnerKey(ctx context.Context, tx *gorm.DB, customer, id string) (KeySecret, error) {
	if tx == nil {
		return KeySecret{}, ErrKey
	}
	var key Key
	tx = tx.WithContext(ctx)
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&key, "id=? AND customer_id=? AND kind='api' AND pool_id=?", id, customer, catalog.DefaultModelPoolID).Error; err != nil {
		return KeySecret{}, err
	}
	if key.Status == "deleted" {
		return KeySecret{}, ErrConflict
	}
	return s.rotateModelKey(tx, key)
}

func (s *Service) ListPartnerKeys(ctx context.Context, tx *gorm.DB, customer string, before time.Time, beforeID string, limit int) ([]Key, error) {
	if tx == nil || limit < 1 || limit > 101 {
		return nil, ErrKey
	}
	q := tx.WithContext(ctx).Where("customer_id=? AND kind='api' AND status<>'deleted' AND pool_id=?", customer, catalog.DefaultModelPoolID)
	if beforeID != "" {
		q = q.Where("(created_at,id)<(?,?)", before, beforeID)
	}
	keys := []Key{}
	err := q.Order("created_at DESC,id DESC").Limit(limit).Find(&keys).Error
	return keys, err
}
