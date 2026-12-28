package catalog

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	platformcrypto "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

//go:embed commerce_schema.sql
var commerceSchema string

//go:embed commerce_schema_02_credential_name.sql
var credentialNameSchema string

//go:embed commerce_schema.sql
//go:embed commerce_schema_02_credential_name.sql
//go:embed commerce_schema_03_supplier_models.sql
//go:embed commerce_schema_04_capability_fields.sql
//go:embed commerce_schema_05_drop_notice_policies.sql
//go:embed commerce_schema_06_automatic_circuit.sql
//go:embed commerce_schema_07_effective_prices.sql
//go:embed commerce_schema_08_subscription_pools.sql
//go:embed commerce_schema_09_subscription_vendors.sql
//go:embed commerce_schema_10_subscription_connections.sql
//go:embed commerce_schema_11_subscription_text_only.sql
//go:embed commerce_schema_12_price_notification_audiences.sql
//go:embed commerce_schema_13_supplier_connections.sql
//go:embed commerce_schema_14_supplier_connection_base_root.sql
//go:embed commerce_schema_15_model_pools.sql
//go:embed commerce_schema_16_model_pool_prices.sql
//go:embed commerce_schema_17_model_archive.sql
//go:embed commerce_schema_18_gateway.sql
//go:embed commerce_schema_19_model_group_text.sql
//go:embed commerce_schema_20_pool_names.sql
//go:embed commerce_schema_21_auto_forward.sql
var commerceMigrationFS embed.FS

//go:embed commerce_schema_03_supplier_models.sql
var supplierModelSchema string

//go:embed commerce_schema_04_capability_fields.sql
var capabilityFieldSchema string

//go:embed commerce_schema_05_drop_notice_policies.sql
var dropNoticePolicySchema string

//go:embed commerce_schema_06_automatic_circuit.sql
var automaticCircuitSchema string

//go:embed commerce_schema_07_effective_prices.sql
var effectivePricesSchema string

//go:embed commerce_schema_08_subscription_pools.sql
var subscriptionPoolsSchema string

//go:embed commerce_schema_09_subscription_vendors.sql
var subscriptionVendorsSchema string

//go:embed commerce_schema_10_subscription_connections.sql
var subscriptionConnectionsSchema string

//go:embed commerce_schema_11_subscription_text_only.sql
var subscriptionTextOnlySchema string

//go:embed commerce_schema_12_price_notification_audiences.sql
var priceNotificationAudiencesSchema string

//go:embed commerce_schema_13_supplier_connections.sql
var supplierConnectionsSchema string

//go:embed commerce_schema_14_supplier_connection_base_root.sql
var supplierConnectionBaseRootSchema string

//go:embed commerce_schema_15_model_pools.sql
var modelPoolsSchema string

//go:embed commerce_schema_16_model_pool_prices.sql
var modelPoolPricesSchema string

//go:embed commerce_schema_17_model_archive.sql
var publicModelArchiveSchema string

//go:embed commerce_schema_18_gateway.sql
var gatewaySchema string

//go:embed commerce_schema_19_model_group_text.sql
var groupTextSchema string

//go:embed commerce_schema_20_pool_names.sql
var poolNamesSchema string

//go:embed commerce_schema_21_auto_forward.sql
var autoForwardSchema string

func CommerceMigrations() (string, fs.FS) { return "catalog_v2", commerceMigrationFS }

func CommerceSchema() string {
	return commerceSchema + "\n" + credentialNameSchema + "\n" + supplierModelSchema + "\n" + capabilityFieldSchema + "\n" + dropNoticePolicySchema + "\n" + automaticCircuitSchema + "\n" + effectivePricesSchema + "\n" + subscriptionPoolsSchema + "\n" + subscriptionVendorsSchema + "\n" + subscriptionConnectionsSchema + "\n" + subscriptionTextOnlySchema + "\n" + priceNotificationAudiencesSchema + "\n" + supplierConnectionsSchema + "\n" + supplierConnectionBaseRootSchema + "\n" + modelPoolsSchema + "\n" + modelPoolPricesSchema + "\n" + publicModelArchiveSchema + "\n" + gatewaySchema + "\n" + groupTextSchema + "\n" + poolNamesSchema + "\n" + autoForwardSchema
}

var ErrCatalogForbidden = errors.New("catalog action outside operator authority")
var ErrResolutionPrice = errors.New("only the platform operator can add a resolution price")
var ErrCatalogVersion = errors.New("catalog version conflict")
var ErrInvalidInput = errors.New("invalid catalog input")
var ErrModelNotVisible = errors.New("model not visible to operator")
var ErrPublicModelDisabled = errors.New("public model is disabled")
var ErrModelAuthorizationRequired = errors.New("upstream model authorization required")
var ErrPublicRoute = errors.New("public capability has no verified healthy upstream")
var ErrPublicCapability = errors.New("public model has no capability")

type CatalogOperator struct{ ID, BrandID, ParentID, Kind string }
type OperatorDirectory interface {
	CatalogOperator(context.Context, string) (CatalogOperator, error)
}

