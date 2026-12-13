package usage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	platformcrypto "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Key struct {
	ID               string          `json:"id"`
	CustomerID       string          `json:"customer_id"`
	BrandID          string          `json:"brand_id"`
	Name             string          `json:"name"`
	Kind             string          `json:"kind"`
	Prefix           string          `json:"prefix"`
	TokenHash        string          `json:"-"`
	Status           string          `json:"status"`
	PoolID           string          `json:"pool_id" gorm:"default:00000000-0000-0000-0000-000000000001"`
	ModelIDs         json.RawMessage `json:"model_ids" gorm:"type:jsonb"`
	BudgetLimit      *ledger.Decimal `json:"budget_limit"`
	Period           ledger.Period   `json:"period"`
	Timezone         string          `json:"timezone"`
	RateLimitRPM     *int64          `json:"rate_limit_rpm"`
	ConcurrencyLimit *int64          `json:"concurrency_limit"`
	Version          int64           `json:"version"`
	SecretCiphertext string          `json:"-" gorm:"column:secret_ciphertext"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
}

func (Key) TableName() string { return "usage_keys" }

func (k Key) ModelPoolID() string {
	if k.PoolID == "" {
		return catalog.DefaultModelPoolID
	}
	return k.PoolID
}

func (k Key) AllowedModelNames() ([]string, error) {
	var names []string
	if len(k.ModelIDs) > 0 && json.Unmarshal(k.ModelIDs, &names) != nil {
		return nil, ErrKey
	}
	return names, nil
}

type KeyInput struct {
	Name                           string          `json:"name"`
	PoolID                         string          `json:"pool_id,omitempty"`
	ModelIDs                       []string        `json:"model_ids"`
	BudgetLimit                    *ledger.Decimal `json:"budget_limit"`
	Period                         ledger.Period   `json:"period"`
	Timezone                       string          `json:"timezone"`
	RateLimitRPM, ConcurrencyLimit *int64
}
type KeySecret struct {
	Key    Key    `json:"key"`
	Secret string `json:"secret"`
}

// KeyCommandReplay identifies a completed command without replaying its secret.
type KeyCommandReplay struct{ KeyID string }

func (*KeyCommandReplay) Error() string { return ErrSecretDisplayed.Error() }
func (*KeyCommandReplay) Unwrap() error { return ErrSecretDisplayed }

type keyCommand struct {
	CustomerID, BusinessKey, KeyID, Action, Fingerprint string
	CreatedAt                                           time.Time
}

func (keyCommand) TableName() string { return "usage_key_commands" }
func validateKey(in KeyInput) error {
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 100 || (in.BudgetLimit != nil && (!in.BudgetLimit.Valid() || in.BudgetLimit.Sign() < 0)) || (in.RateLimitRPM != nil && *in.RateLimitRPM < 1) || (in.ConcurrencyLimit != nil && *in.ConcurrencyLimit < 1) {
		return ErrKey
	}
	if _, e := ledger.BudgetWindow(time.Now(), time.Now().Add(-time.Second), in.Period, in.Timezone); e != nil {
		return e
	}
	seen := map[string]bool{}
	for _, id := range in.ModelIDs {
		if strings.TrimSpace(id) == "" || seen[id] {
			return ErrKey
		}
		seen[id] = true
	}
	return nil
}
func (s *Service) CreateKey(ctx context.Context, customer, businessKey string, in KeyInput) (KeySecret, error) {
	var out KeySecret
	if businessKey == "" || s.EncryptionKey == "" {
		return out, ErrKey
	}
	if e := validateKey(in); e != nil {
		return out, e
	}
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		if e := t.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", "key-command:"+customer+":"+businessKey).Error; e != nil {
			return e
		}
		var command keyCommand
		e := t.First(&command, "customer_id=? AND business_key=?", customer, businessKey).Error
		if e == nil {
			if command.Fingerprint != s.fingerprint(in) || command.Action != "create" {
				return ErrConflict
			}
			return &KeyCommandReplay{KeyID: command.KeyID}
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		out, e = s.createModelKey(ctx, t, customer, in, "")
		if e != nil {
			return e
		}
		command = keyCommand{CustomerID: customer, BusinessKey: businessKey, KeyID: out.Key.ID, Action: "create", Fingerprint: s.fingerprint(in), CreatedAt: out.Key.CreatedAt}
		return t.Create(&command).Error
	})
	return out, e
}

func (s *Service) createModelKey(ctx context.Context, tx *gorm.DB, customer string, in KeyInput, secret string) (KeySecret, error) {
	c, err := s.Organization.GetCustomer(ctx, tx, customer)
	if err != nil {
		return KeySecret{}, err
	}
	if c.Status != "active" {
		return KeySecret{}, ErrKey
	}
	poolID := catalog.DefaultModelPoolID
	if in.PoolID != "" {
		poolID = in.PoolID
		cat := s.Catalog.WithDB(tx)
		cat.Operators = cooperation.CatalogDirectory{Organization: s.Organization, Tx: tx}
		ownership, err := s.Organization.CurrentOwnership(ctx, tx, customer)
		if err != nil {
			return KeySecret{}, err
		}
		if _, err := cat.LockRevision(ctx); err != nil {
			return KeySecret{}, err
		}
		if err := cat.RequirePoolAuthorization(ctx, ownership.OperatorID, poolID); errors.Is(err, catalog.ErrModelNotVisible) {
			return KeySecret{}, ErrModelNotAllowed
		} else if err != nil {
			return KeySecret{}, err
		}
		listing, err := cat.PoolListing(ctx, ownership.OperatorID, poolID)
		if err != nil {
			return KeySecret{}, err
		}
		if !listing.Enabled {
			return KeySecret{}, ErrModelNotAllowed
		}
		if err := validatePoolModelNames(ctx, cat, poolID, in.ModelIDs); err != nil {
			return KeySecret{}, err
		}
	}
	if secret == "" {
		secret, err = platformcrypto.RandomToken("th_")
		if err != nil {
			return KeySecret{}, err
		}
	}
	models, _ := json.Marshal(in.ModelIDs)
	// Creation is the start of the lifetime window, so use the admission clock.
	now, err := s.businessTime(tx)
	if err != nil {
		return KeySecret{}, err
	}
	sealed, err := s.sealSecret(secret)
	if err != nil {
		return KeySecret{}, err
	}
	k := Key{ID: uuid.NewString(), CustomerID: customer, BrandID: c.BrandID, Name: in.Name, Kind: "api", Prefix: secret[:11], TokenHash: platformcrypto.HashToken(secret), SecretCiphertext: sealed, Status: "active", PoolID: poolID, ModelIDs: models, BudgetLimit: in.BudgetLimit, Period: in.Period, Timezone: in.Timezone, RateLimitRPM: in.RateLimitRPM, ConcurrencyLimit: in.ConcurrencyLimit, Version: 1, CreatedAt: now, UpdatedAt: now}
	if err = tx.Create(&k).Error; err != nil {
		return KeySecret{}, err
	}
	return KeySecret{k, secret}, nil
}

func validatePoolModelNames(ctx context.Context, cat catalog.CommerceCatalog, poolID string, names []string) error {
	ids, err := cat.ResolvePoolModelIDs(ctx, poolID, names)
	if err != nil {
		return err
	}
	if len(ids) != len(names) {
		return ErrModelNotAllowed
	}
	return nil
}
func (s *Service) UpdateKey(ctx context.Context, customer, id string, expected int64, in KeyInput) (Key, error) {
	var out Key
	if e := validateKey(in); e != nil {
		return out, e
	}
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&out, "id=? AND customer_id=? AND kind='api'", id, customer).Error; e != nil {
			return e
		}
		if out.Status == "deleted" || out.Version != expected {
			return ErrConflict
		}
		if in.PoolID != "" && in.PoolID != out.ModelPoolID() {
			return ErrKey
		}
		if in.PoolID != "" || out.ModelPoolID() != catalog.DefaultModelPoolID {
			if err := validatePoolModelNames(ctx, s.Catalog.WithDB(t), out.ModelPoolID(), in.ModelIDs); err != nil {
				return err
			}
		}
		models, _ := json.Marshal(in.ModelIDs)
		out.Name = in.Name
		out.ModelIDs = models
		out.BudgetLimit = in.BudgetLimit
		out.Period = in.Period
		out.Timezone = in.Timezone
		out.RateLimitRPM = in.RateLimitRPM
		out.ConcurrencyLimit = in.ConcurrencyLimit
		out.Version++
		out.UpdatedAt = s.wallNow()
		return t.Save(&out).Error
	})
	return out, e
}
func (s *Service) SetKeyState(ctx context.Context, customer, id, state string, expected int64) (Key, error) {
	return s.setKeyState(ctx, nil, customer, id, state, &expected, "")
}

func (s *Service) setKeyState(ctx context.Context, tx *gorm.DB, customer, id, state string, expected *int64, poolID string) (Key, error) {
	var out Key
	if state != "active" && state != "disabled" && state != "deleted" {
		return out, ErrKey
	}
	e := s.within(ctx, tx, func(t *gorm.DB) error {
		selection := t.Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND customer_id=? AND kind='api'", id, customer)
		if poolID != "" {
			selection = selection.Where("pool_id=?", poolID)
		}
		if e := selection.First(&out).Error; e != nil {
			return e
		}
		if out.Status == state {
			return nil
		}
		if out.Status == "deleted" || (expected != nil && out.Version != *expected) {
			return ErrConflict
		}
		out.Status = state
		out.Version++
		out.UpdatedAt = s.wallNow()
		return t.Save(&out).Error
	})
	return out, e
}
func (s *Service) ResetKey(ctx context.Context, customer, id, businessKey string, expected int64) (KeySecret, error) {
	var out KeySecret
	if businessKey == "" {
		return out, ErrKey
	}
	e := s.within(ctx, nil, func(t *gorm.DB) error {
		var k Key
		if e := t.Clauses(clause.Locking{Strength: "UPDATE"}).First(&k, "id=? AND customer_id=? AND kind='api'", id, customer).Error; e != nil {
			return e
		}
		var old keyCommand
		e := t.First(&old, "customer_id=? AND business_key=?", customer, businessKey).Error
		if e == nil {
			if old.KeyID != id || old.Action != "reset" {
				return ErrConflict
			}
			return &KeyCommandReplay{KeyID: old.KeyID}
		}
		if !errors.Is(e, gorm.ErrRecordNotFound) {
			return e
		}
		if k.Version != expected || k.Status == "deleted" {
			return ErrConflict
		}
		out, e = s.rotateModelKey(t, k)
		if e != nil {
			return e
		}
		command := keyCommand{CustomerID: customer, BusinessKey: businessKey, KeyID: id, Action: "reset", Fingerprint: s.fingerprint([]string{id, "reset"}), CreatedAt: s.wallNow()}
		return t.Create(&command).Error
	})
	return out, e
}

func (s *Service) rotateModelKey(tx *gorm.DB, key Key) (KeySecret, error) {
	secret, err := platformcrypto.RandomToken("th_")
	if err != nil {
		return KeySecret{}, err
	}
	sealed, err := s.sealSecret(secret)
	if err != nil {
		return KeySecret{}, err
	}
	key.TokenHash = platformcrypto.HashToken(secret)
	key.Prefix = secret[:11]
	key.SecretCiphertext = sealed
	key.Version++
	key.UpdatedAt = s.wallNow()
	if err = tx.Save(&key).Error; err != nil {
		return KeySecret{}, err
	}
	return KeySecret{key, secret}, nil
}

func (s *Service) AuthenticateKey(ctx context.Context, brand, secret string) (Key, error) {
	return s.AuthenticateSiteKey(ctx, brand, secret, "", "")
}

// Where the first OEM temporarily shares an API host with the platform,
// the second branch accepts only keys of currently assigned direct channels.
func (s *Service) AuthenticateSiteKey(ctx context.Context, brand, secret, platformBrand, platform string) (Key, error) {
	var k Key
	if len(secret) < 24 || len(secret) > 256 {
		return k, ErrKey
	}
	q := s.DB.WithContext(ctx).Where("token_hash=? AND kind='api' AND status='active'", platformcrypto.HashToken(secret))
	if platformBrand == "" {
		q = q.Where("brand_id=?", brand)
	} else {
		scope := "(brand_id=? AND EXISTS (SELECT 1 FROM organization_service_ownerships so JOIN organization_operators op ON op.id=so.operator_id WHERE so.customer_id=usage_keys.customer_id AND so.ended_at IS NULL AND so.brand_id=usage_keys.brand_id AND op.kind='channel' AND op.parent_operator_id=?))"
		if brand == platformBrand {
			q = q.Where(scope, platformBrand, platform)
		} else {
			q = q.Where("(brand_id=? OR "+scope+")", brand, platformBrand, platform)
		}
	}
	e := q.First(&k).Error
	if e != nil {
		return Key{}, ErrKey
	}
	return k, nil
}
func (s *Service) GetKey(ctx context.Context, customer, id string) (Key, error) {
	var out Key
	e := s.DB.WithContext(ctx).First(&out, "id=? AND customer_id=? AND kind='api'", id, customer).Error
	return out, e
}
func (s *Service) sealSecret(secret string) (string, error) {
	if s.EncryptionKey == "" {
		return "", ErrKey
	}
	return platformcrypto.Seal(s.EncryptionKey, secret)
}

// OpenKeySecret returns the stored API key for its owner. Keys created before
// the ciphertext was kept have nothing to reveal.
func (s *Service) OpenKeySecret(k Key) (string, error) {
	if k.SecretCiphertext == "" || k.Kind != "api" || k.Status == "deleted" {
		return "", nil
	}
	return platformcrypto.Open(s.EncryptionKey, k.SecretCiphertext)
}
func (s *Service) ListKeys(ctx context.Context, customer string) ([]Key, error) {
	var rows []Key
	e := s.DB.WithContext(ctx).Where("customer_id=? AND kind='api' AND status<>'deleted'", customer).Order("created_at,id").Find(&rows).Error
	return rows, e
}

type Budget struct {
	LimitATG    *ledger.Decimal `json:"limit_atg"`
	Period      ledger.Period   `json:"period"`
	Timezone    string          `json:"timezone"`
	SpentATG    ledger.Decimal  `json:"spent_atg"`
	HeldATG     ledger.Decimal  `json:"held_atg"`
	OverageATG  ledger.Decimal  `json:"overage_atg"`
	WindowStart time.Time       `json:"window_start"`
	WindowEnd   *time.Time      `json:"window_end"`
}

func (s *Service) KeyBudget(ctx context.Context, tx *gorm.DB, k Key, at time.Time) (Budget, error) {
	if tx == nil {
		tx = s.DB
	}
	tx = tx.WithContext(ctx)
	if at.IsZero() {
		var err error
		at, err = s.businessTime(tx)
		if err != nil {
			return Budget{}, err
		}
	}
	window, err := ledger.BudgetWindow(at, k.CreatedAt, k.Period, k.Timezone)
	if err != nil {
		return Budget{}, err
	}
	totals, err := keyBudgetTotals(tx, []keyWindow{{k.ID, window.Start, window.End}})
	if err != nil {
		return Budget{}, err
	}
	return budgetForKey(k, window, totals[k.ID]), nil
}

type keyWindow struct {
	KeyID string     `json:"key_id"`
	Start time.Time  `json:"start_at"`
	End   *time.Time `json:"end_at"`
}

type keyBudgetTotal struct {
	KeyID       string
	Spent, Held ledger.Decimal
}

func budgetForKey(key Key, window ledger.Window, total keyBudgetTotal) Budget {
	budget := Budget{LimitATG: key.BudgetLimit, Period: key.Period, Timezone: key.Timezone, WindowStart: window.Start, WindowEnd: window.End, SpentATG: total.Spent, HeldATG: total.Held}
	if key.BudgetLimit != nil && total.Spent.Cmp(*key.BudgetLimit) > 0 {
		budget.OverageATG = total.Spent.Sub(*key.BudgetLimit)
	}
	return budget
}

// KeyBudgets reads all requested keys in one snapshot. Hourly totals keep
// history out of the hot path while preserving arbitrary timezone changes.
func (s *Service) KeyBudgets(ctx context.Context, tx *gorm.DB, keys []Key, at time.Time) (map[string]Budget, error) {
	budgets := make(map[string]Budget, len(keys))
	if len(keys) == 0 {
		return budgets, nil
	}
	if tx == nil {
		tx = s.DB
	}
	tx = tx.WithContext(ctx)
	if at.IsZero() {
		var e error
		at, e = s.businessTime(tx)
		if e != nil {
			return nil, e
		}
	}
	windows := make([]keyWindow, 0, len(keys))
	for _, k := range keys {
		window, err := ledger.BudgetWindow(at, k.CreatedAt, k.Period, k.Timezone)
		if err != nil {
			return nil, err
		}
		windows = append(windows, keyWindow{KeyID: k.ID, Start: window.Start, End: window.End})
	}
	totals, err := keyBudgetTotals(tx, windows)
	if err != nil {
		return nil, err
	}
	for i, k := range keys {
		budgets[k.ID] = budgetForKey(k, ledger.Window{Start: windows[i].Start, End: windows[i].End}, totals[k.ID])
	}
	return budgets, nil
}

func keyBudgetTotals(tx *gorm.DB, windows []keyWindow) (map[string]keyBudgetTotal, error) {
	raw, err := json.Marshal(windows)
	if err != nil {
		return nil, err
	}
	var rows []keyBudgetTotal
	err = tx.Raw(`WITH bounds AS (
 SELECT *, date_bin(interval '1 hour', start_at, timestamptz '2000-01-01 UTC') AS first_hour,
 date_bin(interval '1 hour', end_at, timestamptz '2000-01-01 UTC') AS last_hour
 FROM jsonb_to_recordset(?::jsonb) AS w(key_id uuid, start_at timestamptz, end_at timestamptz)
), windows AS (
 SELECT *, CASE WHEN start_at=first_hour THEN first_hour ELSE first_hour+interval '1 hour' END AS first_full_hour
 FROM bounds
)
SELECT w.key_id, (totals.spent + edges.spent)::text AS spent, (totals.held + edges.held)::text AS held
FROM windows w
CROSS JOIN LATERAL (
 SELECT COALESCE(sum(b.spent_atg),0) AS spent, COALESCE(sum(b.held_atg),0) AS held
 FROM (
  SELECT spent_atg,held_atg FROM usage_key_budget_totals
  WHERE w.end_at IS NULL AND key_id=w.key_id AND bucket_start='-infinity'
  UNION ALL
  SELECT spent_atg,held_atg FROM usage_key_budget_totals
  WHERE w.end_at IS NOT NULL AND key_id=w.key_id AND bucket_start>=w.first_full_hour AND bucket_start<w.last_hour
 ) b
) totals
CROSS JOIN LATERAL (
 SELECT COALESCE(sum(r.actual_atg-r.corrected_atg),0) AS spent, COALESCE(sum(usage_budget_held(r.status,r.estimate_atg)),0) AS held
 FROM (
  SELECT actual_atg,corrected_atg,status,estimate_atg FROM usage_requests
  WHERE w.end_at IS NOT NULL AND key_id=w.key_id AND accepted_at>=w.start_at AND accepted_at<LEAST(w.first_full_hour,w.end_at)
  UNION ALL
  SELECT actual_atg,corrected_atg,status,estimate_atg FROM usage_requests
  WHERE w.end_at IS NOT NULL AND key_id=w.key_id AND accepted_at>=GREATEST(w.first_full_hour,w.last_hour) AND accepted_at<w.end_at
 ) r
) edges`, string(raw)).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	totals := make(map[string]keyBudgetTotal, len(rows))
	for _, row := range rows {
		totals[row.KeyID] = row
	}
	return totals, nil
}
