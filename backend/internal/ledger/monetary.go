package ledger

import (
	"context"
	"errors"
	"math/big"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/text/currency"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const MoneyUnit = "MONEY"

var (
	ErrMonetaryLocked                = errors.New("monetary foundation is permanently locked")
	ErrMonetaryNotReady              = errors.New("monetary foundation is not effective")
	ErrMonetaryCurrency              = errors.New("invalid monetary settlement currency")
	ErrMonetaryRatio                 = errors.New("invalid monetary base ATG ratio")
	ErrMonetaryEffectiveTimeRequired = errors.New("monetary effective time is required")
	ErrMonetaryEffectiveTimeElapsed  = errors.New("monetary effective time has elapsed")
)

// MoneyUnit names the one system settlement asset. Currency is immutable once
// effective; original external currencies are recorded separately, never valued
// by this ATG ratio. There is deliberately no foreign-exchange rate here.
type MonetarySettings struct {
	ID           string     `json:"-"`
	Currency     string     `json:"currency"`
	AtgPerUnit   Decimal    `json:"atg_per_unit"`
	EffectiveAt  *time.Time `json:"effective_at,omitempty"`
	Version      int64      `json:"version"`
	ConfiguredBy string     `json:"configured_by,omitempty"`
	ConfirmedAt  *time.Time `json:"confirmed_at,omitempty"`
	Status       string     `json:"status" gorm:"-"`
}

func (MonetarySettings) TableName() string { return "ledger_monetary_settings" }

func GetMonetary(ctx context.Context, tx *gorm.DB) (MonetarySettings, error) {
	var out MonetarySettings
	if tx == nil {
		return out, ErrScope
	}
	var now time.Time
	if e := tx.WithContext(ctx).Raw("SELECT clock_timestamp()").Scan(&now).Error; e != nil {
		return out, e
	}
	if e := tx.WithContext(ctx).First(&out, "id='platform'").Error; e != nil {
		return out, e
	}
	out.Status = "unconfigured"
	if out.EffectiveAt != nil {
		out.Status = "scheduled"
		if !now.Before(*out.EffectiveAt) {
			out.Status = "locked"
		}
	}
	return out, nil
}

func RequireMonetary(ctx context.Context, tx *gorm.DB) (MonetarySettings, error) {
	out, err := GetMonetary(ctx, tx)
	if err == nil && out.Status != "locked" {
		err = ErrMonetaryNotReady
	}
	return out, err
}

type MonetaryInput struct {
	Currency        string    `json:"currency"`
	AtgPerUnit      Decimal   `json:"atg_per_unit"`
	EffectiveAt     time.Time `json:"effective_at"`
	ExpectedVersion int64     `json:"expected_version"`
	Confirmed       bool      `json:"confirmed"`
}

// ConfigureMonetary must be called only after a platform-owner check, in the
// same transaction. The row lock and DB clock serialize cancellation and expiry.
func ConfigureMonetary(ctx context.Context, tx *gorm.DB, actor string, in MonetaryInput) (MonetarySettings, error) {
	if !in.Confirmed || actor == "" {
		return MonetarySettings{}, ErrAmount
	}
	if _, e := currency.ParseISO(in.Currency); e != nil || in.Currency != strings.ToUpper(in.Currency) || in.Currency == "XXX" || in.Currency == "XTS" {
		return MonetarySettings{}, ErrMonetaryCurrency
	}
	if in.AtgPerUnit.Sign() <= 0 || !in.AtgPerUnit.Valid() {
		return MonetarySettings{}, ErrMonetaryRatio
	}
	if in.EffectiveAt.IsZero() {
		return MonetarySettings{}, ErrMonetaryEffectiveTimeRequired
	}
	var row MonetarySettings
	if e := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id='platform'").Error; e != nil {
		return row, e
	}
	var now time.Time
	if e := tx.Raw("SELECT clock_timestamp()").Scan(&now).Error; e != nil {
		return row, e
	}
	if row.EffectiveAt != nil && !now.Before(*row.EffectiveAt) {
		return row, ErrMonetaryLocked
	}
	if row.Version != in.ExpectedVersion || row.EffectiveAt != nil {
		return row, ErrConflict
	}
	if !in.EffectiveAt.After(now) {
		return row, ErrMonetaryEffectiveTimeElapsed
	}
	row.Currency, row.AtgPerUnit = in.Currency, in.AtgPerUnit
	at := in.EffectiveAt.UTC()
	row.EffectiveAt, row.ConfirmedAt, row.ConfiguredBy = &at, &now, actor
	row.Version++
	if e := tx.Save(&row).Error; e != nil {
		return row, e
	}
	if e := monetaryAudit(tx, actor, "scheduled", row, now); e != nil {
		return row, e
	}
	return GetMonetary(ctx, tx)
}

func CancelMonetary(ctx context.Context, tx *gorm.DB, actor string, expected int64) (MonetarySettings, error) {
	var row MonetarySettings
	if e := tx.WithContext(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).First(&row, "id='platform'").Error; e != nil {
		return row, e
	}
	var now time.Time
	if e := tx.Raw("SELECT clock_timestamp()").Scan(&now).Error; e != nil {
		return row, e
	}
	if row.EffectiveAt != nil && !now.Before(*row.EffectiveAt) {
		return row, ErrMonetaryLocked
	}
	if row.Version != expected || row.EffectiveAt == nil {
		return row, ErrConflict
	}
	if e := monetaryAudit(tx, actor, "cancelled", row, now); e != nil {
		return row, e
	}
	row.EffectiveAt = nil
	row.Version++
	if e := tx.Save(&row).Error; e != nil {
		return row, e
	}
	return GetMonetary(ctx, tx)
}

func monetaryAudit(tx *gorm.DB, actor, action string, row MonetarySettings, at time.Time) error {
	return tx.Table("ledger_monetary_events").Create(map[string]any{"id": uuid.NewString(), "actor_id": actor, "action": action, "currency": row.Currency, "atg_per_unit": row.AtgPerUnit, "effective_at": row.EffectiveAt, "version": row.Version, "created_at": at}).Error
}

type MonetarySnapshot struct {
	Currency   string  `json:"currency"`
	AtgPerUnit Decimal `json:"atg_per_unit"`
	Version    int64   `json:"version"`
}

func (m MonetarySettings) Snapshot() MonetarySnapshot {
	return MonetarySnapshot{m.Currency, m.AtgPerUnit, m.Version}
}

// PurchasedATG converts a positive settlement amount using the accepted base
// ratio. The returned remainder preserves the portion below one ledger atom.
func (m MonetarySnapshot) PurchasedATG(amount Decimal) (Decimal, *big.Rat, error) {
	if amount.Sign() <= 0 || !amount.Valid() || m.AtgPerUnit.Sign() <= 0 || !m.AtgPerUnit.Valid() {
		return Zero(), nil, ErrAmount
	}
	quantity, remainder := Quantize(new(big.Rat).Mul(amount.Rat(), m.AtgPerUnit.Rat()))
	if quantity.Sign() <= 0 || !quantity.Valid() {
		return Zero(), nil, ErrAmount
	}
	return quantity, remainder, nil
}
