package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"golang.org/x/sync/singleflight"
	"golang.org/x/text/currency"
	"gorm.io/gorm"
)

var ErrQuoteUnavailable = errors.New("payment currency quote unavailable")

// Service shares the persistent Frankfurter cache between catalog imports,
// offline sales, sale previews and commission payouts.
type Service struct {
	DB          *gorm.DB
	FXTransport *Transport
	FXBaseURL   string
	quotes      singleflight.Group
}

func (s *Service) WithDB(db *gorm.DB) *Service {
	return &Service{DB: db, FXTransport: s.FXTransport, FXBaseURL: s.FXBaseURL}
}

const ReferenceSource = "Frankfurter"

type MarketRate struct {
	Source, Currency    string
	Rate                ledger.Decimal
	QuotedAt, FetchedAt time.Time
}

// A reference is dated by the publisher's UTC day. Re-reading the same
// holiday close must never turn it into a new intraday price.
func (r MarketRate) UsableAt(currency string, now time.Time) bool {
	if r.Source == "" || r.Currency != currency || !r.Rate.Valid() || r.Rate.Sign() <= 0 ||
		r.FetchedAt.After(now) || r.QuotedAt.After(r.FetchedAt.Add(5*time.Second)) {
		return false
	}
	if r.Source == ReferenceSource {
		return now.Sub(r.FetchedAt) < 24*time.Hour && now.Sub(r.QuotedAt) < 7*24*time.Hour
	}
	return now.Sub(r.FetchedAt) < time.Minute && now.Sub(r.QuotedAt) < time.Minute
}

// LatestRate returns quote currency units per USD. A burst of simultaneous
// previews shares one lookup. Only the reference, never a customer's offer,
// is shared. Catalog reads inside a transaction keep their own DB handle.
func (s *Service) LatestRate(ctx context.Context, quote string) (MarketRate, error) {
	if _, ok := fiatMinorDigits(quote); !ok || quote == "USD" || s == nil || s.DB == nil {
		return MarketRate{}, ErrQuoteUnavailable
	}
	if err := ctx.Err(); err != nil {
		return MarketRate{}, err
	}
	// Editing the quantity cancels a browser preview. Its replacement and
	// other customers can still use the same bounded reference lookup.
	result := s.quotes.DoChan(quote, func() (any, error) {
		lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
		defer cancel()
		row, err := s.referenceRate(lookup, "USD", quote)
		return row.marketRate(), err
	})
	select {
	case <-ctx.Done():
		return MarketRate{}, ctx.Err()
	case r := <-result:
		if r.Err != nil {
			return MarketRate{}, r.Err
		}
		return r.Val.(MarketRate), nil
	}
}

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
	return r.marketRate().UsableAt(r.QuoteCurrency, now)
}

func (r fxRateRow) marketRate() MarketRate {
	return MarketRate{Source: ReferenceSource, Currency: r.QuoteCurrency, Rate: r.Rate,
		QuotedAt: r.RateDate.UTC(), FetchedAt: r.FetchedAt.UTC()}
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
		rate, err := s.referenceRate(ctx, base, quote)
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

func (s *Service) referenceRate(ctx context.Context, base, quote string) (fxRateRow, error) {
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
	if usable && now.Sub(cached.AttemptedAt) < time.Duration(settings.RefreshIntervalHours)*time.Hour {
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
	now = time.Now().UTC()
	row := fxRateRow{BaseCurrency: base, QuoteCurrency: quote, Rate: rate, RateDate: date, FetchedAt: now, AttemptedAt: now}
	if err == nil && (!strings.EqualFold(result.Base, base) || !strings.EqualFold(result.Quote, quote) ||
		date.After(now.Truncate(24*time.Hour)) || !row.usableAt(now) || usable && date.Before(cached.RateDate)) {
		err = ErrQuoteUnavailable
	}
	if err != nil {
		_ = s.DB.WithContext(ctx).Table("payments_fx_settings").Where("id=true").Updates(map[string]any{"last_attempt_at": now, "error_code": "source_unavailable"}).Error
		if cached.Rate.Sign() > 0 {
			_ = s.DB.WithContext(ctx).Table("payments_fx_rates").Where("base_currency=? AND quote_currency=?", base, quote).Updates(map[string]any{"attempted_at": now, "error_code": "source_unavailable"}).Error
		}
		if cached.usableAt(now) {
			return cached, nil
		}
		return cached, ErrQuoteUnavailable
	}
	err = s.DB.WithContext(ctx).Exec("INSERT INTO payments_fx_rates(base_currency,quote_currency,rate,rate_date,fetched_at,attempted_at) VALUES(?,?,?,?,?,?) ON CONFLICT(base_currency,quote_currency) DO UPDATE SET rate=excluded.rate,rate_date=excluded.rate_date,fetched_at=excluded.fetched_at,attempted_at=excluded.attempted_at,error_code=''", base, quote, rate, date, now, now).Error
	if err == nil {
		err = s.DB.WithContext(ctx).Table("payments_fx_settings").Where("id=true").Updates(map[string]any{"last_attempt_at": now, "error_code": ""}).Error
	}
	return row, err
}

func fiatMinorDigits(code string) (uint8, bool) {
	unit, err := currency.ParseISO(code)
	if err != nil || code == "XXX" || code == "XTS" {
		return 0, false
	}
	scale, _ := currency.Standard.Rounding(unit)
	return uint8(scale), scale >= 0 && scale <= 18
}