// CommerceCatalog is the new brand/operator catalog. Caller identities must be
// obtained from authenticated server context; JSON operator IDs are never actors.
type CommerceCatalog struct {
	DB                              *gorm.DB
	Operators                       OperatorDirectory
	PlatformOperatorID              string
	EncryptionKey                   string
	SupplierDeletionPendingRequests func(context.Context, *gorm.DB, string) ([]string, error)
}
type PublicModel struct {
	Forwarding        string                                                 `json:"forwarding,omitempty"`
	ArchivedAt        *time.Time                                             `json:"archived_at,omitempty"`
	ArchiveVersion    uint64                                                 `json:"archive_version"`
	Billing           map[modelruntime.Operation]modelruntime.BillingProfile `json:"billing"`
	BillingCustomized bool                                                   `json:"billing_customized,omitempty"`
	ID                string                                                 `json:"id"`
	PoolID            string                                                 `json:"pool_id"`
	CallName          string                                                 `json:"call_name"`
	Identity          string                                                 `json:"identity"` // platform-attested model identity/revision
	OfficialProvider  string                                                 `json:"official_provider,omitempty"`
	OfficialModel     string                                                 `json:"official_model,omitempty"`
	Enabled           bool                                                   `json:"enabled"`
	Capabilities      []modelruntime.Capability                              `json:"capabilities"`
	CapabilityMode    string                                                 `json:"capability_mode"`
	RouteCapabilities []modelruntime.Capability                              `json:"route_capabilities,omitempty"`
	Version           uint64                                                 `json:"version"`
}
type UpstreamModel struct {
	NativeProtocols  []modelruntime.NativeProtocol `json:"native_protocols,omitempty"`
	MeteringDegraded bool                          `json:"-"`
	Direct           bool                          `json:"direct,omitempty"`
	ID               string                        `json:"id"`
	PublicModelID    string                        `json:"public_model_id"`
	Identity         string                        `json:"identity"`
	ProviderID       string                        `json:"provider_id"`
	Provider         string                        `json:"provider"`
	Model            string                        `json:"model"`
	CredentialID     string                        `json:"credential_id"`
	// Endpoints are exact verified URLs, not customer-controlled base URLs.
	Endpoints map[modelruntime.Operation]string `json:"endpoints,omitempty"`
	// ProviderBaseURL lets a native adapter derive operation-specific paths.
	ProviderBaseURL string                    `json:"provider_base_url,omitempty"`
	Capabilities    []modelruntime.Capability `json:"capabilities"`
	Enabled         bool                      `json:"enabled"`
	Healthy         bool                      `json:"healthy"`
	Priority        int                       `json:"priority"`
	Detached        bool                      `json:"route_detached,omitempty"`
	SupplierModelID string                    `json:"supplier_model_id,omitempty"`
	Version         uint64                    `json:"version"`
}
type CredentialView struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ProviderID  string `json:"provider_id"`
	Fingerprint string `json:"fingerprint"`
	Enabled     bool   `json:"enabled"`
	Version     uint64 `json:"version"`
}
type catalogJSONRow struct {
	ArchivedAt      *time.Time
	ArchiveVersion  uint64
	ID              string
	Definition      []byte
	Version         uint64
	PoolID          string
	CallName        string
	RouteOperations json.RawMessage
}

func (r catalogJSONRow) publicModel() (PublicModel, error) {
	var model PublicModel
	if err := json.Unmarshal(r.Definition, &model); err != nil {
		return model, err
	}
	model.ID, model.PoolID, model.CallName, model.Version = r.ID, r.PoolID, r.CallName, r.Version
	model.ArchivedAt, model.ArchiveVersion = r.ArchivedAt, r.ArchiveVersion
	model.CapabilityMode = model.capabilityMode()
	var operations []modelruntime.Operation
	if len(r.RouteOperations) > 0 {
		if err := json.Unmarshal(r.RouteOperations, &operations); err != nil {
			return model, err
		}
	}
	model.RouteCapabilities = recordRouteOperations(operations)
	if model.CapabilityMode == PublicCapabilitiesFromRoute {
		model.Capabilities = model.RouteCapabilities
	}
	return model, nil
}

func (s CommerceCatalog) platform(actor string) bool {
	return actor != "" && s.PlatformOperatorID != "" && actor == s.PlatformOperatorID
}
func (s CommerceCatalog) WithDB(db *gorm.DB) CommerceCatalog { s.DB = db; return s }

// LockRevision must be called inside the admission/coverage transaction. The
// shared row lock remains held through reservations. Every catalog mutation
// holds an exclusive lock on the same row and advances its version atomically.
func (s CommerceCatalog) LockRevision(ctx context.Context) (uint64, error) {
	var row struct{ Version uint64 }
	e := s.DB.WithContext(ctx).Table("tokenhub_catalog_revisions").Clauses(clause.Locking{Strength: "SHARE"}).Where("id='global'").Take(&row).Error
	return row.Version, e
}

func (s CommerceCatalog) Revision(ctx context.Context) (uint64, error) {
	var row struct{ Version uint64 }
	err := s.DB.WithContext(ctx).Table("tokenhub_catalog_revisions").Where("id='global'").Take(&row).Error
	return row.Version, err
}

// LockRevisionForWrite holds the catalog write lock for the caller's transaction.
func (s CommerceCatalog) LockRevisionForWrite(ctx context.Context) (uint64, error) {
	var row struct{ Version uint64 }
	err := s.DB.WithContext(ctx).Table("tokenhub_catalog_revisions").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id='global'").Take(&row).Error
	return row.Version, err
}

func (s CommerceCatalog) mutate(ctx context.Context, fn func(CommerceCatalog) error) error {
	return s.mutateIfChanged(ctx, func(store CommerceCatalog) (bool, error) {
		return true, fn(store)
	})
}

// Determine whether the catalog changed while holding the write lock, so a
// duplicate command can skip the version update without racing another writer.
func (s CommerceCatalog) mutateIfChanged(ctx context.Context, fn func(CommerceCatalog) (bool, error)) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		store := s.WithDB(tx)
		version, err := store.LockRevisionForWrite(ctx)
		if err != nil {
			return err
		}
		changed, err := fn(store)
		if err != nil || !changed {
			return err
		}
		return tx.Table("tokenhub_catalog_revisions").Where("id='global'").Update("version", version+1).Error
	})
}
func (s CommerceCatalog) SavePublicModel(ctx context.Context, actor string, in PublicModel, expected uint64) error {
	if expected == 0 && len(in.Billing) > 0 {
		in.BillingCustomized = true
	}
	return s.mutate(ctx, func(tx CommerceCatalog) error { return tx.savePublicModel(ctx, actor, in, expected) })
}

// SetPublicModelEnabled is the list switch. It changes only whether customers
// can call the model, and it takes effect immediately. Other edits still use
// the advance-notice path.
func (s CommerceCatalog) SetPublicModelEnabled(ctx context.Context, actor, id string, enabled bool, expected uint64) error {
	if !s.platform(actor) {
		return ErrCatalogForbidden
	}
	return s.mutate(ctx, func(tx CommerceCatalog) error {
		m, e := tx.activePublicModel(ctx, id)
		if e != nil {
			return e
		}
		if m.Version != expected {
			return ErrCatalogVersion
		}
		if m.Enabled == enabled {
			return nil
		}
		m.Enabled = enabled
		return tx.savePublicModel(context.WithValue(ctx, catalogApplyKey{}, true), actor, m, expected)
	})
}

