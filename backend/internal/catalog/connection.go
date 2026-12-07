package catalog

import (
	"context"
	"errors"
	"net"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	platformcrypto "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrSupplierAdapterRequired = errors.New("supplier protocol must be selected")
var ErrSupplierConnectionEndpoint = errors.New("supplier credential belongs to a different endpoint")

type SupplierConnection struct {
	ID                string     `json:"id"`
	Name              string     `json:"name"`
	BaseURL           string     `json:"base_url"`
	Adapter           string     `json:"adapter"`
	ProviderID        string     `json:"provider_id"`
	CredentialID      string     `json:"credential_id"`
	CredentialVersion uint64     `json:"credential_version"`
	Version           uint64     `json:"version"`
	Revision          uint64     `json:"revision"`
	Enabled           bool       `json:"enabled"`
	Legacy            bool       `json:"legacy,omitempty" gorm:"-"`
	DiscoveredAt      *time.Time `json:"discovered_at,omitempty"`
	DiscoveryStatus   string     `json:"discovery_status,omitempty"`
}

type SupplierConnectionInput struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	BaseURL         string `json:"base_url"`
	APIKey          string `json:"api_key"`
	Adapter         string `json:"adapter"`
	CredentialID    string `json:"credential_id"`
	Enabled         *bool  `json:"enabled"`
	ExpectedVersion uint64 `json:"expected_version"`
}

var supplierAdapterDefaults = map[string]string{
	"openai":     "https://api.openai.com/v1",
	"anthropic":  "https://api.anthropic.com/v1",
	"gemini":     "https://generativelanguage.googleapis.com/v1beta",
	"openrouter": "https://openrouter.ai/api/v1",
	"elevenlabs": "https://api.elevenlabs.io/v1",
}

