// Package remediation coordinates financial exceptions. Original receipts,
// orders and usage remain immutable evidence; all adjustments add new facts.
package remediation

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

//go:embed migrate/*.sql
var migrations embed.FS

func Migrations() (string, fs.FS) { f, _ := fs.Sub(migrations, "migrate"); return "remediation", f }

var (
	ErrInvalid  = errors.New("invalid financial exception input")
	ErrConflict = errors.New("financial exception conflicts with its original facts")
	ErrState    = errors.New("financial exception cannot transition from its current state")
	ErrScope    = errors.New("financial exception is outside the responsible operator or customer")
	ErrNotReady = errors.New("financial exception dependency is unavailable")
)

type Dependencies struct {
	Ledger       *ledger.Service
	Organization *organization.Service
	Incentives   *incentives.Service
}
type Service struct {
	DB *gorm.DB
	Dependencies
}

func New(db *gorm.DB, d Dependencies) *Service { return &Service{db, d} }
func (s *Service) within(ctx context.Context, tx *gorm.DB, fn func(*gorm.DB) error) error {
	if tx != nil {
		return fn(tx.WithContext(ctx))
	}
	return s.DB.WithContext(ctx).Transaction(fn)
}
func fingerprint(v any) string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
func instant(t *gorm.DB) (time.Time, error) {
	var at time.Time
	e := t.Raw("SELECT clock_timestamp()").Row().Scan(&at)
	return at.UTC(), e
}
func validID(id string) bool { _, e := uuid.Parse(id); return e == nil }

func lock(t *gorm.DB, key string) error {
	return t.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", "remediation:"+key).Error
}
func (s *Service) event(t *gorm.DB, op, subject, action, actor, evidence string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	at, e := instant(t)
	if e != nil {
		return e
	}
	return t.Exec("INSERT INTO remediation_events(id,operator_id,subject_id,action,actor_id,evidence,data,created_at) VALUES(?,?,?,?,?,?,?::jsonb,?)", uuid.NewString(), op, subject, action, actor, evidence, string(b), at).Error
}