// ModelChangeNoticeRequirements reports which models need a scheduled change.
// An enabled listing at any operator matters even if the model is disabled.
func (s CommerceCatalog) ModelChangeNoticeRequirements(ctx context.Context, models []PublicModel) (map[string]bool, error) {
	required := make(map[string]bool, len(models))
	var disabledIDs []string
	for _, model := range models {
		if model.Enabled {
			required[model.ID] = true
		} else if !model.AwaitingCapabilities() {
			disabledIDs = append(disabledIDs, model.ID)
		}
	}
	if len(disabledIDs) == 0 {
		return required, nil
	}
	var listedIDs []string
	if err := s.DB.WithContext(ctx).Table("tokenhub_public_models m").
		Joins("JOIN tokenhub_model_pool_listings l ON l.pool_id=m.pool_id AND l.enabled").
		Where("m.id IN ?", disabledIDs).Distinct().Pluck("m.id", &listedIDs).Error; err != nil {
		return nil, err
	}
	for _, id := range listedIDs {
		required[id] = true
	}
	return required, nil
}

func (s CommerceCatalog) savePublicModel(ctx context.Context, actor string, in PublicModel, expected uint64) error {
	if !s.platform(actor) {
		return ErrCatalogForbidden
	}
	if in.ID == "" {
		return ErrInvalidInput
	}
	if !compatibleForwarding(in.Forwarding) {
		return ErrInvalidInput
	}
	in.Forwarding = ""
	scopedIdentity := in.PoolID != "" || in.CallName != ""
	var previous *PublicModel
	if expected > 0 {
		old, e := s.PublicModel(ctx, in.ID)
		if e != nil {
			return e
		}
		if old.Version != expected {
			return ErrCatalogVersion
		}
		if old.ArchivedAt != nil && !applying(ctx) {
			return ErrPublicModelArchived
		}
		if applying(ctx) && old.ArchiveVersion != in.ArchiveVersion && !old.Enabled {
			in.Enabled = false
		}
		previous = &old
		if in.PoolID == "" {
			in.PoolID = old.PoolID
		}
		if in.CallName == "" {
			in.CallName = old.CallName
		}
		if in.PoolID != old.PoolID || in.CallName != old.CallName {
			return ErrInvalidInput
		}
		if in.OfficialProvider == "" && in.OfficialModel == "" {
			in.OfficialProvider, in.OfficialModel = old.OfficialProvider, old.OfficialModel
		}
		if in.Billing == nil {
			in.Billing = old.Billing
		}
		in.BillingCustomized = in.BillingCustomized || old.BillingCustomized
		if in.Identity == "" {
			in.Identity = old.Identity
		}
		if old.Identity != in.Identity {
			return ErrInvalidInput
		}
		if !applying(ctx) {
			if e := s.requireNoPendingModelPricing(ctx, old); e != nil {
				return e
			}
			required, e := s.ModelChangeNoticeRequirements(ctx, []PublicModel{old})
			if e != nil {
				return e
			}
			if required[old.ID] {
				return ErrChangeNotice
			}
		}
	} else if in.Identity == "" {
		in.Identity = in.ID
	}
	if in.PoolID == "" {
		in.PoolID = DefaultModelPoolID
	}
	if in.CallName == "" {
		in.CallName = in.ID
	}
	if (in.OfficialProvider == "") != (in.OfficialModel == "") {
		return ErrInvalidInput
	}
	if expected == 0 {
		if scopedIdentity && !ValidModelCallName(in.CallName) {
			return ErrInvalidInput
		}
		if _, err := s.ModelPool(ctx, in.PoolID); err != nil {
			return err
		}
		if _, err := s.ResolvePoolModel(ctx, in.PoolID, in.CallName); err == nil {
			return ErrCatalogVersion
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	if err := preparePublicCapabilities(&in, previous); err != nil {
		return err
	}
	if in.Billing == nil {
		in.Billing = map[modelruntime.Operation]modelruntime.BillingProfile{}
	}
	for _, c := range in.Capabilities {
		p, ok := in.Billing[c.Operation]
		if !ok {
			p = modelruntime.DefaultBilling(c.Operation)
		}
		if !p.Valid(c.Operation) {
			return ErrInvalidInput
		}
		in.Billing[c.Operation] = p
	}
	if in.Identity == "" {
		return ErrInvalidInput
	}
	if in.Enabled && (previous == nil || previous.ArchivedAt == nil) {
		if len(in.Capabilities) == 0 {
			return ErrPublicCapability
		}
		upstreams, e := s.upstreams(ctx, in.ID)
		if e != nil {
			return e
		}
		anyReady := false
		for _, c := range in.Capabilities {
			found := false
			for _, u := range upstreams {
				if u.Enabled && u.Healthy && !u.Detached && u.Identity == in.Identity && upstreamOffers(u.Capabilities, c.Operation) {
					found = true
					anyReady = true
					break
				}
			}
			if !found && in.CapabilityMode != PublicCapabilitiesFromRoute {
				return ErrPublicRoute
			}
		}
		if !anyReady {
			return ErrPublicRoute
		}
	}
	in.RouteCapabilities = nil
	if in.CapabilityMode == PublicCapabilitiesFromRoute {
		in.Capabilities = nil
	}
	in.ArchivedAt, in.ArchiveVersion = nil, 0
	in.Version = expected + 1
	return s.saveDefinition(ctx, "tokenhub_public_models", in.ID, in, expected, map[string]any{"pool_id": in.PoolID, "call_name": in.CallName})
}
func (s CommerceCatalog) SaveUpstream(ctx context.Context, actor string, in UpstreamModel, expected uint64) error {
	if !s.platform(actor) {
		return ErrCatalogForbidden
	}
	return s.mutate(ctx, func(tx CommerceCatalog) error {
		if _, err := tx.activePublicModel(ctx, in.PublicModelID); err != nil {
			return err
		}
		return tx.saveUpstream(ctx, actor, in, expected)
	})
}
func (s CommerceCatalog) saveUpstream(ctx context.Context, actor string, in UpstreamModel, expected uint64) error {
	if !s.platform(actor) {
		return ErrCatalogForbidden
	}
	model, e := s.PublicModel(ctx, in.PublicModelID)
	if e != nil {
		return e
	}
	if in.ID == "" || in.ProviderID == "" || in.Provider == "" || in.Model == "" || in.CredentialID == "" || in.Identity != model.Identity {
		return ErrInvalidInput
	}
	if in.Enabled && len(in.Capabilities) == 0 {
		return modelruntime.ErrUnsupported
	}
	if err := s.checkSupplierConnectionRoute(ctx, in); err != nil {
		return err
	}
	for i, c := range in.Capabilities {
		if !publicOperation(c.Operation) {
			return ErrInvalidInput
		}
		p, ok := model.Billing[c.Operation]
		if !ok {
			p = modelruntime.DefaultBilling(c.Operation)
		}
		in.Capabilities[i] = p.Capability(c.Operation, c.Streaming)
	}

	in.Version = expected + 1
	return s.saveDefinition(ctx, "tokenhub_upstreams", in.ID, in, expected, map[string]any{"public_model_id": in.PublicModelID, "provider_id": in.ProviderID})
}
func (s CommerceCatalog) saveDefinition(ctx context.Context, table, id string, value any, expected uint64, extra map[string]any) error {
	raw, e := json.Marshal(value)
	if e != nil {
		return e
	}
	fields := map[string]any{"id": id, "definition": string(raw), "version": expected + 1}
	for k, v := range extra {
		fields[k] = v
	}
	if expected == 0 {
		return s.DB.WithContext(ctx).Table(table).Create(fields).Error
	}
	delete(fields, "id")
	result := s.DB.WithContext(ctx).Table(table).Where("id=? AND version=?", id, expected).Updates(fields)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrCatalogVersion
	}
	return nil
}
func (s CommerceCatalog) PublicModel(ctx context.Context, id string) (PublicModel, error) {
	var row catalogJSONRow
	if err := s.publicModelRows(ctx).Where("m.id=?", id).Take(&row).Error; err != nil {
		return PublicModel{}, err
	}
	return row.publicModel()
}

func (s CommerceCatalog) PublicModelsByID(ctx context.Context, ids []string) ([]PublicModel, error) {
	var rows []catalogJSONRow
	if err := s.publicModelRows(ctx).Where("m.id IN ?", ids).Find(&rows).Error; err != nil {
		return nil, err
	}
	models := make([]PublicModel, 0, len(rows))
	for _, row := range rows {
		model, err := row.publicModel()
		if err != nil {
			return nil, err
		}
		models = append(models, model)
	}
	return models, nil
}

func (s CommerceCatalog) upstreams(ctx context.Context, model string) ([]UpstreamModel, error) {
	var rows []catalogJSONRow
	e := s.DB.WithContext(ctx).Table("tokenhub_upstreams").Where("public_model_id=?", model).Order("id").Find(&rows).Error
	if e != nil {
		return nil, e
	}
	out := make([]UpstreamModel, 0, len(rows))
	for _, row := range rows {
		var u UpstreamModel
		if e = json.Unmarshal(row.Definition, &u); e != nil {
			return nil, e
		}
		out = append(out, u)
	}
	return out, nil
}

func (s CommerceCatalog) SaveCredential(ctx context.Context, actor, id, providerID, name, secret string, enabled bool, expected uint64) (CredentialView, error) {
	var view CredentialView
	err := s.mutate(ctx, func(tx CommerceCatalog) error {
		var e error
		view, e = tx.saveCredential(ctx, actor, id, providerID, name, secret, enabled, expected)
		return e
	})
	return view, err
}
func (s CommerceCatalog) saveCredential(ctx context.Context, actor, id, providerID, name, secret string, enabled bool, expected uint64) (CredentialView, error) {
	if !s.platform(actor) {
		return CredentialView{}, ErrCatalogForbidden
	}
	name = strings.TrimSpace(name)
	if id == "" || providerID == "" || name == "" || len([]rune(name)) > 80 || s.EncryptionKey == "" || (expected == 0 && secret == "") {
		return CredentialView{}, ErrInvalidInput
	}
	var cipher, fingerprint string
	var e error
	if secret == "" {
		var row struct{ Ciphertext, Fingerprint string }
		e = s.DB.WithContext(ctx).Table("tokenhub_provider_credentials").Select("ciphertext,fingerprint").Where("id=? AND provider_id=? AND version=?", id, providerID, expected).Take(&row).Error
		if e != nil {
			return CredentialView{}, ErrCatalogVersion
		}
		cipher, fingerprint = row.Ciphertext, row.Fingerprint
	} else {
		cipher, e = platformcrypto.Seal(s.EncryptionKey, secret)
		if e != nil {
			return CredentialView{}, e
		}
		fingerprint = platformcrypto.HashToken(secret)[:12]
	}
	fields := map[string]any{"id": id, "provider_id": providerID, "name": name, "ciphertext": cipher, "fingerprint": fingerprint, "enabled": enabled, "version": expected + 1}
	if expected == 0 {
		e = s.DB.WithContext(ctx).Table("tokenhub_provider_credentials").Create(fields).Error
	} else {
		delete(fields, "id")
		r := s.DB.WithContext(ctx).Table("tokenhub_provider_credentials").Where("id=? AND provider_id=? AND version=?", id, providerID, expected).Updates(fields)
		e = r.Error
		if e == nil && r.RowsAffected != 1 {
			e = ErrCatalogVersion
		}
	}
	return CredentialView{ID: id, Name: name, ProviderID: providerID, Fingerprint: fingerprint, Enabled: enabled, Version: expected + 1}, e
}

// ResolveCredential satisfies modelruntime.CredentialSource. It pins the secret
// to this upstream's provider; one provider's key can never leak to another.
func (s CommerceCatalog) ResolveCredential(ctx context.Context, upstreamID, credentialID string) (modelruntime.Credential, error) {
	var row struct {
		ID, Ciphertext, BaseURL string
		Definition              []byte
	}
	e := s.DB.WithContext(ctx).Table("tokenhub_provider_credentials AS c").
		Select("c.id,c.ciphertext,u.definition,COALESCE(sc.base_url,'') AS base_url").
		Joins("JOIN tokenhub_upstreams u ON u.provider_id=c.provider_id AND u.id=? AND u.definition->>'credential_id'=c.id AND (u.definition->>'enabled')::boolean=true", upstreamID).
		Joins("LEFT JOIN tokenhub_supplier_connections sc ON sc.credential_id=c.id").
		Where("c.id=? AND c.enabled=true", credentialID).Take(&row).Error
	if e != nil {
		return modelruntime.Credential{}, e
	}
	if row.BaseURL != "" {
		var route UpstreamModel
		if json.Unmarshal(row.Definition, &route) != nil || !supplierConnectionRouteAllowed(row.BaseURL, route) {
			return modelruntime.Credential{}, ErrSupplierConnectionEndpoint
		}
	}
	plain, e := platformcrypto.Open(s.EncryptionKey, row.Ciphertext)
	if e != nil {
		return modelruntime.Credential{}, errors.New("platform credential cannot be decrypted")
	}
	return modelruntime.Credential{ID: row.ID, Secret: plain, BoundBaseURL: row.BaseURL}, nil
}

func (s CommerceCatalog) SetAuthorization(ctx context.Context, actor, buyer, model string, enabled bool, expected uint64) error {
	if buyer == "" {
		return ErrCatalogForbidden
	}
	return s.mutateIfChanged(ctx, func(tx CommerceCatalog) (bool, error) {
		return tx.setLegacyModelFlag(ctx, actor, buyer, model, enabled, expected)
	})
}

func (s CommerceCatalog) SetListing(ctx context.Context, actor, model string, enabled bool, expected uint64) error {
	return s.mutateIfChanged(ctx, func(tx CommerceCatalog) (bool, error) {
		return tx.setLegacyModelFlag(ctx, actor, "", model, enabled, expected)
	})
}
func (s CommerceCatalog) setLegacyModelFlag(ctx context.Context, actor, buyer, model string, enabled bool, expected uint64) (bool, error) {
	member, err := s.activePublicModel(ctx, model)
	if err != nil {
		return false, err
	}
	if enabled && !member.Enabled {
		return false, ErrPublicModelDisabled
	}
	return s.writeModelPoolFlag(ctx, actor, buyer, member.PoolID, enabled, expected, true)
}
func (s CommerceCatalog) setFlag(ctx context.Context, table string, keys map[string]any, enabled bool, expected uint64) error {
	query := s.DB.WithContext(ctx).Table(table)
	var result *gorm.DB
	if expected == 0 {
		fields := map[string]any{}
		for k, v := range keys {
			fields[k] = v
		}
		fields["enabled"] = enabled
		fields["version"] = uint64(1)
		result = query.Clauses(clause.OnConflict{DoNothing: true}).Create(fields)
	} else {
		result = query.Where(keys).Where("version=?", expected).Updates(map[string]any{"enabled": enabled, "version": expected + 1})
	}
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return ErrCatalogVersion
	}
	return nil
}

