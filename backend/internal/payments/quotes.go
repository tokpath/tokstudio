package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"golang.org/x/text/currency"
	"gorm.io/gorm"
)

var ErrQuoteUnavailable = errors.New("payment currency quote unavailable")

// PaymentQuote prices one payment. It never rewrites asset balances, upstream
// costs, or accounting currency. The original receipt remains original money.
type Service struct {
	DB          *gorm.DB
	FXTransport *Transport
	FXBaseURL   string
}

func (s Service) WithDB(db *gorm.DB) *Service { s.DB = db; return &s }

type FXSettings struct {
	Enabled              bool
	RefreshIntervalHours int
}

func (s *Service) FXSettings(ctx context.Context) (FXSettings, error) {
	var out FXSettings
	err := s.DB.WithContext(ctx).Table("payments_fx_settings").Where("id=true").Take(&out).Error
	return out, err
}

type fxRateRow struct {
	BaseCurrency, QuoteCurrency      string
	Rate                             ledger.Decimal
	RateDate, FetchedAt, AttemptedAt time.Time
	ErrorCode                        string
}

func (r fxRateRow) usableAt(now time.Time) bool {
	return r.Rate.Sign() > 0 && now.Sub(r.FetchedAt) < 24*time.Hour && now.Sub(r.RateDate) < 7*24*time.Hour
}

// LatestRate is used at checkout and withdrawal only. A successful source
// response can be shared for 60 seconds. When refresh fails a stale reference
// rate must not become a new customer commitment.
func (s *Service) LatestRate(ctx context.Context, quote string) (ledger.Decimal, time.Time, error) {
	if _, ok := fiatMinorDigits(quote); !ok {
		return ledger.Zero(), time.Time{}, ErrQuoteUnavailable
	}
	if quote == "USD" {
		return ledger.FromInt64(1), time.Now().UTC().Truncate(24 * time.Hour), nil
	}
	rate, err := s.referenceRate(ctx, "USD", quote, true)
	if err != nil || !rate.usableAt(time.Now().UTC()) || time.Since(rate.FetchedAt) > time.Minute {
		return ledger.Zero(), time.Time{}, ErrQuoteUnavailable
	}
	return rate.Rate, rate.RateDate, nil
}

// ReferenceExchangeRate reads a market quote without creating a payment
// intent. Catalog commands use only cached evidence while holding DB locks.
func (s *Service) ReferenceExchangeRate(ctx context.Context, base, quote string, cachedOnly bool) (ledger.Decimal, error) {
	if _, ok := fiatMinorDigits(base); !ok {
		return ledger.Zero(), ErrQuoteUnavailable
	}
	if _, ok := fiatMinorDigits(quote); !ok {
		return ledger.Zero(), ErrQuoteUnavailable
	}
	if base == quote {
		return ledger.FromInt64(1), nil
	}
	if !cachedOnly {
		rate, err := s.referenceRate(ctx, base, quote, false)
		return rate.Rate, err
	}
	settings, err := s.FXSettings(ctx)
	if err != nil {
		return ledger.Zero(), err
	}
	if !settings.Enabled {
		return ledger.Zero(), ErrQuoteUnavailable
	}
	var cached fxRateRow
	if err := s.DB.WithContext(ctx).Table("payments_fx_rates").Where("base_currency=? AND quote_currency=?", base, quote).Limit(1).Find(&cached).Error; err != nil {
		return ledger.Zero(), err
	}
	if !cached.usableAt(time.Now().UTC()) {
		return ledger.Zero(), ErrQuoteUnavailable
	}
	return cached.Rate, nil
}

func (s *Service) referenceRate(ctx context.Context, base, quote string, force bool) (fxRateRow, error) {
	settings, err := s.FXSettings(ctx)
	if err != nil {
		return fxRateRow{}, err
	}
	if !settings.Enabled {
		return fxRateRow{}, ErrQuoteUnavailable
	}
	var cached fxRateRow
	if err = s.DB.WithContext(ctx).Table("payments_fx_rates").Where("base_currency=? AND quote_currency=?", base, quote).Limit(1).Find(&cached).Error; err != nil {
		return cached, err
	}
	now := time.Now().UTC()
	usable := cached.usableAt(now)
	if usable && (force && now.Sub(cached.FetchedAt) < time.Minute || !force && now.Sub(cached.AttemptedAt) < time.Duration(settings.RefreshIntervalHours)*time.Hour) {
		return cached, nil
	}
	if s.FXTransport == nil {
		return cached, ErrQuoteUnavailable
	}
	endpoint, err := s.FXTransport.endpoint(s.FXBaseURL, "https://api.frankfurter.dev")
	if err != nil {
		return cached, err
	}
	callCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, _, err := s.FXTransport.do(callCtx, http.MethodGet, endpoint+"/v2/rate/"+strings.ToLower(base)+"/"+strings.ToLower(quote), nil, http.Header{"Accept": []string{"application/json"}})
	var result struct {
		Base  string      `json:"base"`
		Quote string      `json:"quote"`
		Date  string      `json:"date"`
		Rate  json.Number `json:"rate"`
	}
	if err == nil {
		err = json.Unmarshal(raw, &result)
	}
	var rate ledger.Decimal
	var date time.Time
	if err == nil {
		rate, err = ledger.ParseDecimal(result.Rate.String())
	}
	if err == nil {
		date, err = time.Parse("2006-01-02", result.Date)
	}
	if err == nil && (!strings.EqualFold(result.Base, base) || !strings.EqualFold(result.Quote, quote) || rate.Sign() <= 0 || date.After(now.Truncate(24*time.Hour)) || now.Sub(date) >= 7*24*time.Hour) {
		err = ErrQuoteUnavailable
	}
	if err != nil {
		_ = s.DB.WithContext(context.WithoutCancel(ctx)).Table("payments_fx_settings").Where("id=true").Updates(map[string]any{"last_attempt_at": now, "error_code": "source_unavailable"}).Error
		if cached.Rate.Sign() > 0 {
			_ = s.DB.WithContext(context.WithoutCancel(ctx)).Table("payments_fx_rates").Where("base_currency=? AND quote_currency=?", base, quote).Updates(map[string]any{"attempted_at": now, "error_code": "source_unavailable"}).Error
		}
		if usable {
			return cached, nil
		}
		return cached, ErrQuoteUnavailable
	}
	row := fxRateRow{BaseCurrency: base, QuoteCurrency: quote, Rate: rate, RateDate: date, FetchedAt: now, AttemptedAt: now}
	err = s.DB.WithContext(ctx).Exec("INSERT INTO payments_fx_rates(base_currency,quote_currency,rate,rate_date,fetched_at,attempted_at) VALUES(?,?,?,?,?,?) ON CONFLICT(base_currency,quote_currency) DO UPDATE SET rate=excluded.rate,rate_date=excluded.rate_date,fetched_at=excluded.fetched_at,attempted_at=excluded.attempted_at,error_code=''", base, quote, rate, date, now, now).Error
	if err == nil {
		err = s.DB.WithContext(ctx).Table("payments_fx_settings").Where("id=true").Updates(map[string]any{"last_attempt_at": now, "error_code": ""}).Error
	}
	return row, err
}

// Refresh only currency pairs already used by the service. No background
// Internet dependency is introduced for native-currency installations.
func fiatMinorDigits(code string) (uint8, bool) {
	unit, err := currency.ParseISO(code)
	if err != nil || code == "XXX" || code == "XTS" {
		return 0, false
	}
	scale, _ := currency.Standard.Rounding(unit)
	return uint8(scale), scale >= 0 && scale <= 18
}
