// Package modelpricing owns supplier cost estimates, reference data, and
// manually recorded actual costs.
package modelpricing

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	bifrost "github.com/maximhq/bifrost/core"
	"gorm.io/gorm/clause"
	"io"
	"io/fs"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/maximhq/bifrost/core/network"
	"github.com/maximhq/bifrost/framework/configstore"
	"github.com/maximhq/bifrost/framework/configstore/tables"
	"github.com/maximhq/bifrost/framework/modelcatalog/datasheet"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
)

//go:embed migrate/*.sql
var migrations embed.FS

const BifrostSourceURL = "https://getbifrost.ai/datasheet"

func Migrations() (string, fs.FS) { f, _ := fs.Sub(migrations, "migrate"); return "model_pricing", f }

var ErrInput = errors.New("invalid model pricing input")
var ErrVersion = errors.New("model pricing version conflict")
var ErrStatementExists = errors.New("subscription statement already registered")

type Settings struct {
	ID                  string     `json:"id"`
	Version             uint64     `json:"version"`
	SheetVersion        string     `json:"sheet_version"`
	LastSuccessAt       *time.Time `json:"last_success_at"`
	LastAttemptAt       *time.Time `json:"last_attempt_at"`
	LastError           string     `json:"last_error"`
	SyncRequested       bool       `json:"sync_requested"`
	SyncIntervalHours   int        `json:"sync_interval_hours"`
	SyncSettingsVersion uint64     `json:"sync_settings_version"`
}

func (Settings) TableName() string { return "model_pricing_settings" }

type Row struct {
	ID         string          `json:"id"`
	Provider   string          `json:"provider"`
	Model      string          `json:"model"`
	Mode       string          `json:"mode"`
	Definition json.RawMessage `json:"-" gorm:"type:jsonb"`
}

func (Row) TableName() string { return "model_pricing_rows" }

type Snapshot struct {
	Version    string                     `json:"version"`
	AcceptedAt time.Time                  `json:"accepted_at"`
	Rows       []tables.TableModelPricing `json:"rows"`
}
type ActualCost struct {
	ID                 string         `json:"id"`
	ProviderID         string         `json:"provider_id"`
	SupplierModelID    string         `json:"supplier_model_id"`
	StartsAt           time.Time      `json:"starts_at"`
	EndsAt             time.Time      `json:"ends_at"`
	Currency           string         `json:"currency"`
	Amount             ledger.Decimal `json:"amount"`
	Note               string         `json:"note"`
	SubscriptionKind   string         `json:"subscription_kind,omitempty"`
	StatementReference string         `json:"statement_reference,omitempty"`
	AccountCoverage    string         `json:"account_coverage,omitempty"`
	Version            uint64         `json:"version"`
	CreatedAt          time.Time      `json:"created_at"`
}

func (ActualCost) TableName() string { return "model_actual_costs" }

type Service struct {
	DB                *gorm.DB
	AllowTestLoopback bool
	// TestSourceURL is honored only by isolated integration test instances.
	TestSourceURL string
	// TestDirectorySourceURL is honored only by isolated integration test instances.
	TestDirectorySourceURL string
}

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	var out Settings
	e := s.DB.WithContext(ctx).First(&out, "id='platform'").Error
	return out, e
}
func (s *Service) RequestSync(ctx context.Context) error {
	return s.DB.WithContext(ctx).Model(&Settings{}).Where("id='platform'").Update("sync_requested", true).Error
}

func (s *Service) NextSyncAt(ctx context.Context) (time.Time, error) {
	cfg, err := s.Settings(ctx)
	return cfg.nextSyncAt(), err
}

// priceRows exposes only the two ConfigStore methods used by Bifrost's
// datasheet loader. It keeps TokenHub's storage independent of gateway settings.
type priceRows struct {
	configstore.ConfigStore
	rows []tables.TableModelPricing
}

func (p *priceRows) GetModelPrices(context.Context) ([]tables.TableModelPricing, error) {
	return p.rows, nil
}
func (p *priceRows) UpsertModelPricesBatch(_ context.Context, rows []tables.TableModelPricing, _ ...*gorm.DB) error {
	p.rows = rows
	return nil
}

