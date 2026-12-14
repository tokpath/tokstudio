package payments

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
)

// LiveRates is deliberately separate from the daily catalog references.
// Only signed purchase quotes and withdrawal terms persist exchange rates.
type LiveRates struct {
	transport       *Transport
	token, endpoint string
	now             func() time.Time
	pairs           sync.Map
}
type MarketRate struct {
	Source              string
	Rate                ledger.Decimal
	QuotedAt, FetchedAt time.Time
}
type pairQuote struct {
	sync.Mutex
	value MarketRate
}

func NewLiveRates(token string, transport *Transport) *LiveRates {
	return &LiveRates{token: strings.TrimSpace(token), transport: transport, now: time.Now}
}

func (r MarketRate) Fresh(now time.Time) bool {
	return r.Source != "" && r.Rate.Valid() && r.Rate.Sign() > 0 &&
		!r.QuotedAt.After(r.FetchedAt.Add(5*time.Second)) && !r.FetchedAt.After(now) &&
		now.Sub(r.FetchedAt) < time.Minute && now.Sub(r.QuotedAt) < time.Minute
}

// LatestRate obtains quote-currency units per USD. A cache entry expires
// against both clocks. Fetching stale data never extends its validity.
func (l *LiveRates) LatestRate(ctx context.Context, quote string) (MarketRate, error) {
	if _, ok := fiatMinorDigits(quote); !ok || quote == "USD" || l == nil || l.transport == nil || l.token == "" {
		return MarketRate{}, ErrQuoteUnavailable
	}
	endpoint, err := l.transport.endpoint(l.endpoint, "https://api.twelvedata.com")
	if err != nil {
		return MarketRate{}, ErrQuoteUnavailable
	}
	v, _ := l.pairs.LoadOrStore(quote, &pairQuote{})
	pair := v.(*pairQuote)
	pair.Lock()
	defer pair.Unlock()
	if ctx.Err() != nil {
		return MarketRate{}, ctx.Err()
	}
	if pair.value.Fresh(l.now()) {
		return pair.value, nil
	}
	symbol := "USD/" + quote
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	data, _, err := l.transport.do(ctx, http.MethodGet, endpoint+"/exchange_rate?symbol="+url.QueryEscape(symbol), nil,
		http.Header{"Authorization": []string{"apikey " + l.token}, "Accept": []string{"application/json"}})
	if err != nil {
		return MarketRate{}, ErrQuoteUnavailable
	}
	var result struct {
		Symbol    string      `json:"symbol"`
		Rate      json.Number `json:"rate"`
		Timestamp int64       `json:"timestamp"`
	}
	if json.Unmarshal(data, &result) != nil || result.Symbol != symbol || result.Timestamp <= 0 {
		return MarketRate{}, ErrQuoteUnavailable
	}
	rate, err := ledger.ParseDecimal(result.Rate.String())
	if err != nil {
		return MarketRate{}, ErrQuoteUnavailable
	}
	now := l.now().UTC()
	out := MarketRate{Source: "Twelve Data", Rate: rate, QuotedAt: time.Unix(result.Timestamp, 0).UTC(), FetchedAt: now}
	if !out.Fresh(now) {
		return MarketRate{}, ErrQuoteUnavailable
	}
	pair.value = out
	return out, nil
}
