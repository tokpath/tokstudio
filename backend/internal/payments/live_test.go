package payments

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMarketQuotesUseSourceClockAndNeverSubstituteDailyRates(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 37, 00, 0, time.UTC)
	var count atomic.Int32
	var reply atomic.Value
	reply.Store(fmt.Sprintf(`{"symbol":"USD/CNY","rate":7.21,"timestamp":%d}`, now.Unix()))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/exchange_rate" || r.Header.Get("Authorization") != "apikey synthetic" || r.URL.Query().Get("symbol") != "USD/CNY" || r.URL.Query().Has("apikey") {
			t.Error("wrong quote request")
		}
		count.Add(1)
		fmt.Fprint(w, reply.Load())
	}))
	defer server.Close()
	svc := NewLiveRates("synthetic", NewTransport(true))
	svc.now = func() time.Time { return now }
	svc.endpoint = server.URL
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			q, e := svc.LatestRate(t.Context(), "CNY")
			if e != nil || q.Source != "Twelve Data" || q.Rate.String() != "7.21" || !q.FetchedAt.Equal(now) || !q.QuotedAt.Equal(now) {
				t.Error(q, e)
			}
		})
	}
	wg.Wait()
	now = now.Add(59 * time.Second)
	if _, e := svc.LatestRate(t.Context(), "CNY"); e != nil || count.Load() != 1 {
		t.Fatal(e, count.Load())
	}
	now = now.Add(time.Second)
	if _, e := svc.LatestRate(t.Context(), "CNY"); e == nil || count.Load() != 2 {
		t.Fatal("at 60s the cached quote or old upstream value was reused")
	}
	for _, payload := range []string{
		`{"symbol":"USD/CNY","rate":7.21,"date":"2026-12-14"}`,
		fmt.Sprintf(`{"symbol":"USD/JPY","rate":7.21,"timestamp":%d}`, now.Unix()),
		fmt.Sprintf(`{"symbol":"USD/CNY","rate":0,"timestamp":%d}`, now.Unix()),
		fmt.Sprintf(`{"symbol":"USD/CNY","rate":7,"timestamp":%d}`, now.Unix()+120),
	} {
		reply.Store(payload)
		if _, err := svc.LatestRate(t.Context(), "CNY"); err == nil {
			t.Fatal("invalid quote used", payload)
		}
	}
	reply.Store(fmt.Sprintf(`{"symbol":"USD/CNY","rate":"7.23","timestamp":%d}`, now.Unix()-40))
	if q, err := svc.LatestRate(t.Context(), "CNY"); err != nil || q.Rate.String() != "7.23" {
		t.Fatal(err, q)
	}
	now = now.Add(20 * time.Second)
	if _, err := svc.LatestRate(t.Context(), "CNY"); err == nil {
		t.Fatal("quote time ignored")
	}
	t.Log("8 simultaneous CNY reads and +59 s shared one fetch, +60 s invalidated, stale/daily/wrong symbol rejected")
}