func (s *Service) RunSync(ctx context.Context) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var locked bool
		if e := tx.Raw("SELECT pg_try_advisory_xact_lock(hashtextextended('model-pricing-sync',0))").Scan(&locked).Error; e != nil {
			return e
		}
		if !locked {
			return nil
		}
		var cfg Settings
		if e := tx.First(&cfg, "id='platform'").Error; e != nil {
			return e
		}
		now := time.Now().UTC()
		if !cfg.syncDue(now) {
			return nil
		}
		if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&cfg, "id='platform'").Error; e != nil {
			return e
		}
		if !cfg.syncDue(now) {
			return nil
		}
		source := BifrostSourceURL
		if s.AllowTestLoopback && s.TestSourceURL != "" {
			source = s.TestSourceURL
		}
		payload, e := s.fetch(ctx, source, true)
		digest := sha256.Sum256(payload)
		version := hex.EncodeToString(digest[:])
		var rows []tables.TableModelPricing
		if e == nil && version != cfg.SheetVersion {
			rows, e = parseSheet(ctx, payload)
		}
		if e != nil {
			// Keep the last good sheet. An unavailable feed must not erase prices or
			// make every process retry it once per request.
			return tx.Model(&Settings{}).Where("id='platform'").Updates(map[string]any{"last_attempt_at": now, "last_error": "价目同步失败，系统将自动重试。已有价目继续使用。", "sync_requested": false}).Error
		}
		if version == cfg.SheetVersion {
			return tx.Model(&Settings{}).Where("id='platform'").Updates(map[string]any{"last_attempt_at": now, "last_success_at": now, "last_error": "", "sync_requested": false}).Error
		}
		if e = tx.Exec("DELETE FROM model_pricing_rows").Error; e != nil {
			return e
		}
		saved := make([]Row, 0, len(rows))
		for _, r := range rows {
			raw, _ := json.Marshal(r)
			saved = append(saved, Row{ID: r.Provider + "|" + r.Model + "|" + string(r.Mode), Provider: r.Provider, Model: r.Model, Mode: string(r.Mode), Definition: raw})
		}
		if len(saved) == 0 {
			return ErrInput
		}
		if e = tx.CreateInBatches(saved, 200).Error; e != nil {
			return e
		}
		if e = tx.Model(&Settings{}).Where("id='platform'").Updates(map[string]any{"sheet_version": version, "last_attempt_at": now, "last_success_at": now, "last_error": "", "sync_requested": false}).Error; e != nil {
			return e
		}
		return tx.Model(&DirectorySettings{}).Where("id='platform'").UpdateColumn("price_projection_requested_version", gorm.Expr("price_projection_requested_version + 1")).Error
	})
}

func (s Settings) syncDue(now time.Time) bool {
	return !now.Before(s.nextSyncAt())
}

func (s Settings) nextSyncAt() time.Time {
	return nextModelReferenceSync(s.SyncRequested, s.LastSuccessAt, s.LastAttemptAt, s.LastError, s.SyncIntervalHours)
}

const modelReferenceRetryDelay = 5 * time.Minute