// RequireModelForActivation checks the current model and every upstream grant.
func (s CommerceCatalog) RequireModelForActivation(ctx context.Context, operator, model string) error {
	m, err := s.PublicModel(ctx, model)
	if err != nil {
		return err
	}
	err = s.requireModelAuthorization(ctx, operator, m, false)
	if errors.Is(err, ErrModelNotVisible) {
		return ErrModelAuthorizationRequired
	}
	if err != nil {
		return err
	}
	if !m.Enabled {
		return ErrPublicModelDisabled
	}
	return nil
}

func (s CommerceCatalog) requireModelAuthorization(ctx context.Context, operator string, m PublicModel, requireEnabled bool) error {
	if m.ArchivedAt != nil || requireEnabled && !m.Enabled {
		return ErrModelNotVisible
	}
	poolID := m.PoolID
	if poolID == "" {
		var err error
		if poolID, err = s.PoolIDForModel(ctx, m.ID); err != nil {
			return err
		}
	}
	return s.RequirePoolAuthorization(ctx, operator, poolID)
}

// Routes checks brand, ancestor authorizations, self listing, public capability,
// upstream identity, and the parameters each candidate can execute.
// It does not inspect parent listings: authorizing supply is separate from retail.
func (s CommerceCatalog) Routes(ctx context.Context, brand, operator string, r modelruntime.Request) ([]UpstreamModel, error) {
	routed, err := s.chooseRouteOperation(ctx, brand, operator, r.PublicModel, r, nil)
	return routed.upstreams, err
}

