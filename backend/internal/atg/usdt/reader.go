package usdt

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"golang.org/x/time/rate"
)

type Cursor struct {
	Expected []Observation // Check an observed TRON receipt even if its address index lags.
	Watch    bool          // Live, unpaid checkouts only. Never on review or proof retries.
	Started  time.Time
	Through  time.Time
	Block    uint64
	Recorded map[string]bool
	// Until bounds a historical TRON review. Retry targets a single unresolved
	// transaction or log, without advancing either wallet cursor.
	Until time.Time
	Retry *Proof
}

// Only recheck a recent window for index lag. A busy wallet reads the same
// window in batches until every transaction in it has a durable receipt.
const proofBatch = 8

func (c Cursor) Since() time.Time {
	from := c.Through.Add(-5 * time.Minute)
	if from.Before(c.Started) {
		return c.Started
	}
	return from
}

type Deposit struct {
	Reference string
	Amount    ledger.Decimal
	PaidAt    time.Time // Block time, only after finality and successful execution.
	Block     uint64
}

// A TRON receipt is read and committed as a unit; BSC logs are independent.
func ProofKey(provider, reference string) string {
	if provider == TRON && strings.Count(reference, ":") == 2 {
		return reference[:strings.LastIndexByte(reference, ':')]
	}
	return reference
}

type Proof struct {
	Reference string
	Block     uint64
	// Optional evidence to narrow the exposure of an incomplete proof.
	At     time.Time
	Amount ledger.Decimal
}

// An observation can suppress a second payment, but cannot enter the ledger.
type Observation struct {
	Reference string
	Amount    ledger.Decimal
	At        time.Time
}

type Page struct {
	Through  time.Time
	Block    uint64
	More     bool
	Partial  bool
	Backoff  bool
	Dropped  []string // Explicitly absent from the finalized chain after the observation window.
	Observed []Observation
	Deposits []Deposit
	Deferred []Proof
}

// A throttled or timed-out receipt must not discard the verified payments
// before it. Resume the unfinished page after a pause, skipping the proof
// that is now tracked independently.
func (p *Page) deferProof(ctx context.Context, proof Proof, err error) bool {
	p.Deferred = append(p.Deferred, proof)
	if errors.Is(err, ErrThrottled) || ctx.Err() != nil {
		p.Partial, p.Backoff = true, true
		return true
	}
	return false
}

type Reader struct {
	tronLimit *rate.Limiter
	tronKey   string
	bscURL    string
	http      *http.Client
}

func New(tronKey, bscURL string) *Reader {
	if bscURL == "" {
		bscURL = "https://bsc-rpc.publicnode.com"
	}
	// Anonymous TronGrid access allows 300 credits/second. An account
	// transfer page alone uses 200, so space requests across all wallets.
	var limit *rate.Limiter
	if tronKey == "" {
		limit = rate.NewLimiter(rate.Every(1100*time.Millisecond), 1)
	}
	return &Reader{tronLimit: limit, tronKey: tronKey, bscURL: bscURL, http: &http.Client{
		Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (r *Reader) Read(ctx context.Context, provider, address string, c Cursor) (Page, error) {
	a, ok := Address(provider, address)
	if !ok || c.Started.IsZero() {
		return Page{}, errors.New("USDT invalid scan scope")
	}
	var p Page
	var err error
	if provider == TRON {
		p, err = r.tron(ctx, a, c)
	} else {
		endpoint, e := url.Parse(r.bscURL)
		if e != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" || endpoint.User != nil {
			return Page{}, errors.New("USDT BSC requires an HTTPS RPC endpoint")
		}
		p, err = r.bsc(ctx, strings.ToLower(a[2:]), c)
	}
	if err == nil && c.Retry != nil && (len(p.Deferred) != 0 || len(p.Deposits) == 0) {
		return Page{}, errProof
	}
	// The provisional view is best-effort and must never stall the final
	// cursor, mark a log recorded, or replace a verified receipt.
	if err == nil && c.Watch && c.Retry == nil && c.Until.IsZero() && !p.Partial && !p.More && !p.Backoff {
		live, cancel := context.WithTimeout(ctx, 6*time.Second)
		defer cancel()
		if provider == TRON {
			p.Observed = r.pendingTRON(live, a, p.Through)
		} else {
			p.Observed = r.pendingBSC(live, strings.ToLower(a[2:]), p)
		}
	}
	return p, err
}

var errProof = errors.New("USDT invalid or incomplete chain data")
var errRange = errors.New("USDT node query range or result too large")
var ErrThrottled = errors.New("USDT node rate limit")

// Never forward secrets on redirects, log the URL (which may contain a node
// credential), accept truncated JSON, or follow remote pagination URLs.
func (r *Reader) request(ctx context.Context, endpoint string, tron bool, in, out any) error {
	var body io.Reader
	verb := http.MethodGet
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return errProof
		}
		body, verb = bytes.NewReader(raw), http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, verb, endpoint, body)
	if err != nil {
		return errProof
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if tron && r.tronKey != "" {
		req.Header.Set("TRON-PRO-API-KEY", r.tronKey)
	}
	if tron && r.tronLimit != nil {
		if err := r.tronLimit.Wait(ctx); err != nil {
			return errors.New("USDT TRON rate limit")
		}
	}
	resp, err := r.http.Do(req)
	if err != nil {
		return errors.New("USDT network request failed")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusRequestEntityTooLarge:
		return errRange
	case http.StatusTooManyRequests:
		return ErrThrottled
	}
	if resp.StatusCode != 200 {
		return fmt.Errorf("USDT node HTTP %d", resp.StatusCode)
	}
	const limit = 8 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if len(raw) > limit {
		return errRange
	}
	if err != nil || json.Unmarshal(raw, out) != nil {
		return errProof
	}
	return nil
}

func hexWord(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Both token contracts use the same Transfer(address,address,uint256) event.
// A BEP-20 wei is significant. Never round a 7th decimal to the quoted 6.
func eventAmount(topics []string, data, to string, decimals int) (ledger.Decimal, bool) {
	if len(topics) != 3 || topics[0] != transferTopic || !hexWord(topics[1]) ||
		topics[2] != strings.Repeat("0", 24)+to || topics[1] == topics[2] || !hexWord(data) {
		return ledger.Zero(), false
	}
	raw, _ := new(big.Int).SetString(data, 16)
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(decimals)), nil)
	amount, remainder := ledger.Quantize(new(big.Rat).SetFrac(raw, scale))
	return amount, remainder.Sign() == 0 && amount.Valid() && amount.Sign() > 0
}
