// Package atg handles stock distribution and ATG-denominated retail.
// Usage and the partner API read the same ledger, not a replica wallet.
package atg

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"gorm.io/gorm"
)

//go:embed migrate/*.sql
var migrations embed.FS

func Migrations() (string, fs.FS) { f, _ := fs.Sub(migrations, "migrate"); return "atg", f }

type Amount = ledger.Decimal

var (
	ErrInvalid      = errors.New("invalid ATG operation")
	ErrStock        = errors.New("insufficient ATG stock")
	ErrQuote        = errors.New("price or exchange rate changed")
	ErrRate         = errors.New("current exchange rate unavailable")
	ErrCampaign     = errors.New("campaign unavailable")
	ErrPendingOrder = errors.New("a pending purchase already exists")
	ErrConflict     = errors.New("operation already settled, expired or changed")
	ErrCommission   = errors.New("commission balance unavailable")
	ErrReceipt      = errors.New("receipt already used")
)

const PerUSD = 100

type Service struct {
	DB           *gorm.DB
	Ledger       *ledger.Service
	Organization *organization.Service
	Incentives   *incentives.Service
	Rates        Rates
	Gateways     map[string]Gateway
	kv           *payments.KVoucher
	USDTAlert    func(ctx context.Context, operator, provider string) error
	Secret       string
}

func validID(id string) bool { u, err := uuid.Parse(id); return err == nil && u != uuid.Nil }
func textOK(s string, n int) bool {
	return utf8.ValidString(s) && utf8.RuneCountInString(s) <= n && !strings.ContainsRune(s, 0)
}
func required(s string, n int) bool { return strings.TrimSpace(s) != "" && textOK(s, n) }
func positive(n Amount) bool        { return n.Valid() && n.Sign() > 0 }
func fingerprint(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (s *Service) within(ctx context.Context, tx *gorm.DB, fn func(*gorm.DB) error) error {
	if tx != nil {
		return fn(tx.WithContext(ctx))
	}
	return s.DB.WithContext(ctx).Transaction(fn)
}
func now(tx *gorm.DB) (time.Time, error) {
	var at time.Time
	err := tx.Raw("SELECT clock_timestamp()").Row().Scan(&at)
	return at.UTC(), err
}
func lock(tx *gorm.DB, key string) error {
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", "atg:"+key).Error
}
func stockError(err error) error {
	if errors.Is(err, ledger.ErrInsufficient) {
		return ErrStock
	}
	return err
}
func (s *Service) customer(ctx context.Context, tx *gorm.DB, operator, customer string, write bool) error {
	if !validID(operator) || !validID(customer) {
		return ErrInvalid
	}
	own, err := s.Organization.CurrentOwnership(ctx, tx, customer)
	if err != nil {
		return err
	}
	if own.OperatorID != operator {
		return organization.ErrForbidden
	}
	if write {
		if _, err = s.Organization.LockOwnership(ctx, tx, customer, operator, own.Version); err != nil {
			return err
		}
		return s.Organization.RequireUnfrozen(ctx, tx, own.BrandID, operator, customer, string(organization.NewPurchase))
	}
	return nil
}
func (s *Service) retail(ctx context.Context, tx *gorm.DB, operator string) error {
	if err := s.Organization.RequireNoTakeover(ctx, tx, operator); err != nil {
		return err
	}
	op, err := s.Organization.GetOperator(ctx, tx, operator)
	if err != nil {
		return err
	}
	if op.Kind == organization.Platform || op.Lifecycle != "active" {
		return organization.ErrBusinessClosed
	}
	return nil
}
