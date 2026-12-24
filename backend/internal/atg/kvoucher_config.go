package atg

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/ledger"
	"github.com/tokpath/tokstudio/backend/internal/payments"
	pc "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"gorm.io/gorm"
)

const KVoucher = "kvoucher"

var (
	ErrKVMinimum = errors.New("KVoucher minimum is MYR 1")
	ErrKVOpen    = errors.New("payment unavailable or already in progress")
)

type kvMerchant struct {
	OperatorID  string `gorm:"primaryKey"`
	MerchantID  string
	Sandbox     bool
	Credentials string `json:"-"`
	HookID      string
	HookURL     string
	UpdatedBy   string
	UpdatedAt   time.Time
}

func (kvMerchant) TableName() string { return "atg_kvoucher_merchants" }

func (s *Service) InstallKVoucher(client *payments.KVoucher) {
	s.kv = client
	if s.Gateways == nil {
		s.Gateways = make(map[string]Gateway)
	}
	// The signed callback has an operator-specific URL. It wakes up Lookup,
	// it cannot independently issue a receipt through the generic /notify path.
	s.Gateways[KVoucher] = Gateway{ExchangeRate: client.Rate}
}

func (s *Service) kvCredentials(t *gorm.DB, op string) (kvMerchant, payments.KVCredentials, error) {
	var m kvMerchant
	var c payments.KVCredentials
	if err := t.Take(&m, "operator_id=?", op).Error; err != nil {
		return m, c, err
	}
	if s.kv == nil || m.Sandbox != s.kv.Sandbox {
		return m, c, payments.ErrKVAccount
	}
	raw, err := pc.Open(s.Secret+":kvoucher:"+op, m.Credentials)
	if err != nil || json.Unmarshal([]byte(raw), &c) != nil || c.HookSecret == "" || c.APIKey == "" || c.APISecret == "" {
		return m, c, payments.ErrKVAccount
	}
	return m, c, nil
}

type KVSetup struct {
	APIKey    string `json:"api_key"`
	APISecret string `json:"api_secret"`
	Version   int64  `json:"version"`
}

// ConnectKVoucher accepts write-only keys. No credential enters a command
// replay table or the public method list. Replacing an API key must retain
// the original merchant and webhook secret so in-flight orders stay valid.
func (s *Service) ConnectKVoucher(ctx context.Context, op, actor, origin string, in KVSetup) (Settings, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || origin != "https://"+u.Host || s.kv == nil || len(s.Secret) < 32 || !validID(op) || !validID(actor) {
		return Settings{}, ErrInvalid
	}
	c := payments.KVCredentials{APIKey: strings.TrimSpace(in.APIKey), APISecret: strings.TrimSpace(in.APISecret)}
	if !required(c.APIKey, 512) || !required(c.APISecret, 1024) || strings.ContainsAny(c.APIKey+c.APISecret, " \r\n\t") {
		return Settings{}, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()
	if err = s.Organization.RequirePermission(ctx, nil, actor, op, "payments.manage"); err != nil {
		return Settings{}, err
	}
	if err = s.retail(ctx, s.DB.WithContext(ctx), op); err != nil {
		return Settings{}, err
	}
	merchant, err := s.kv.Account(ctx, c)
	if err != nil {
		return Settings{}, err
	}
	var saved Settings
	err = s.DB.WithContext(ctx).Transaction(func(t *gorm.DB) error {
		// Only serialize occasional changes to this connection, never order traffic.
		if e := lock(t, "kv-merchant:"+merchant); e != nil {
			return e
		}
		if e := lock(t, "kv-op:"+op); e != nil {
			return e
		}
		current, e := s.Settings(ctx, t, op)
		if e != nil {
			return e
		}
		if current.Version != in.Version {
			return ErrConflict
		}
		var owned bool
		if e = t.Raw("SELECT EXISTS(SELECT 1 FROM atg_kvoucher_merchants WHERE operator_id<>? AND merchant_id=? AND sandbox=?)", op, merchant, s.kv.Sandbox).Scan(&owned).Error; e != nil {
			return e
		}
		if owned {
			return payments.ErrKVAccount
		}
		m, existing, e := s.kvCredentials(t, op)
		if errors.Is(e, gorm.ErrRecordNotFound) {
			var b [32]byte
			if _, e = rand.Read(b[:]); e != nil {
				return e
			}
			c.HookSecret = hex.EncodeToString(b[:])
		} else if e != nil {
			return e
		} else if m.MerchantID != merchant {
			return payments.ErrKVAccount
		} else {
			c.HookSecret = existing.HookSecret
		}
		target := origin + "/api/v1/payments/kvoucher/notify/" + op
		hook, e := s.kv.EnsureHook(ctx, c, target)
		if e != nil {
			return e
		}
		raw, e := json.Marshal(c)
		if e != nil {
			return e
		}
		cipher, e := pc.Seal(s.Secret+":kvoucher:"+op, string(raw))
		if e != nil {
			return e
		}
		m = kvMerchant{OperatorID: op, MerchantID: merchant, Sandbox: s.kv.Sandbox, HookID: hook, HookURL: target, Credentials: cipher, UpdatedBy: actor, UpdatedAt: time.Now().UTC()}
		if e = t.Save(&m).Error; e != nil {
			return e
		}
		i := slices.IndexFunc(current.Methods, func(m PaymentMethod) bool { return m.Provider == KVoucher })
		if i < 0 {
			current.Methods = append(current.Methods, PaymentMethod{Provider: KVoucher, Name: "KVoucher · GKash", Currencies: []string{"MYR"}, Enabled: true})
		} else {
			current.Methods[i].Enabled = true
		}
		saved, e = s.SaveSettings(ctx, t, op, actor, current)
		return e
	})
	return saved, err
}

func (s *Service) validateKVMethod(t *gorm.DB, op string, methods []PaymentMethod) error {
	for _, m := range methods {
		if m.Provider != KVoucher || !m.Enabled {
			continue
		}
		if s.kv == nil {
			return payments.ErrKVAccount
		}
		var exists bool
		if err := t.Raw("SELECT EXISTS(SELECT 1 FROM atg_kvoucher_merchants WHERE operator_id=? AND sandbox=?)", op, s.kv.Sandbox).Scan(&exists).Error; err != nil {
			return err
		}
		if !exists {
			return payments.ErrKVAccount
		}
	}
	return nil
}

func kvMinimum(amount Amount) bool { return amount.Cmp(ledger.FromInt64(1)) >= 0 }
