package payments

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/platform/db/dbtest"
)

func TestRateDateAndFetchTimeAreIndependent(t *testing.T) {
	now := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	r := MarketRate{Source: ReferenceSource, Currency: "JPY", Rate: ledger.FromInt64(150),
		QuotedAt: now.Truncate(24*time.Hour).AddDate(0, 0, -3), FetchedAt: now}
	if !r.UsableAt("JPY", now) || r.UsableAt("CNY", now) || r.UsableAt("JPY", now.Add(24*time.Hour)) {
		t.Fatal("Friday reference must work on Monday with a recent fetch for the right currency")
	}
	r.QuotedAt = now.Add(-7 * 24 * time.Hour)
	if r.UsableAt("JPY", now) {
		t.Fatal("a fresh fetch revived an expired reference")
	}
	r.Source, r.QuotedAt = "provider", now.Add(-time.Minute)
	if r.UsableAt("JPY", now) {
		t.Fatal("daily quote rules leaked into an online channel")
	}
	r.QuotedAt = now.Add(6 * time.Second)
	if r.UsableAt("JPY", now) {
		t.Fatal("future quote")
	}
}

func TestFrankfurterSharedCacheAndOutage(t *testing.T) {
	ctx, db := t.Context(), dbtest.New(t)
	for _, file := range []string{"zzzzzz_payment_quotes.sql", "zzzzzzzzzzz_fx_refresh_interval.sql"} {
		sql, err := migrationFS.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Exec(string(sql)).Error; err != nil {
			t.Fatal(err)
		}
	}
	var calls atomic.Int32
	var response atomic.Value
	abandoned, cancel := context.WithCancel(ctx)
	defer cancel()
	release := make(chan struct{})
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -2)
	response.Store(fmt.Sprintf(`{"base":"USD","quote":"CNY","rate":7.18,"date":"%s"}`, day.Format(time.DateOnly)))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.RequestURI() != "/v2/rate/usd/cny" || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected reference request %s %s", r.Method, r.URL.Path)
		}
		if calls.Add(1) == 1 {
			cancel()
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		if raw := response.Load().(string); raw != "" {
			fmt.Fprint(w, raw)
		} else {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer server.Close()
	s := &Service{DB: db, FXBaseURL: server.URL, FXTransport: NewTransport(true)}
	_, err := s.LatestRate(abandoned, "CNY")
	close(release)
	if !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled preview", err)
	}
	var batch sync.WaitGroup
	for range 8 {
		batch.Go(func() {
			r, err := s.LatestRate(ctx, "CNY")
			if err != nil || r.Rate.String() != "7.18" || r.Source != ReferenceSource || !r.QuotedAt.Equal(day) ||
				!r.FetchedAt.After(day) || !r.UsableAt("CNY", time.Now()) {
				t.Errorf("reference %+v: %v", r, err)
			}
		})
	}
	batch.Wait()
	// A second service and a catalog transaction must also see the DB cache.
	s = s.WithDB(db)
	r, err := s.LatestRate(ctx, "CNY")
	catalog, catErr := s.ReferenceExchangeRate(ctx, "USD", "CNY", true)
	if err != nil || catErr != nil || r.Rate.String() != "7.18" || r.Rate.Cmp(catalog) != 0 || calls.Load() != 1 {
		t.Fatal(r, err, catErr, calls.Load())
	}
	exec := func(query string) {
		t.Helper()
		if err := db.Exec(query).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE payments_fx_rates SET attempted_at=now()-interval '2 hours',fetched_at=now()-interval '2 hours'")
	response.Store("")
	stale, err := s.LatestRate(ctx, "CNY")
	if err != nil || stale.Rate.String() != "7.18" || !stale.QuotedAt.Equal(day) || time.Since(stale.FetchedAt) < time.Hour || calls.Load() != 2 {
		t.Fatal("previous valid quote lost or re-dated on outage", stale, err)
	}
	exec("UPDATE payments_fx_rates SET fetched_at=now()-interval '25 hours'")
	for _, raw := range []string{"", `{"base":"USD","quote":"CNY","rate":1,"date":"2000-01-01"}`,
		`{"base":"USD","quote":"CNY","rate":1,"date":"2999-01-01"}`,
		fmt.Sprintf(`{"base":"EUR","quote":"CNY","rate":7.1,"date":"%s"}`, day.Format(time.DateOnly)),
		fmt.Sprintf(`{"base":"USD","quote":"JPY","rate":150,"date":"%s"}`, day.Format(time.DateOnly)),
		fmt.Sprintf(`{"base":"USD","quote":"CNY","rate":0,"date":"%s"}`, day.Format(time.DateOnly))} {
		response.Store(raw)
		if _, err := s.LatestRate(ctx, "CNY"); !errors.Is(err, ErrQuoteUnavailable) {
			t.Fatal("stale or invalid quote accepted", raw, err)
		}
	}
	response.Store(fmt.Sprintf(`{"base":"USD","quote":"CNY","rate":7.23,"date":"%s"}`, time.Now().UTC().Format(time.DateOnly)))
	if recovery, err := s.LatestRate(ctx, "CNY"); err != nil || recovery.Rate.String() != "7.23" {
		t.Fatal("recovery", recovery, err)
	}
	exec("UPDATE payments_fx_settings SET enabled=false")
	if _, err := s.LatestRate(ctx, "CNY"); !errors.Is(err, ErrQuoteUnavailable) {
		t.Fatal("disabled quotes still active")
	}
}