func (s CommerceCatalog) routableModel(ctx context.Context, brand, operator, modelID string) (PublicModel, error) {
	if s.Operators == nil {
		return PublicModel{}, ErrCatalogForbidden
	}
	o, e := s.Operators.CatalogOperator(ctx, operator)
	if e != nil {
		return PublicModel{}, e
	}
	if o.BrandID != brand {
		return PublicModel{}, ErrCatalogForbidden
	}
	m, e := s.PublicModel(ctx, modelID)
	if e != nil {
		return PublicModel{}, e
	}
	if e = s.requireModelAuthorization(ctx, operator, m, true); e != nil {
		return PublicModel{}, e
	}
	listing, e := s.PoolListing(ctx, operator, m.PoolID)
	if e != nil {
		return PublicModel{}, e
	}
	if !listing.Enabled {
		return PublicModel{}, ErrModelNotVisible
	}
	return m, nil
}

type routedOperation struct {
	upstreams  []UpstreamModel
	selections map[string]RouteSelection
}

// Each accepted quote uses one billing operation for its full list of fallback
// suppliers. A compatible operation can be tried before locking in those terms.
func (s CommerceCatalog) chooseRouteOperation(ctx context.Context, brand, operator, modelID string, r modelruntime.Request, qualify func(routedOperation) error) (routedOperation, error) {
	m, e := s.routableModel(ctx, brand, operator, modelID)
	if e != nil {
		return routedOperation{}, e
	}
	operations := requestOperations(m.Capabilities, r)
	if len(operations) == 0 {
		return routedOperation{}, modelruntime.ErrUnsupported
	}
	upstreams, e := s.eligibleUpstreams(ctx, m, false)
	if e != nil {
		return routedOperation{}, e
	}
	// Messages and Gemini can use either of the two text operations. Pick a
	// compatible native endpoint before committing to one operation's price.
	if len(operations) > 1 {
		if preferred := nativeTextOperation(upstreams, r.WireProtocol(), r.Stream); preferred != "" {
			for i, op := range operations {
				if op == preferred {
					operations[0], operations[i] = op, operations[0]
					break
				}
			}
		}
	}
	var conversionErr, priceErr error
	for _, op := range operations {
		routed, err := selectUpstreams(upstreams, r, op)
		if err != nil && conversionErr == nil {
			conversionErr = err
		}
		if len(routed.upstreams) == 0 {
			continue
		}
		if qualify == nil {
			return routed, nil
		}
		if err = qualify(routed); err == nil {
			return routed, nil
		}
		if !errors.Is(err, ErrPriceUnavailable) {
			return routedOperation{}, err
		}
		priceErr = err
	}
	if priceErr != nil {
		return routedOperation{}, priceErr
	}
	cooling, err := s.eligibleUpstreams(ctx, m, true)
	if err != nil {
		return routedOperation{}, err
	}
	for _, op := range operations {
		if routed, _ := selectUpstreams(cooling, r, op); len(routed.upstreams) > 0 {
			return routedOperation{}, ErrRouteUnavailable
		}
	}
	if conversionErr != nil {
		return routedOperation{}, conversionErr
	}
	return routedOperation{}, modelruntime.ErrUnsupported
}

