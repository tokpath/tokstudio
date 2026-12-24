package atg

import (
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/atg/usdt"
)

// Methods are ordered by their position. No credential, endpoint or
// settlement status is accepted from sales settings.
type PaymentMethod struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Currencies   []string `json:"currencies"`
	Instructions string   `json:"instructions"`
	Provider     string   `json:"provider"`
	Address      string   `json:"address,omitempty"`
	Enabled      bool     `json:"enabled"`
}

const Offline = "offline"

func (s *Service) prepareMethods(in *Settings, current Settings) error {
	if len(in.Methods) > 30 {
		return ErrInvalid
	}
	if in.Methods == nil {
		in.Methods = []PaymentMethod{}
	}
	known := map[string]string{}
	for _, m := range current.Methods {
		known[m.ID] = m.Provider
	}
	for i := range in.Methods {
		m := &in.Methods[i]
		m.Name, m.Instructions = strings.TrimSpace(m.Name), strings.TrimSpace(m.Instructions)
		if m.Provider == "" {
			m.Provider = Offline
		}
		if !required(m.Name, 80) || strings.IndexFunc(m.Name, unicode.IsControl) >= 0 || !textOK(m.Instructions, 2000) || len(m.Currencies) == 0 ||
			(m.Provider == Offline && m.Enabled && m.Instructions == "") {
			return ErrInvalid
		}
		if m.ID == "" {
			m.ID = uuid.NewString()
		} else if known[m.ID] != m.Provider {
			return ErrInvalid
		}
		chain := usdt.Supported(m.Provider)
		if chain {
			var ok bool
			m.Address, ok = usdt.Address(m.Provider, m.Address)
			if !ok {
				return ErrWallet
			}
			if len(m.Currencies) != 1 || m.Currencies[0] != "USDT" {
				return ErrInvalid
			}
		} else if m.Provider == KVoucher {
			if m.Address != "" || len(m.Currencies) != 1 || m.Currencies[0] != "MYR" || s.kv == nil {
				return ErrInvalid
			}
		} else if m.Address != "" || (m.Provider != Offline && s.Gateways[m.Provider].Verify == nil && (m.Enabled || known[m.ID] == "")) {
			return ErrInvalid
		}
		for _, prev := range in.Methods[:i] {
			if m.ID == prev.ID || strings.EqualFold(prev.Name, m.Name) || ((chain || m.Provider == KVoucher) && m.Provider == prev.Provider) {
				return ErrInvalid
			}
		}
		if chain || m.Provider == KVoucher {
			continue
		}
		for j, c := range m.Currencies {
			if !slices.Contains(in.Currencies, c) || slices.Contains(m.Currencies[:j], c) {
				return ErrInvalid
			}
		}
	}
	return nil
}

func (s *Service) EnabledMethods(cfg Settings) []PaymentMethod {
	out := []PaymentMethod{}
	for _, m := range cfg.Methods {
		if m.Enabled && (m.Provider == Offline || usdt.Supported(m.Provider) || (m.Provider == KVoucher && s.kv != nil) || s.Gateways[m.Provider].Verify != nil) {
			out = append(out, m)
		}
	}
	return out
}

func (s *Service) method(cfg Settings, id, currency string) (PaymentMethod, bool) {
	var found PaymentMethod
	for _, m := range s.EnabledMethods(cfg) {
		if !slices.Contains(m.Currencies, currency) || (id != "" && m.ID != id) {
			continue
		}
		if found.ID != "" {
			return PaymentMethod{}, false
		}
		found = m
	}
	return found, found.ID != ""
}