func nextModelReferenceSync(requested bool, lastSuccess, lastAttempt *time.Time, lastError string, intervalHours int) time.Time {
	if requested {
		return time.Time{}
	}
	var next time.Time
	if lastSuccess != nil && lastError == "" {
		next = lastSuccess.Add(time.Duration(max(intervalHours, 1)) * time.Hour)
	}
	if lastAttempt != nil {
		if retry := lastAttempt.Add(modelReferenceRetryDelay); retry.After(next) {
			next = retry
		}
	}
	return next
}
func parseSheet(ctx context.Context, raw []byte) ([]tables.TableModelPricing, error) {
	var entries map[string]json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || len(entries) == 0 || len(entries) > 100000 {
		return nil, ErrInput
	}
	f, e := os.CreateTemp("", "tokenhub-pricing-*.json")
	if e != nil {
		return nil, e
	}
	defer os.Remove(f.Name())
	if _, e = f.Write(raw); e != nil {
		f.Close()
		return nil, e
	}
	if e = f.Close(); e != nil {
		return nil, e
	}
	rows := &priceRows{}
	store := datasheet.New(rows, bifrost.NewNoOpLogger(), datasheet.Config{URL: "file://" + f.Name()})
	if e = store.SyncFromURL(ctx); e != nil {
		return nil, e
	}
	filtered := []tables.TableModelPricing{}
	for _, row := range rows.rows {
		if row.Provider == "" || row.Model == "" || row.Mode == "" {
			continue
		}
		encoded, _ := json.Marshal(row)
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(encoded, &fields)
		priced := false
		for key, value := range fields {
			if strings.Contains(key, "cost") && string(value) != "null" {
				priced = true
				break
			}
		}
		if priced {
			filtered = append(filtered, row)
		}
	}
	if len(filtered) == 0 {
		return nil, ErrInput
	}
	return filtered, nil
}
func (s *Service) fetch(ctx context.Context, source string, allowRedirects bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	u, e := url.Parse(source)
	if e != nil || u.User != nil || u.Hostname() == "" || (u.Scheme != "https" && !(s.AllowTestLoopback && u.Scheme == "http")) {
		return nil, ErrInput
	}
	transport := &http.Transport{DialContext: func(c context.Context, networkName, address string) (net.Conn, error) {
		host, port, e := net.SplitHostPort(address)
		if e != nil {
			return nil, e
		}
		ips, e := net.DefaultResolver.LookupIP(c, "ip", host)
		if e != nil {
			return nil, e
		}
		for _, ip := range ips {
			if !network.IsPublicIP(ip) && !(s.AllowTestLoopback && ip.IsLoopback()) {
				return nil, ErrInput
			}
		}
		for _, ip := range ips {
			conn, e := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(c, networkName, net.JoinHostPort(ip.String(), port))
			if e == nil {
				return conn, nil
			}
		}
		return nil, ErrInput
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if !allowRedirects || len(via) > 3 || r.URL.Scheme != "https" {
			return ErrInput
		}
		return nil
	}}
	req, e := http.NewRequestWithContext(ctx, "GET", source, nil)
	if e != nil {
		return nil, e
	}
	resp, e := client.Do(req)
	if e != nil {
		return nil, e
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, ErrInput
	}
	raw, e := io.ReadAll(io.LimitReader(resp.Body, 32<<20+1))
	if e != nil || len(raw) > 32<<20 {
		return nil, ErrInput
	}
	return raw, nil
}
func (s *Service) Rows(ctx context.Context, search string) ([]Row, error) {
	var rows []Row
	q := s.DB.WithContext(ctx).Order("provider,model,mode").Limit(100)
	if search != "" {
		q = q.Where("id ILIKE ? OR model ILIKE ? OR provider ILIKE ?", search, "%"+search+"%", "%"+search+"%")
	}
	e := q.Find(&rows).Error
	return rows, e
}
func (s *Service) Snapshot(ctx context.Context, provider, model string, at time.Time) (json.RawMessage, error) {
	key := modelruntime.CostModel{Provider: provider, Model: model}
	snapshots, e := s.Snapshots(ctx, s.DB, []modelruntime.CostModel{key}, at)
	return snapshots[key], e
}