// NormalizeSupplierConnectionURL treats the URL as a base and selects native
// adapters by exact hostname. Custom hosts use the explicitly selected adapter.
func NormalizeSupplierConnectionURL(raw, adapter string) (string, string, error) {
	raw, adapter = strings.TrimSpace(raw), strings.TrimSpace(adapter)
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Opaque != "" || u.User != nil || u.ForceQuery || u.RawQuery != "" ||
		u.RawPath != "" || strings.ContainsAny(raw, "#\\%") || strings.HasSuffix(u.Host, ":") {
		return "", "", ErrInvalidInput
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || u.Scheme != "https" && (u.Scheme != "http" || host != "localhost" && host != "127.0.0.1" && host != "::1") {
		return "", "", ErrInvalidInput
	}
	port := u.Port()
	if port != "" {
		value, err := strconv.ParseUint(port, 10, 16)
		if err != nil || value == 0 {
			return "", "", ErrInvalidInput
		}
	}
	if adapter == "" {
		switch host {
		case "api.openai.com":
			adapter = "openai"
		case "api.anthropic.com":
			adapter = "anthropic"
		case "generativelanguage.googleapis.com":
			adapter = "gemini"
		case "openrouter.ai", "eu.openrouter.ai":
			adapter = "openrouter"
		case "api.elevenlabs.io":
			adapter = "elevenlabs"
		default:
			return "", "", ErrSupplierAdapterRequired
		}
	}
	if supplierAdapterDefaults[adapter] == "" {
		return "", "", ErrInvalidInput
	}
	if port != "" {
		u.Host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		u.Host = "[" + host + "]"
	} else {
		u.Host = host
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if u.Path != "" && u.Path != path.Clean(u.Path) {
		return "", "", ErrInvalidInput
	}
	switch adapter {
	case "gemini":
		switch path.Base(u.Path) {
		case "v1", "v1beta", "v1alpha":
		default:
			u.Path += "/v1beta"
		}
	case "elevenlabs":
		if path.Base(u.Path) != "v1" {
			u.Path += "/v1"
		}
	case "openrouter":
		if u.Path == "" && (host == "openrouter.ai" || host == "eu.openrouter.ai") {
			u.Path = "/api/v1"
		}
	case "openai", "anthropic":
		if u.Path == "" && (host == "api.openai.com" || host == "api.anthropic.com") {
			u.Path = "/v1"
		}
	}
	return u.String(), adapter, nil
}

func (s CommerceCatalog) supplierConnectionsQuery(ctx context.Context, actor string) *gorm.DB {
	return s.DB.WithContext(ctx).Table("tokenhub_provider_credentials AS c").
		Select(`c.id,c.name,c.provider_id,c.id AS credential_id,c.version AS credential_version,c.enabled,
			COALESCE(sc.base_url,'') AS base_url, COALESCE(sc.adapter,'') AS adapter,
			COALESCE(sc.version,0) AS version,COALESCE(sc.revision,0) AS revision,
			CASE WHEN sc.discovery_credential_version=c.version THEN sc.discovered_at END AS discovered_at,
			CASE WHEN sc.discovery_credential_version=c.version THEN sc.discovery_status ELSE '' END AS discovery_status`).
		Joins("LEFT JOIN tokenhub_supplier_connections sc ON sc.credential_id=c.id").
		Where("c.subscription_kind='' AND (sc.operator_id IS NULL OR sc.operator_id=?)", actor)
}

func (s CommerceCatalog) SupplierConnections(ctx context.Context, actor string) ([]SupplierConnection, error) {
	if !s.platform(actor) {
		return nil, ErrCatalogForbidden
	}
	out := []SupplierConnection{}
	if err := s.supplierConnectionsQuery(ctx, actor).Order("c.name,c.id").Scan(&out).Error; err != nil {
		return nil, err
	}
	for i := range out {
		if err := s.resolveLegacySupplierEndpoint(ctx, &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s CommerceCatalog) SupplierConnection(ctx context.Context, actor, id string) (SupplierConnection, error) {
	var out SupplierConnection
	if !s.platform(actor) {
		return out, ErrCatalogForbidden
	}
	if err := s.supplierConnectionsQuery(ctx, actor).Where("c.id=?", id).Take(&out).Error; err != nil {
		return out, err
	}
	err := s.resolveLegacySupplierEndpoint(ctx, &out)
	return out, err
}

// LockSupplierConnection pins configuration and directory writes through the
// enclosing transaction. Catalog writes lock the global revision first.
func (s CommerceCatalog) LockSupplierConnection(ctx context.Context, actor, id string) (SupplierConnection, error) {
	if !s.platform(actor) {
		return SupplierConnection{}, ErrCatalogForbidden
	}
	var credential CredentialView
	if err := s.DB.WithContext(ctx).Table("tokenhub_provider_credentials").Select("id").
		Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=? AND subscription_kind=''", id).Take(&credential).Error; err != nil {
		return SupplierConnection{}, err
	}
	return s.SupplierConnection(ctx, actor, id)
}

func (s CommerceCatalog) SaveSupplierConnection(ctx context.Context, actor string, in SupplierConnectionInput) (SupplierConnection, error) {
	if !s.platform(actor) {
		return SupplierConnection{}, ErrCatalogForbidden
	}
	base, adapter, err := NormalizeSupplierConnectionURL(in.BaseURL, in.Adapter)
	if err != nil {
		return SupplierConnection{}, err
	}
	in.Name, in.APIKey = strings.TrimSpace(in.Name), strings.TrimSpace(in.APIKey)
	if in.Name == "" || !validSupplierAPIKey(in.APIKey) ||
		len(in.APIKey) >= 8 && (strings.Contains(in.Name, in.APIKey) || strings.Contains(base, in.APIKey)) {
		return SupplierConnection{}, ErrInvalidInput
	}
	if in.ID != "" && in.CredentialID != "" && in.ID != in.CredentialID {
		return SupplierConnection{}, ErrInvalidInput
	}
	if in.ID == "" {
		in.ID = in.CredentialID
	}
	var out SupplierConnection
	err = s.mutate(ctx, func(tx CommerceCatalog) error {
		current := SupplierConnection{Enabled: true}
		id, providerID := in.ID, ""
		if id != "" {
			var err error
			current, err = tx.LockSupplierConnection(ctx, actor, id)
			if err != nil {
				return err
			}
			if current.Version != in.ExpectedVersion {
				return ErrCatalogVersion
			}
			if current.BaseURL != base || current.Adapter != adapter {
				// An unused legacy key can be registered with a fresh secret.
				if !current.Legacy || current.BaseURL != "" || in.APIKey == "" {
					return ErrSupplierConnectionEndpoint
				}
				supplier, routes, err := tx.legacySupplierDefinitions(ctx, id)
				if err != nil {
					return err
				}
				if len(supplier)+len(routes) > 0 {
					return ErrSupplierConnectionEndpoint
				}
			}
			providerID = current.ProviderID
		} else {
			if in.ExpectedVersion != 0 || in.APIKey == "" {
				return ErrInvalidInput
			}
			id, providerID = uuid.NewString(), uuid.NewString()
		}
		enabled := current.Enabled
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		if current.CredentialVersion == 0 || in.APIKey != "" || in.Name != current.Name || enabled != current.Enabled {
			if _, err := tx.saveCredential(ctx, actor, id, providerID, in.Name, in.APIKey, enabled, current.CredentialVersion); err != nil {
				return err
			}
		}
		fields := map[string]any{"base_url": base, "adapter": adapter, "version": current.Version + 1, "revision": current.Revision + 1}
		query := tx.DB.WithContext(ctx).Table("tokenhub_supplier_connections")
		if current.Version == 0 {
			fields["operator_id"], fields["credential_id"] = actor, id
			err = query.Create(fields).Error
		} else {
			err = query.Where("operator_id=? AND credential_id=?", actor, id).Updates(fields).Error
		}
		if err == nil {
			out, err = tx.SupplierConnection(ctx, actor, id)
		}
		return err
	})
	return out, err
}

func validSupplierAPIKey(key string) bool {
	if len(key) > 4096 {
		return false
	}
	for _, ch := range key {
		if ch < 0x21 || ch > 0x7e {
			return false
		}
	}
	return true
}

// SupplierConnectionSecret resolves only the current credential at its stored
// destination. Callers must use that destination with guarded transport.
func (s CommerceCatalog) SupplierConnectionSecret(ctx context.Context, actor string, selected SupplierConnection) (string, error) {
	current, err := s.SupplierConnection(ctx, actor, selected.ID)
	if err != nil {
		return "", err
	}
	if !current.Enabled || current.BaseURL == "" || current.Adapter == "" || !sameSupplierConnection(current, selected) {
		return "", ErrCatalogVersion
	}
	var row struct{ Ciphertext string }
	if err := s.DB.WithContext(ctx).Table("tokenhub_provider_credentials").Select("ciphertext").
		Where("id=? AND enabled AND version=? AND subscription_kind=''", current.CredentialID, current.CredentialVersion).Take(&row).Error; err != nil {
		return "", err
	}
	secret, err := platformcrypto.Open(s.EncryptionKey, row.Ciphertext)
	if err != nil || secret == "" || !validSupplierAPIKey(secret) {
		return "", ErrInvalidInput
	}
	return secret, nil
}

func sameSupplierConnection(a, b SupplierConnection) bool {
	return a.ID == b.ID && a.BaseURL == b.BaseURL && a.Adapter == b.Adapter &&
		a.Version == b.Version && a.CredentialVersion == b.CredentialVersion
}
