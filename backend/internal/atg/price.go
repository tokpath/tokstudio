package atg

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	"golang.org/x/text/currency"
	"gorm.io/gorm"
)

type Rates interface {
	// LatestRate returns the number of quote currency units per USD.
	LatestRate(ctx context.Context, quote string) (payments.MarketRate, error)
}
type Conversion struct {
	Currency   string    `json:"currency"`
	Rate       Amount    `json:"rate"`
	RateDate   time.Time `json:"rate_date"`
	RateSource string    `json:"rate_source"`
	FetchedAt  time.Time `json:"fetched_at"`
}

func currencyCode(in string) string {
	code := strings.ToUpper(strings.TrimSpace(in))
	if code == "USDT" || code == "USDC" {
		return code
	}
	if len(code) != 3 || code == "XXX" || code == "XTS" {
		return ""
	}
	if _, err := currency.ParseISO(code); err != nil {
		return ""
	}
	return code
}
func minor(code string) int {
	if code == "USDT" || code == "USDC" {
		return 6
	}
	c, _ := currency.ParseISO(code)
	n, _ := currency.Standard.Rounding(c)
	return n
}
func (s *Service) conversion(ctx context.Context, code, operator string, method PaymentMethod) (Conversion, error) {
	code = currencyCode(code)
	if code == "" {
		return Conversion{}, ErrInvalid
	}
	if code == "USD" || code == "USDT" && (usdt.Supported(method.Provider) || operator == "") {
		now := time.Now().UTC()
		return Conversion{Currency: code, Rate: ledger.FromInt64(1), RateDate: now, RateSource: code, FetchedAt: now}, nil
	}
	if code == "USDT" || code == "USDC" {
		return Conversion{}, ErrRate
	}
	if method.Provider != "" && method.Provider != Offline {
		if quote := s.Gateways[method.Provider].ExchangeRate; quote != nil {
			call, cancel := context.WithTimeout(ctx, 4*time.Second)
			rate, err := quote(call, operator, method.ID, code)
			cancel()
			if err == nil && rate.UsableAt(code, time.Now().UTC()) {
				return conversionFrom(rate), nil
			}
		}
	}
	if s.Rates == nil {
		return Conversion{}, ErrRate
	}
	rate, err := s.Rates.LatestRate(ctx, code)
	if err != nil || !rate.UsableAt(code, time.Now().UTC()) {
		return Conversion{}, ErrRate
	}
	return conversionFrom(rate), nil
}

func conversionFrom(rate payments.MarketRate) Conversion {
	return Conversion{Currency: rate.Currency, Rate: rate.Rate, RateDate: rate.QuotedAt.UTC(), RateSource: rate.Source, FetchedAt: rate.FetchedAt.UTC()}
}

func quant(n *big.Rat) Amount    { v, _ := ledger.Quantize(n); return v }
func product(x, y Amount) Amount { return quant(new(big.Rat).Mul(x.Rat(), y.Rat())) }
func fiat(n *big.Rat, code string, up bool) Amount {
	units := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(minor(code))), nil)
	scaled := new(big.Rat).Mul(n, new(big.Rat).SetInt(units))
	q, rem := new(big.Int).QuoRem(scaled.Num(), scaled.Denom(), new(big.Int))
	if up && rem.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	return quant(new(big.Rat).SetFrac(q, units))
}
func (c Conversion) payment(atg *big.Rat, up bool) Amount {
	return fiat(new(big.Rat).Quo(new(big.Rat).Mul(atg, c.Rate.Rat()), big.NewRat(PerUSD, 1)), c.Currency, up)
}
func (c Conversion) equivalent(amount Amount) *big.Rat {
	return new(big.Rat).Quo(new(big.Rat).Mul(amount.Rat(), big.NewRat(PerUSD, 1)), c.Rate.Rat())
}