func requestOperations(offered []modelruntime.Capability, r modelruntime.Request) []modelruntime.Operation {
	var operations []modelruntime.Operation
	if operationOffered(offered, r) {
		operations = append(operations, r.Operation)
	}
	if (r.Operation == modelruntime.Chat || r.Operation == modelruntime.Messages) && upstreamOffers(offered, modelruntime.Responses) {
		operations = append(operations, modelruntime.Responses)
	}
	if r.Operation == modelruntime.Messages && upstreamOffers(offered, modelruntime.Chat) {
		operations = append(operations, modelruntime.Chat)
	}
	if len(operations) == 0 && r.Operation == modelruntime.Chat {
		if op := r.GeminiImageOperation(); op != "" && upstreamOffers(offered, op) {
			operations = append(operations, op)
		}
	}
	return operations
}

// PrepareRouteRequest uses a projection for authorization and measurement only.
// Direct calls always retain the caller's native request alongside it.
func PrepareRouteRequest(r modelruntime.Request, op modelruntime.Operation, direct bool) (modelruntime.Request, error) {
	if r.RequiresDirect() && !direct {
		return r, modelruntime.ErrUnsupported
	}
	if r.Operation != op && op.IsImage() && (!direct || r.Operation != modelruntime.Chat || r.GeminiImageOperation() != op) {
		return r, modelruntime.ErrUnsupported
	}
	if direct && r.Operation != op && len(r.WebSocketInput) == 0 {
		r.ClientProtocol, r.Operation = r.Operation, op
		return r, nil
	}
	if r.Operation == op {
		return r, nil
	}
	if r.Operation == modelruntime.Messages {
		return modelruntime.MessagesForOperation(r, op)
	}
	return modelruntime.ResponsesFromClient(r)
}

// One operation, one price snapshot. A converted fallback must never inherit
// either the wire mode or the transformed payload of a preceding attempt.
func selectUpstreams(upstreams []UpstreamModel, r modelruntime.Request, op modelruntime.Operation) (routedOperation, error) {
	out := routedOperation{selections: map[string]RouteSelection{}}
	type projection struct {
		request modelruntime.Request
		err     error
	}
	prepared := map[bool]projection{}
	var conversionErr error
	for _, u := range upstreams {
		if !upstreamOffers(u.Capabilities, op) {
			continue
		}
		u.Direct = r.CanPassThrough(u.Provider, op, u.NativeProtocols)
		p, ok := prepared[u.Direct]
		if !ok {
			p.request, p.err = PrepareRouteRequest(r, op, u.Direct)
			prepared[u.Direct] = p
		}
		if p.err != nil {
			conversionErr = p.err
			continue
		}
		if selected, err := SelectRoute(u, p.request); err == nil {
			out.upstreams = append(out.upstreams, u)
			out.selections[u.ID] = selected
		} else if modelruntime.UnsupportedParameterName(err) != "" {
			conversionErr = err
		}
	}
	sort.SliceStable(out.upstreams, func(i, j int) bool { return routeLess(out.upstreams[i], out.upstreams[j], nil) })
	return out, conversionErr
}

// eligibleUpstreams shares the operational route checks with the public catalog.
func (s CommerceCatalog) eligibleUpstreams(ctx context.Context, m PublicModel, includeCooling bool) ([]UpstreamModel, error) {
	var rows []struct {
		Definition   json.RawMessage
		UnknownUsage int
	}
	routeReady := "(h.open_until IS NULL OR h.open_until<=clock_timestamp())"
	if includeCooling {
		routeReady = "true"
	}
	if e := s.DB.WithContext(ctx).Table("tokenhub_upstreams u").Select("u.definition, COALESCE(h.unknown_usage,0) AS unknown_usage").
		Joins("JOIN tokenhub_provider_credentials c ON c.id=u.definition->>'credential_id' AND c.provider_id=u.provider_id AND c.enabled").
		Joins("LEFT JOIN tokenhub_route_health h ON h.upstream_id=u.id").
		Where("u.public_model_id=? AND u.definition->>'enabled'='true' AND u.definition->>'healthy'='true' AND u.definition->>'identity'=?", m.ID, m.Identity).
		Where(routeReady).
		Order("u.id").Scan(&rows).Error; e != nil {
		return nil, e
	}
	out := make([]UpstreamModel, 0, len(rows))
	for _, row := range rows {
		var u UpstreamModel
		if e := json.Unmarshal(row.Definition, &u); e != nil {
			return nil, e
		}
		u.MeteringDegraded = row.UnknownUsage >= standardCircuitLimits().UnknownUsageThreshold
		prepareRouteCapabilities(&u, m)
		if len(u.Capabilities) > 0 {
			out = append(out, u)
		}
	}
	return out, nil
}

func prepareRouteCapabilities(u *UpstreamModel, m PublicModel) {
	u.Direct = false // set only for this specific request on an admitted candidate
	for i, c := range u.Capabilities {
		p, ok := m.Billing[c.Operation]
		if !ok {
			p = modelruntime.DefaultBilling(c.Operation)
		}
		u.Capabilities[i] = p.Capability(c.Operation, c.Streaming)
	}
}

// SelectCapability returns the exact verified capability admitted for a request.
func SelectCapability(u UpstreamModel, r modelruntime.Request) (modelruntime.Capability, error) {
	if !u.Direct && !r.SupportsProtocolFor(u.Provider) {
		return modelruntime.Capability{}, r.ConversionError()
	}
	if !u.Direct && r.Operation == modelruntime.Responses && r.ClientProtocol != "" && !supportsResponsesBridge(r.PublicModel, u, r.ClientProtocol) {
		return modelruntime.Capability{}, modelruntime.ErrUnsupported
	}
	var mismatch error = modelruntime.ErrUnsupported
	for _, c := range u.Capabilities {
		if r.IsGeminiImage() && (!u.Direct || u.Provider != "gemini" || !c.GeminiImageCount()) {
			continue
		}
		a := modelruntime.Attempt{Direct: u.Direct, ID: "validate", RequestID: r.ID, UpstreamID: "validate", CredentialID: "validate", PublicModel: r.PublicModel, UpstreamModel: "validate", Deadline: time.Now().Add(time.Minute), Capability: c}
		if err := modelruntime.ValidateRequest(a, r); err == nil {
			return c, nil
		} else if modelruntime.UnsupportedParameterName(err) != "" {
			mismatch = err
		}
	}
	return modelruntime.Capability{}, mismatch
}

