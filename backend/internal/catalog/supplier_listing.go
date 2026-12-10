package catalog

import (
	"context"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	platformcrypto "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
)

type SupplierCredentialListing struct {
	CredentialView
	KeyPreview string `json:"key_preview,omitempty"`
}

type SupplierModelListing struct {
	SupplierModel
	EffectiveBaseURL   string `json:"effective_base_url,omitempty"`
	KeyPreview         string `json:"key_preview,omitempty"`
	KeepBaseURL        bool   `json:"keep_base_url,omitempty"`
	CredentialMismatch bool   `json:"credential_mismatch,omitempty"`
}

// AdminSupplierListing prepares both operator tables. Other credential readers
// only receive CredentialView and never need to open the stored key.
func (s CommerceCatalog) AdminSupplierListing(ctx context.Context, actor string) ([]SupplierCredentialListing, []SupplierModelListing, error) {
	models, err := s.AdminSupplierModels(ctx, actor)
	if err != nil {
		return nil, nil, err
	}
	var rows []struct {
		CredentialView
		Ciphertext string
		BoundBase  string
	}
	err = s.DB.WithContext(ctx).Table("tokenhub_provider_credentials c").
		Select(credentialViewColumns + ",c.ciphertext,COALESCE(sc.base_url,'') AS bound_base").
		Joins("LEFT JOIN tokenhub_supplier_connections sc ON sc.credential_id=c.id").
		Order("c.name,c.provider_id,c.id").Scan(&rows).Error
	if err != nil {
		return nil, nil, err
	}
	type keyDetails struct{ provider, secret, preview, boundBase string }
	keys := make(map[string]keyDetails, len(rows))
	credentials := make([]SupplierCredentialListing, 0, len(rows))
	for _, row := range rows {
		item := SupplierCredentialListing{CredentialView: row.CredentialView}
		if row.SubscriptionKind == "" {
			secret, err := platformcrypto.Open(s.EncryptionKey, row.Ciphertext)
			if err == nil {
				item.KeyPreview = supplierKeyPreview(secret)
			}
			keys[row.ID] = keyDetails{row.ProviderID, secret, item.KeyPreview, row.BoundBase}
		}
		credentials = append(credentials, item)
	}
	pools := make(map[string]string)
	for _, model := range models {
		if model.SubscriptionKind != "" {
			pools[model.CredentialID] = model.SubscriptionKind
		}
	}
	poolBases, err := s.supplierPoolBaseURLs(ctx, pools)
	if err != nil {
		return nil, nil, err
	}
	listed := make([]SupplierModelListing, 0, len(models))
	for _, model := range models {
		item := SupplierModelListing{SupplierModel: model}
		if model.SubscriptionKind != "" {
			item.EffectiveBaseURL = strings.Join(poolBases[model.CredentialID], "\n")
			item.BaseURL = ""
		} else {
			key := keys[model.CredentialID]
			if key.provider == model.ProviderID {
				item.KeyPreview = key.preview
			}
			if model.BaseURL != "" && supplierURLForDisplay(model.BaseURL, key.secret) != model.BaseURL {
				item.BaseURL, item.KeepBaseURL = "", true
			}
			base := supplierRouteBase(model.BaseURL, model.Provider)
			item.EffectiveBaseURL = supplierURLForDisplay(base, key.secret)
			item.CredentialMismatch = key.boundBase != "" && base != "" && !modelruntime.SameProviderOrigin(key.boundBase, base)
		}
		listed = append(listed, item)
	}
	return credentials, listed, nil
}

func supplierKeyPreview(secret string) string {
	const mask = "••••"
	switch {
	case secret == "":
		return ""
	case len(secret) < 8 || !validSupplierAPIKey(secret):
		return mask
	case len(secret) < 16:
		return secret[:2] + mask + secret[len(secret)-2:]
	default:
		return secret[:4] + mask + secret[len(secret)-4:]
	}
}

// An account pool may dispatch through both a configured OAuth connection and
// a native account export. Report the destinations for eligible accounts once
// per pool, without disclosing any account or authorization details.
func (s CommerceCatalog) supplierPoolBaseURLs(ctx context.Context, pools map[string]string) (map[string][]string, error) {
	if len(pools) == 0 {
		return nil, nil
	}
	var accounts []struct{ PoolID, Ciphertext string }
	if err := s.DB.WithContext(ctx).Table("tokenhub_subscription_accounts a").Select("a.pool_id,a.ciphertext").
		Where("a.pool_id IN ? AND "+subscriptionEligible, slices.Collect(maps.Keys(pools))).Scan(&accounts).Error; err != nil {
		return nil, err
	}
	bases := make(map[string][]string, len(pools))
	for _, account := range accounts {
		grant, err := s.openSubscriptionCredential(account.Ciphertext)
		if err != nil {
			continue
		}
		kind := pools[account.PoolID]
		connection, ok := s.subscriptionConnection(kind, grant.Connection)
		if !ok {
			continue
		}
		endpoint := connection.InferenceURL
		if endpoint == "" {
			endpoint = modelruntime.DefaultSubscriptionEndpoint(kind)
		}
		clean := supplierURLForDisplay(endpoint, connection.ClientSecret, grant.AccessToken, grant.RefreshToken)
		for _, operation := range []string{"/responses", "/messages", "/chat/completions"} {
			if base, ok := strings.CutSuffix(clean, operation); ok {
				bases[account.PoolID] = append(bases[account.PoolID], base)
				break
			}
		}
	}
	for pool, urls := range bases {
		slices.Sort(urls)
		bases[pool] = slices.Compact(urls)
	}
	return bases, nil
}

func supplierURLForDisplay(raw string, secrets ...string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.Opaque != "" || u.Scheme != "https" && u.Scheme != "http" || strings.ContainsAny(u.Path, "\\?@#;=%") {
		return ""
	}
	segments := strings.Split(u.Path, "/")
	for _, segment := range segments {
		switch strings.ReplaceAll(strings.ToLower(segment), "-", "_") {
		case "api_key", "apikey", "key", "access_token", "auth_token", "refresh_token", "token", "client_secret", "secret", "password", "authorization", "signature":
			return ""
		}
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		containsSecret := len(secret) >= 8 && (strings.Contains(u.Host, secret) || strings.Contains(u.Path, secret) || strings.Contains(u.EscapedPath(), secret))
		if containsSecret || slices.Contains(segments, secret) || slices.Contains(strings.Split(u.Hostname(), "."), secret) {
			return ""
		}
	}
	u.User, u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = nil, "", "", "", false
	return u.String()
}