// Snapshots reads all requested models from one price sheet using the caller's
// database handle. One statement keeps the version and rows consistent even
// inside a read-committed transaction while a price sheet refresh commits.
func (s *Service) Snapshots(ctx context.Context, db *gorm.DB, models []modelruntime.CostModel, at time.Time) (map[modelruntime.CostModel]json.RawMessage, error) {
	if len(models) == 0 {
		return nil, nil
	}
	requested, e := json.Marshal(models)
	if e != nil {
		return nil, e
	}
	var rows []struct {
		Provider, Model, SheetVersion string
		Definitions                   []byte
	}
	e = db.WithContext(ctx).Raw(`
WITH requested AS (
	SELECT DISTINCT provider, model
	FROM jsonb_to_recordset(?::jsonb) AS pairs(provider text, model text)
)
SELECT requested.provider, requested.model, settings.sheet_version,
	(SELECT jsonb_agg(prices.definition ORDER BY prices.id)
	 FROM model_pricing_rows prices
	 WHERE prices.provider=requested.provider AND prices.model=requested.model) AS definitions
FROM model_pricing_settings settings CROSS JOIN requested
WHERE settings.id='platform'`, string(requested)).Scan(&rows).Error
	if e != nil {
		return nil, e
	}
	if len(rows) == 0 {
		return nil, gorm.ErrRecordNotFound
	}
	snapshots := make(map[modelruntime.CostModel]json.RawMessage, len(rows))
	for _, row := range rows {
		snapshot := Snapshot{Version: row.SheetVersion, AcceptedAt: at}
		if row.Definitions != nil && json.Unmarshal(row.Definitions, &snapshot.Rows) != nil {
			return nil, ErrInput
		}
		raw, e := json.Marshal(snapshot)
		if e != nil {
			return nil, e
		}
		snapshots[modelruntime.CostModel{Provider: row.Provider, Model: row.Model}] = raw
	}
	return snapshots, nil
}
func validCurrency(currency string) bool {
	if len(currency) < 2 || len(currency) > 12 {
		return false
	}
	for _, c := range currency {
		if c < 'A' || c > 'Z' {
			return false
		}
	}
	return true
}

func (s *Service) SaveActual(ctx context.Context, in ActualCost, expected uint64) error {
	in.Currency = strings.ToUpper(strings.TrimSpace(in.Currency))
	in.Note = strings.TrimSpace(in.Note)
	if in.ProviderID == "" || in.StartsAt.IsZero() || !in.EndsAt.After(in.StartsAt) || !in.Amount.Valid() || in.Amount.Sign() < 0 || !validCurrency(in.Currency) || len(in.Note) > 2000 {
		return ErrInput
	}
	db := s.DB.WithContext(ctx)
	var previous ActualCost
	if expected > 0 {
		err := db.Select("provider_id", "supplier_model_id", "subscription_kind").Take(&previous, "id=? AND version=?", in.ID, expected).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrVersion
		}
		if err != nil {
			return err
		}
	}
	// A correction to the original bill keeps its recorded supplier attribution.
	in.SubscriptionKind = previous.SubscriptionKind
	if expected == 0 || in.ProviderID != previous.ProviderID || in.SupplierModelID != previous.SupplierModelID {
		var supplier struct{ SubscriptionKind string }
		if err := db.Table("tokenhub_provider_credentials").Select("subscription_kind").
			Where("provider_id=?", in.ProviderID).Take(&supplier).Error; errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrInput
		} else if err != nil {
			return err
		}
		in.SubscriptionKind = supplier.SubscriptionKind
		if in.SupplierModelID != "" {
			var count int64
			if err := db.Table("tokenhub_supplier_models").Where("id=? AND provider_id=?", in.SupplierModelID, in.ProviderID).Count(&count).Error; err != nil {
				return err
			}
			if count == 0 {
				return ErrInput
			}
		}
	}
	in.StatementReference = strings.TrimSpace(in.StatementReference)
	in.AccountCoverage = strings.TrimSpace(in.AccountCoverage)
	if in.SubscriptionKind != "" {
		if in.SupplierModelID != "" || in.StatementReference == "" || len([]rune(in.StatementReference)) > 160 || len([]rune(in.AccountCoverage)) > 500 {
			return ErrInput
		}
	} else if in.StatementReference != "" || in.AccountCoverage != "" {
		return ErrInput
	}
	in.Version = expected + 1
	if expected == 0 {
		if in.ID == "" {
			in.ID = uuid.NewString()
		}
		// Registration time belongs to the database. The statement's service
		// period is supplied separately and must not backdate financial reports.
		if e := db.Raw("SELECT clock_timestamp()").Scan(&in.CreatedAt).Error; e != nil {
			return e
		}
		return actualCostError(db.Create(&in).Error)
	}
	r := db.Model(&ActualCost{}).Where("id=? AND version=?", in.ID, expected).
		Updates(map[string]any{
			"provider_id": in.ProviderID, "supplier_model_id": in.SupplierModelID,
			"starts_at": in.StartsAt, "ends_at": in.EndsAt, "currency": in.Currency, "amount": in.Amount,
			"note": in.Note, "version": in.Version, "subscription_kind": in.SubscriptionKind,
			"statement_reference": in.StatementReference, "account_coverage": in.AccountCoverage,
		})
	if r.Error != nil {
		return actualCostError(r.Error)
	}
	if r.RowsAffected != 1 {
		return ErrVersion
	}
	return nil
}