func supportsResponsesBridge(publicModel string, route UpstreamModel, client modelruntime.Operation) bool {
	family := modelProtocolFamily(publicModel, route)
	return client == modelruntime.Messages && family == "anthropic" || client == modelruntime.Chat && family == "gemini"
}

type RouteSelection struct {
	Capability modelruntime.Capability
	Request    modelruntime.Request
}

// SelectRoute validates the priced capability of an eligible candidate.
func SelectRoute(u UpstreamModel, r modelruntime.Request) (RouteSelection, error) {
	selection := RouteSelection{Request: r}
	var err error
	selection.Capability, err = SelectCapability(u, selection.Request)
	return selection, err
}

func (s CommerceCatalog) EffectivePriceVersions(ctx context.Context, scope PriceScope, model string, at time.Time) ([]PriceVersion, error) {
	return s.effectivePriceVersions(ctx, scope, model, at, "")
}

func (s CommerceCatalog) effectivePriceVersions(ctx context.Context, scope PriceScope, model string, at time.Time, excluded ...string) ([]PriceVersion, error) {
	var rows []catalogJSONRow
	// Keep the newest regular exception, including an explicit return to the
	// pool, plus active promotions so the resolver can detect an overlap.
	e := s.DB.WithContext(ctx).Raw(`(
 SELECT p.id,p.definition FROM tokenhub_model_price_versions p
 WHERE p.scope_key=? AND p.public_model_id=? AND p.layer='regular' AND p.effective_at<=?
 AND (p.ends_at IS NULL OR p.ends_at>?) AND p.definition->>'published'='true' AND p.id NOT IN ?
 ORDER BY p.effective_at DESC LIMIT 1
)
UNION ALL
SELECT id,definition FROM tokenhub_model_price_versions
 WHERE scope_key=? AND public_model_id=? AND layer='promotion' AND effective_at<=?
 AND ends_at>? AND definition->>'published'='true' AND id NOT IN ?`, scope.Key(), model, at, at, excluded, scope.Key(), model, at, at, excluded).Scan(&rows).Error
	if e != nil {
		return nil, e
	}
	out := make([]PriceVersion, 0, len(rows))
	hasRegularException := false
	for _, row := range rows {
		var v PriceVersion
		if e = json.Unmarshal(row.Definition, &v); e != nil {
			return nil, e
		}
		out = append(out, v)
		hasRegularException = hasRegularException || v.Layer == "regular" && v.Rule.Mode != "inherit"
	}
	if model != "*" && !hasRegularException {
		inherited, err := s.inheritedPoolVersion(ctx, scope, model, at, excluded...)
		if err != nil {
			return nil, err
		}
		if inherited.ID != "" {
			out = append(out, inherited)
		}
	}
	return out, nil
}

func (s CommerceCatalog) HasPriceHistory(ctx context.Context, scope PriceScope, model string) (bool, error) {
	return s.hasPriceHistoryAt(ctx, scope, model, time.Now().UTC())
}

func (s CommerceCatalog) hasPriceHistoryAt(ctx context.Context, scope PriceScope, model string, at time.Time) (bool, error) {
	var exists bool
	err := s.DB.WithContext(ctx).Raw(`SELECT EXISTS (SELECT 1 FROM tokenhub_model_price_versions
 WHERE definition->>'published'='true' AND scope_key=? AND (public_model_id=? OR ?='*'))`, scope.Key(), model, model).Scan(&exists).Error
	if err != nil || exists || model == "*" {
		return exists, err
	}
	pool, err := s.PoolIDForModel(ctx, model)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err = s.RequirePoolAuthorization(ctx, scope.SellerID, pool); errors.Is(err, ErrModelNotVisible) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	_, err = s.ResolveInheritedPoolPrice(ctx, scope, model, at)
	if errors.Is(err, ErrPriceUnavailable) {
		return false, nil
	}
	return err == nil, err
}

type ModelQuote struct {
	Billing         modelruntime.Capability `json:"billing"`
	CatalogVersion  uint64                  `json:"catalog_version"`
	ModelID         string                  `json:"model_id"`
	AcceptedAt      time.Time               `json:"accepted_at"`
	Retail          ResolvedPrice           `json:"retail"`
	Bounds          map[string]string       `json:"bounds"`
	Candidates      []UpstreamModel         `json:"-"`
	PreparedRequest *modelruntime.Request   `json:"-"`
}

// Quote pins one platform price and computes a safe hold across eligible routes.
func (s CommerceCatalog) Quote(ctx context.Context, brand, operator string, r modelruntime.Request, at time.Time) (ModelQuote, error) {
	return s.QuoteModel(ctx, brand, operator, r.PublicModel, r, at)
}

// QuoteModel uses an already resolved internal ID while the runtime request
// retains the customer's call name for provider bridges and response bodies.
func (s CommerceCatalog) QuoteModel(ctx context.Context, brand, operator, modelID string, r modelruntime.Request, at time.Time) (ModelQuote, error) {
	revision, e := s.LockRevision(ctx)
	if e != nil {
		return ModelQuote{}, e
	}
	var q ModelQuote
	var retail ResolvedPrice
	var priceErr error
	loadedPrices := false
	routed, e := s.chooseRouteOperation(ctx, brand, operator, modelID, r, func(candidate routedOperation) error {
		if !loadedPrices {
			retail, priceErr = (PriceResolver{Source: s}).Resolve(ctx, s.ServiceScope(), modelID, at)
			loadedPrices = true
		}
		if priceErr != nil {
			return priceErr
		}
		q = ModelQuote{CatalogVersion: revision, ModelID: modelID, AcceptedAt: at, Candidates: candidate.upstreams, Bounds: map[string]string{}}
		return applyQuotePrices(&q, candidate, retail)
	})
	if e != nil {
		return ModelQuote{}, e
	}
	if e = s.rankRoutes(ctx, &q); e != nil {
		return ModelQuote{}, e
	}
	first := routed.selections[q.Candidates[0].ID]
	q.Billing = first.Capability
	if first.Request.Operation != r.Operation {
		q.PreparedRequest = &first.Request
	}
	return q, nil
}