// A tier starts only above AfterATG. Rate 0.9 charges 90% for the portion of
// this single order in that tier. The implicit first rate is always 1.
type Tier struct {
	AfterATG Amount `json:"after_atg"`
	Rate     Amount `json:"rate"`
}
type Settings struct {
	OperatorID        string          `json:"operator_id" gorm:"primaryKey"`
	Tiers             []Tier          `json:"tiers" gorm:"type:jsonb;serializer:json"`
	Currencies        []string        `json:"currencies" gorm:"type:jsonb;serializer:json"`
	Methods           []PaymentMethod `json:"methods" gorm:"type:jsonb;serializer:json"`
	WithdrawalMinimum Amount          `json:"withdrawal_minimum"`
	Version           int64           `json:"version"`
	UpdatedBy         string          `json:"-"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

func (Settings) TableName() string { return "atg_settings" }
func validateTiers(tiers []Tier) bool {
	if len(tiers) > 32 {
		return false
	}
	before, rate := ledger.Zero(), ledger.FromInt64(1)
	for _, tier := range tiers {
		if !positive(tier.AfterATG) || tier.AfterATG.Cmp(before) <= 0 || !positive(tier.Rate) || tier.Rate.Cmp(rate) >= 0 {
			return false
		}
		before, rate = tier.AfterATG, tier.Rate
	}
	return true
}
func (s *Service) Settings(ctx context.Context, tx *gorm.DB, id string) (Settings, error) {
	if tx == nil {
		tx = s.DB
	}
	var v Settings
	err := tx.WithContext(ctx).Take(&v, "operator_id=?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return Settings{OperatorID: id, Tiers: []Tier{}, Methods: []PaymentMethod{}, Currencies: []string{"USD"}}, nil
	}
	return v, err
}
func (s *Service) SaveSettings(ctx context.Context, tx *gorm.DB, id, actor string, in Settings) (Settings, error) {
	if !validateTiers(in.Tiers) || len(in.Currencies) == 0 || len(in.Currencies) > 50 || in.WithdrawalMinimum.Sign() < 0 || !in.WithdrawalMinimum.Valid() {
		return Settings{}, ErrInvalid
	}
	if in.Tiers == nil {
		in.Tiers = []Tier{}
	}
	for i, code := range in.Currencies {
		code = currencyCode(code)
		if code == "" || code == "USDT" || code == "USDC" || slices.Contains(in.Currencies[:i], code) {
			return Settings{}, ErrInvalid
		}
		in.Currencies[i] = code
	}
	err := s.within(ctx, tx, func(t *gorm.DB) error {
		if err := s.Organization.RequirePermission(ctx, t, actor, id, "payments.manage"); err != nil {
			return err
		}
		if err := s.retail(ctx, t, id); err != nil {
			return err
		}
		if err := lock(t, "settings:"+id); err != nil {
			return err
		}
		current, err := s.Settings(ctx, t, id)
		if err != nil {
			return err
		}
		if in.Version != current.Version {
			return ErrConflict
		}
		if err = s.prepareMethods(&in, current); err != nil {
			return err
		}
		if err = s.validateKVMethod(t, id, in.Methods); err != nil {
			return err
		}
		if err = syncWallets(t, id, current.Methods, in.Methods); err != nil {
			return err
		}
		in.OperatorID, in.UpdatedBy, in.UpdatedAt = id, actor, time.Now().UTC()
		in.Version++
		if current.Version == 0 {
			return t.Create(&in).Error
		}
		return t.Save(&in).Error
	})
	return in, err
}

type Segment struct {
	Quantity Amount `json:"quantity"`
	Rate     Amount `json:"rate"`
	Subtotal Amount `json:"subtotal"`
}
type Price struct {
	Conversion
	Quantity     Amount    `json:"quantity"`
	Amount       Amount    `json:"amount"`
	PaidATG      Amount    `json:"paid_atg"`
	TierSubtotal Amount    `json:"tier_subtotal"`
	Concession   Amount    `json:"concession"`
	Segments     []Segment `json:"segments"`
}

// TrialPrice uses the checkout calculation without issuing a quote, touching
// inventory or writing the proposed sales settings.
func (s *Service) TrialPrice(ctx context.Context, tiers []Tier, currency string, quantity Amount) (Price, error) {
	if !validateTiers(tiers) || !positive(quantity) {
		return Price{}, ErrInvalid
	}
	fx, err := s.conversion(ctx, currency, "", PaymentMethod{})
	if err != nil {
		return Price{}, err
	}
	return calculate(tiers, fx, quantity, ledger.Zero(), ledger.Zero())
}

func calculate(tiers []Tier, fx Conversion, qty, money, concession Amount) (Price, error) {
	var p Price
	if !validateTiers(tiers) || !positive(fx.Rate) || currencyCode(fx.Currency) == "" || qty.Sign() < 0 || money.Sign() < 0 || positive(qty) == positive(money) || concession.Sign() < 0 || concession.Cmp(ledger.FromInt64(1)) >= 0 {
		return p, ErrInvalid
	}
	if !qty.Valid() || !money.Valid() || fiat(money.Rat(), fx.Currency, false).Cmp(money) != 0 {
		return p, ErrInvalid
	}
	p.Conversion, p.Concession = fx, concession
	factor := ledger.FromInt64(1).Sub(concession).Rat()
	budget := qty.Rat()
	byMoney := positive(money)
	if byMoney {
		budget.Quo(fx.equivalent(money), factor)
	}
	price, total := new(big.Rat), new(big.Rat)
	rate := ledger.FromInt64(1)
	for i := 0; budget.Sign() > 0; i++ {
		take := new(big.Rat).Set(budget)
		if byMoney {
			take.Quo(take, rate.Rat())
		}
		if i < len(tiers) {
			width := new(big.Rat).Sub(tiers[i].AfterATG.Rat(), total)
			if take.Cmp(width) > 0 {
				take = width
			}
		}
		cost := new(big.Rat).Mul(take, rate.Rat())
		price.Add(price, cost)
		total.Add(total, take)
		p.Segments = append(p.Segments, Segment{quant(take), rate, quant(cost)})
		if i == len(tiers) {
			break
		}
		if byMoney {
			budget.Sub(budget, cost)
		} else {
			budget.Sub(budget, take)
		}
		rate = tiers[i].Rate
	}
	p.TierSubtotal = quant(price)
	p.Quantity = quant(total)
	p.Amount = money
	if !byMoney {
		p.Amount = fx.payment(new(big.Rat).Mul(price, factor), true)
	}
	// Calculate the commission base from the actual amount received. Rounding a
	// fiat minor unit must never let the base exceed the delivered quantity.
	p.PaidATG = quant(fx.equivalent(p.Amount))
	if p.PaidATG.Cmp(p.Quantity) > 0 {
		p.PaidATG = p.Quantity
	}
	if !positive(p.Amount) || !positive(p.Quantity) || !positive(p.PaidATG) {
		return Price{}, ErrInvalid
	}
	return p, nil
}

// Short-lived, customer-bound quotes are stateless. A preview never consumes
// stock, a campaign slot, or a permanent database row.
func (s *Service) sign(v any) (string, error) {
	if s.Secret == "" {
		return "", ErrInvalid
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return "", err
	}
	h := hmac.New(sha256.New, []byte(s.Secret))
	h.Write([]byte("tokpath/atg/quote/"))
	h.Write(raw)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(h.Sum(nil)), nil
}
func (s *Service) verify(token string, v any) error {
	data, signature, found := strings.Cut(token, ".")
	if !found || s.Secret == "" || len(token) > 32768 {
		return ErrQuote
	}
	raw, err := base64.RawURLEncoding.DecodeString(data)
	if err != nil {
		return ErrQuote
	}
	sig, err := base64.RawURLEncoding.DecodeString(signature)
	if err != nil {
		return ErrQuote
	}
	h := hmac.New(sha256.New, []byte(s.Secret))
	h.Write([]byte("tokpath/atg/quote/"))
	h.Write(raw)
	if !hmac.Equal(h.Sum(nil), sig) || json.Unmarshal(raw, v) != nil {
		return ErrQuote
	}
	return nil
}