func actualCostError(err error) error {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && pg.ConstraintName == "model_actual_cost_unique_subscription_statement" {
		return ErrStatementExists
	}
	return err
}
func (s *Service) Actuals(ctx context.Context, id string) ([]ActualCost, error) {
	return s.ActualsPage(ctx, ActualCostFilter{ID: id, Limit: 100})
}

type ActualCostFilter struct {
	ID, Currency, Supplier, Kind string
	From, To, Before             time.Time
	RegisteredBefore             time.Time
	ServicePeriod                bool
	BeforeID                     string
	Limit                        int
}

func (s *Service) ActualsPage(ctx context.Context, filter ActualCostFilter) ([]ActualCost, error) {
	var out []ActualCost
	q := s.DB.WithContext(ctx).Order("created_at DESC,id DESC").Limit(filter.Limit)
	if filter.ID != "" {
		q = q.Where("id=?", filter.ID)
	}
	if filter.Currency != "" {
		q = q.Where("currency=?", filter.Currency)
	}
	if filter.Supplier != "" {
		q = q.Where("provider_id=?", filter.Supplier)
	}
	switch filter.Kind {
	case "", "all":
	case "api-billed":
		q = q.Where("subscription_kind=''")
	case "subscription-billed":
		q = q.Where("subscription_kind<>''")
	default:
		return nil, ErrInput
	}
	if filter.ServicePeriod {
		q = q.Where("ends_at>? AND starts_at<?", filter.From, filter.To)
	} else {
		if !filter.From.IsZero() {
			q = q.Where("created_at>=?", filter.From)
		}
		if !filter.To.IsZero() {
			q = q.Where("created_at<?", filter.To)
		}
	}
	if !filter.RegisteredBefore.IsZero() {
		q = q.Where("created_at<?", filter.RegisteredBefore)
	}
	if filter.BeforeID != "" {
		q = q.Where("(created_at,id)<(?,?)", filter.Before, filter.BeforeID)
	}
	e := q.Find(&out).Error
	return out, e
}

type SubscriptionStatement struct {
	ID                 string         `json:"id"`
	ProviderID         string         `json:"-"`
	StatementReference string         `json:"statement_reference"`
	Currency           string         `json:"currency"`
	Amount             ledger.Decimal `json:"amount"`
}

func (s *Service) LatestSubscriptionStatements(ctx context.Context) (map[string]SubscriptionStatement, error) {
	var rows []SubscriptionStatement
	err := s.DB.WithContext(ctx).Model(&ActualCost{}).
		Select("DISTINCT ON (provider_id) id,provider_id,statement_reference,currency,amount").
		Where("subscription_kind<>''").Order("provider_id,created_at DESC,id DESC").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]SubscriptionStatement, len(rows))
	for _, row := range rows {
		out[row.ProviderID] = row
	}
	return out, nil
}

func rowStore(ctx context.Context, snapshot Snapshot) (*datasheet.Store, error) {
	p := &priceRows{rows: snapshot.Rows}
	store := datasheet.New(p, bifrost.NewNoOpLogger(), datasheet.Config{})
	if e := store.LoadFromDB(ctx); e != nil {
		return nil, e
	}
	return store, nil
}
func nonnegative(value float64) *string {
	if value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
		return nil
	}
	raw := strconv.FormatFloat(value, 'f', -1, 64)
	if len(raw) > 100 {
		return nil
	}
	if n, ok := new(big.Rat).SetString(raw); !ok || n.Sign() < 0 {
		return nil
	}
	return &raw
}