func applyQuotePrices(q *ModelQuote, routed routedOperation, retail ResolvedPrice) error {
	for _, u := range routed.upstreams {
		cap := routed.selections[u.ID].Capability
		for key, raw := range cap.BillableBounds {
			n, e := PriceDecimal(raw)
			if e != nil {
				return e
			}
			prev, e := PriceDecimal(q.Bounds[key])
			if e != nil || n.Cmp(prev) > 0 {
				q.Bounds[key] = raw
			}
		}
	}
	retail = activePrice(retail.pinWindow(), q.Bounds)
	for _, u := range routed.upstreams {
		if e := checkMeterPrices(retail, routed.selections[u.ID].Capability); e != nil {
			return e
		}
	}
	initial := routed.selections[routed.upstreams[0].ID].Capability
	if _, e := retail.EstimateCharge(initial.Billing, q.Bounds); e != nil {
		return e
	}
	q.Retail = retail
	return nil
}

func checkMeterPrices(price ResolvedPrice, capability modelruntime.Capability) error {
	for _, rule := range capability.UsageRules {
		if capability.Billing != nil && modelruntime.IsCacheWriteComponent(rule.Component) {
			if rate, exists := price.matchingRate(rule.Component); exists && rate.Unit != rule.Unit {
				return fmt.Errorf("%w: incompatible metering unit for %s", ErrPriceUnavailable, rule.Component)
			}
			continue
		}
		if !componentCovers(price.Components, rule.Component, rule.Unit) {
			return fmt.Errorf("%w: unpriced metering component %s", ErrPriceUnavailable, rule.Component)
		}
	}
	return nil
}

// PublishPrice requires a caller's coverage computation in the same transaction.
// The validator must lock/check the authoritative coverage version; simply
// returning nil without checking coverage is not an acceptable integration.
func (s CommerceCatalog) PublishPrice(ctx context.Context, actor string, v PriceVersion) error {
	return s.mutate(ctx, func(tx CommerceCatalog) error { return tx.publishPrice(ctx, actor, v) })
}
func (s CommerceCatalog) publishPrice(ctx context.Context, actor string, v PriceVersion) error {
	if !s.platform(actor) || v.Scope != s.ServiceScope() || v.PoolID != "" || v.Official {
		return ErrCatalogForbidden
	}
	if e := validatePriceDefinition(v); e != nil {
		return e
	}
	if v.ModelID != "*" {
		model, e := s.PublicModel(ctx, v.ModelID)
		if e != nil {
			return e
		}
		if model.ArchivedAt != nil && !applying(ctx) {
			return ErrPublicModelArchived
		}
		if e = s.requireUnpairedPrice(ctx, model, v); e != nil {
			return e
		}
	}
	if !v.Published {
		return ErrChangeNotice
	}
	exists, e := s.hasPriceHistoryAt(ctx, v.Scope, v.ModelID, v.EffectiveAt.UTC().Truncate(time.Microsecond).Add(-time.Microsecond))
	if e != nil {
		return e
	}
	if exists {
		if e = s.requirePriceNotice(ctx, v); e != nil {
			return e
		}
	}
	// Verify the exact announced request before adding system-derived bridge
	// meters or normalizing resolution IDs for a pending measuring contract.
	if v.ModelID != "*" && v.Rule.Mode == "manual" {
		if e := s.syncResolutionPrices(ctx, actor, &v); e != nil {
			return e
		}
		if e := ValidatePriceVersion(v); e != nil {
			return e
		}
	}

	if e := s.validatePriceScope(ctx, actor, v); e != nil {
		return e
	}
	return s.insertPriceVersion(ctx, v)
}

func validatePriceDefinition(v PriceVersion) error {
	if e := ValidatePriceVersion(v); e != nil {
		return e
	}
	for _, rate := range v.Rule.Components {
		if modelruntime.IsCacheWriteComponent(rate.Key) && rate.Unit != "token" {
			return ErrInvalidInput
		}
	}
	return nil
}

func (s CommerceCatalog) ServiceScope() PriceScope {
	return PriceScope{Kind: "retail", SellerID: s.PlatformOperatorID}
}
func (s CommerceCatalog) validatePriceScope(_ context.Context, actor string, v PriceVersion) error {
	if !s.platform(actor) || v.Scope != s.ServiceScope() || v.Rule.Follow != nil {
		return ErrCatalogForbidden
	}
	return nil
}

func (s CommerceCatalog) validatePromotionWindow(ctx context.Context, v PriceVersion) error {
	if v.Layer != "promotion" {
		return nil
	}
	var count int64
	err := s.DB.WithContext(ctx).Table("tokenhub_model_price_versions").Where("definition->>'published'='true' AND scope_key=? AND public_model_id=? AND layer='promotion' AND effective_at<? AND (ends_at IS NULL OR ends_at>?)", v.Scope.Key(), v.ModelID, *v.EndsAt, v.EffectiveAt).Count(&count).Error
	if err != nil {
		return err
	}
	if count > 0 {
		return errPromotionOverlap
	}
	return nil
}

var errPromotionOverlap = errors.New("overlapping model promotions")

func (s CommerceCatalog) insertPriceVersion(ctx context.Context, v PriceVersion) error {
	tx := s.DB.WithContext(ctx)
	if e := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", v.Scope.Key()+":"+v.ModelID).Error; e != nil {
		return e
	}
	if e := s.validatePromotionWindow(ctx, v); e != nil {
		return e
	}
	raw, e := json.Marshal(v)
	if e != nil {
		return e
	}
	row := map[string]any{"id": v.ID, "scope_key": v.Scope.Key(), "public_model_id": v.ModelID, "layer": v.Layer, "effective_at": v.EffectiveAt, "ends_at": v.EndsAt, "definition": string(raw)}
	if v.ModelID == "*" {
		version, err := s.PoolPriceRevision(ctx, v.Scope.SellerID, DefaultModelPoolID)
		if err != nil {
			return err
		}
		row["pool_id"], row["pool_revision"] = DefaultModelPoolID, version+1
	}
	guardPrice(ctx, row)
	return tx.Table("tokenhub_model_price_versions").Create(row).Error
}
