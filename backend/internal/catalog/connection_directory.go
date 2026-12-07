package catalog

import (
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const MaxSupplierDirectoryModels = 5000

type SupplierConnectionVerification struct {
	Operation modelruntime.Operation `json:"operation"`
	Status    string                 `json:"status"`
	Code      string                 `json:"code,omitempty"`
	CheckedAt time.Time              `json:"checked_at"`
}

type SupplierConnectionModel struct {
	ID                 string                           `json:"id"`
	Model              string                           `json:"model"`
	SourceModel        string                           `json:"source_model"`
	Source             string                           `json:"source"`
	Adapter            string                           `json:"adapter"`
	BaseURL            string                           `json:"base_url,omitempty"`
	Capabilities       []modelruntime.Capability        `json:"capabilities"`
	CapabilitySource   string                           `json:"capability_source"`
	InputModalities    []string                         `json:"input_modalities,omitempty"`
	OutputModalities   []string                         `json:"output_modalities,omitempty"`
	InputTokenLimit    int64                            `json:"input_token_limit,omitempty"`
	OutputTokenLimit   int64                            `json:"output_token_limit,omitempty"`
	ContextLength      int64                            `json:"context_length,omitempty"`
	PublicModelID      string                           `json:"public_model_id,omitempty"`
	SupplierModelID    string                           `json:"supplier_model_id,omitempty"`
	ReferenceProvider  string                           `json:"reference_provider,omitempty"`
	ReferenceModel     string                           `json:"reference_model,omitempty"`
	Version            uint64                           `json:"version"`
	VerifiedAt         *time.Time                       `json:"verified_at,omitempty"`
	VerificationStatus string                           `json:"verification_status,omitempty"`
	VerificationCode   string                           `json:"verification_code,omitempty"`
	VerifiedOperation  modelruntime.Operation           `json:"verified_operation,omitempty"`
	Verifications      []SupplierConnectionVerification `json:"verifications,omitempty"`
}

type supplierDirectoryRow struct {
	ID                            string
	Definition                    json.RawMessage
	Manual                        bool
	DirectoryCredentialVersion    uint64
	VerificationCredentialVersion uint64
	VerificationBaseURL           string
	Version                       uint64
}

func (s CommerceCatalog) SupplierConnectionModels(ctx context.Context, actor, connectionID string) ([]SupplierConnectionModel, error) {
	_, models, err := s.SupplierConnectionInventory(ctx, actor, connectionID)
	return models, err
}

func (s CommerceCatalog) SupplierConnectionInventory(ctx context.Context, actor, connectionID string) (SupplierConnection, []SupplierConnectionModel, error) {
	conn, err := s.SupplierConnection(ctx, actor, connectionID)
	if err != nil {
		return conn, nil, err
	}
	models, _, err := s.supplierConnectionDirectory(ctx, conn)
	return conn, models, err
}

func (s CommerceCatalog) supplierConnectionDirectory(ctx context.Context, conn SupplierConnection) ([]SupplierConnectionModel, map[string]supplierDirectoryRow, error) {
	configured, upstreams, err := s.legacySupplierDefinitions(ctx, conn.CredentialID)
	if err != nil {
		return nil, nil, err
	}
	var records []supplierDirectoryRow
	if err := s.DB.WithContext(ctx).Table("tokenhub_supplier_connection_models").Where("connection_id=?", conn.ID).Order("id").Find(&records).Error; err != nil {
		return nil, nil, err
	}
	result := make([]SupplierConnectionModel, 0, len(records)+len(configured))
	stored := make(map[string]supplierDirectoryRow, len(records))
	routes := make(map[string][]UpstreamModel)
	for _, route := range upstreams {
		routes[route.SupplierModelID] = append(routes[route.SupplierModelID], route)
	}
	existing := make(map[string]SupplierConnectionModel, len(configured)+len(routes[""]))
	for _, supplier := range configured {
		row := SupplierConnectionModel{
			ID: supplier.ID, Model: supplier.Model, SourceModel: supplier.Model, Source: "legacy",
			Adapter: supplier.Provider, BaseURL: supplierRouteBase(supplier.BaseURL, supplier.Provider), Capabilities: supplierCapabilities(supplier.Capabilities),
			CapabilitySource: "configured", SupplierModelID: supplier.ID, Version: supplier.Version,
		}
		if supplier.SourceModel != "" {
			row.SourceModel = supplier.SourceModel
		}
		if len(routes[supplier.ID]) == 1 {
			row.PublicModelID = routes[supplier.ID][0].PublicModelID
		}
		row.ReferenceProvider, row.ReferenceModel = supplier.ReferenceProvider, supplier.ReferenceModel
		if row.ReferenceProvider == "" && supplier.PricingReference != "" {
			row.ReferenceProvider, row.ReferenceModel = supplier.CostProvider, supplier.CostModel
		}
		existing[row.ID] = row
	}
	for _, route := range routes[""] {
		row := SupplierConnectionModel{
			ID: "legacy:" + route.ID, Model: route.Model, SourceModel: route.Model, Source: "legacy",
			Adapter: route.Provider, BaseURL: legacyUpstreamBase(route), Capabilities: supplierCapabilities(route.Capabilities),
			CapabilitySource: "configured", PublicModelID: route.PublicModelID, Version: route.Version,
		}
		existing[row.ID] = row
	}
	for _, record := range records {
		stored[record.ID] = record
		var row SupplierConnectionModel
		if err := json.Unmarshal(record.Definition, &row); err != nil {
			return nil, nil, err
		}
		row.Version = record.Version
		row.BaseURL, _ = supplierConnectionModelBase(conn, row.Adapter)
		legacy, found := existing[row.ID]
		if row.SupplierModelID != "" {
			if linked, ok := existing[row.SupplierModelID]; ok {
				legacy, found = linked, true
			}
		}
		// A configured line can continue to be audited after rotation or removal
		// from the supplier directory.
		if record.DirectoryCredentialVersion != conn.CredentialVersion {
			if found && (!record.Manual || row.Source == "directory") {
				row.Source, row.CapabilitySource, row.Capabilities = legacy.Source, legacy.CapabilitySource, legacy.Capabilities
			} else if !record.Manual {
				continue
			} else if row.Source == "directory" {
				row.Source, row.CapabilitySource = "manual", "inferred"
				row.Capabilities = []modelruntime.Capability{}
			}
			row.InputModalities, row.OutputModalities = nil, nil
			row.InputTokenLimit, row.OutputTokenLimit, row.ContextLength = 0, 0, 0
		}
		if found {
			row.BaseURL = legacy.BaseURL
			if row.PublicModelID == "" {
				row.PublicModelID = legacy.PublicModelID
			}
			if row.SupplierModelID == "" {
				row.SupplierModelID = legacy.SupplierModelID
			}
			if row.ReferenceProvider == "" {
				row.ReferenceProvider, row.ReferenceModel = legacy.ReferenceProvider, legacy.ReferenceModel
			}
			delete(existing, legacy.ID)
			if legacy.Adapter != row.Adapter || legacy.Model != row.Model {
				row.Adapter, row.SourceModel, row.Model = legacy.Adapter, legacy.SourceModel, legacy.Model
				row.Source, row.CapabilitySource, row.Capabilities = legacy.Source, legacy.CapabilitySource, legacy.Capabilities
				clearSupplierVerification(&row)
			}
		}
		if !modelruntime.SameProviderOrigin(conn.BaseURL, row.BaseURL) ||
			record.VerificationCredentialVersion != conn.CredentialVersion || record.VerificationBaseURL != row.BaseURL {
			clearSupplierVerification(&row)
		}
		result = append(result, row)
	}
	for _, row := range existing {
		result = append(result, row)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Model == result[j].Model {
			return result[i].ID < result[j].ID
		}
		return result[i].Model < result[j].Model
	})
	return result, stored, nil
}

// StoreSupplierConnectionDirectory records the outcome of an explicit lookup.
// Only a complete successful response replaces the previous directory.
func (s CommerceCatalog) StoreSupplierConnectionDirectory(ctx context.Context, actor string, selected SupplierConnection, models []SupplierConnectionModel, status string) error {
	switch status {
	case "discovered", "empty", "unsupported", "unauthorized", "failed":
	default:
		return ErrInvalidInput
	}
	if len(models) > MaxSupplierDirectoryModels || (status == "discovered") != (len(models) > 0) {
		return ErrInvalidInput
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cat := s.WithDB(tx)
		var catalogRevision uint64
		if selected.Legacy {
			var err error
			catalogRevision, err = cat.LockRevisionForWrite(ctx)
			if err != nil {
				return err
			}
		}
		conn, err := cat.LockSupplierConnection(ctx, actor, selected.ID)
		if err != nil {
			return err
		}
		if !conn.Enabled || !sameSupplierConnection(conn, selected) || conn.Revision != selected.Revision {
			return ErrCatalogVersion
		}
		if conn.Legacy {
			// A discoverable legacy connection already established the destination
			// from all configured routes; persist that scope before writing results.
			conn, err = cat.registerLegacySupplierConnection(ctx, actor, conn)
			if err != nil {
				return err
			}
			if err := tx.Table("tokenhub_catalog_revisions").Where("id='global'").Update("version", catalogRevision+1).Error; err != nil {
				return err
			}
		}
		if status == "discovered" || status == "empty" {
			if err := cat.updateSupplierDirectory(ctx, conn, models, false); err != nil {
				return err
			}
		}
		return tx.Table("tokenhub_supplier_connections").Where("credential_id=?", conn.ID).Updates(map[string]any{
			"revision": conn.Revision + 1, "discovered_at": time.Now().UTC(), "discovery_status": status,
			"discovery_credential_version": conn.CredentialVersion,
		}).Error
	})
}

func (s CommerceCatalog) AddSupplierConnectionModels(ctx context.Context, actor, connectionID string, models []SupplierConnectionModel) error {
	if len(models) == 0 || len(models) > MaxSupplierDirectoryModels {
		return ErrInvalidInput
	}
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cat := s.WithDB(tx)
		conn, err := cat.LockSupplierConnection(ctx, actor, connectionID)
		if err != nil {
			return err
		}
		if conn.Adapter == "" || !conn.Enabled {
			return ErrInvalidInput
		}
		if err := cat.updateSupplierDirectory(ctx, conn, models, true); err != nil {
			return err
		}
		return cat.bumpSupplierConnectionRevision(ctx, conn.ID)
	})
}

func (s CommerceCatalog) registerLegacySupplierConnection(ctx context.Context, actor string, conn SupplierConnection) (SupplierConnection, error) {
	if conn.Adapter == "" || conn.BaseURL == "" {
		return conn, ErrInvalidInput
	}
	conn.Version, conn.Revision, conn.Legacy = 1, 1, false
	err := s.DB.WithContext(ctx).Table("tokenhub_supplier_connections").Create(map[string]any{
		"operator_id": actor, "credential_id": conn.CredentialID, "base_url": conn.BaseURL, "adapter": conn.Adapter,
		"version": conn.Version, "revision": conn.Revision,
	}).Error
	return conn, err
}

func (s CommerceCatalog) updateSupplierDirectory(ctx context.Context, conn SupplierConnection, inputs []SupplierConnectionModel, manual bool) error {
	current, stored, err := s.supplierConnectionDirectory(ctx, conn)
	if err != nil {
		return err
	}
	byModel := make(map[string]SupplierConnectionModel, len(current))
	for _, row := range current {
		if row.Adapter != conn.Adapter {
			continue
		}
		if existing, ok := byModel[row.Model]; !ok || existing.Source == "legacy" && row.Source != "legacy" {
			byModel[row.Model] = row
		}
	}
	updated := make(map[string]bool, len(inputs))
	for _, input := range inputs {
		if input.Adapter != conn.Adapter || input.Model != SupplierRuntimeModel(conn.Adapter, input.SourceModel) || input.Model == "" {
			return ErrInvalidInput
		}
		row := byModel[input.Model]
		if row.ID == "" {
			row.ID = uuid.NewSHA1(uuid.NameSpaceOID, []byte(conn.ID+"\x00"+input.Model)).String()
		}
		if updated[row.ID] {
			continue
		}
		updated[row.ID] = true
		previous := stored[row.ID]
		record := previous
		row.Model, row.Adapter = input.Model, input.Adapter
		if manual {
			record.Manual = true
		} else {
			record.DirectoryCredentialVersion = conn.CredentialVersion
		}
		if manual && (input.CapabilitySource == "manual" || row.Source == "") ||
			!manual && !(record.Manual && row.CapabilitySource == "manual") {
			if !sameSupplierCapabilities(row.Capabilities, input.Capabilities) || row.SourceModel != input.SourceModel {
				clearSupplierVerification(&row)
				record.VerificationCredentialVersion, record.VerificationBaseURL = 0, ""
			}
			row.Source, row.SourceModel, row.Capabilities, row.CapabilitySource = input.Source, input.SourceModel, input.Capabilities, input.CapabilitySource
		}
		if !manual {
			row.InputModalities, row.OutputModalities = input.InputModalities, input.OutputModalities
			row.InputTokenLimit, row.OutputTokenLimit, row.ContextLength = input.InputTokenLimit, input.OutputTokenLimit, input.ContextLength
		}
		if _, err := s.writeSupplierDirectoryRow(ctx, conn.ID, row, record, previous); err != nil {
			return err
		}
	}
	if !manual {
		for id, record := range stored {
			if record.DirectoryCredentialVersion == conn.CredentialVersion && !updated[id] {
				if err := s.DB.WithContext(ctx).Table("tokenhub_supplier_connection_models").Where("connection_id=? AND id=?", conn.ID, id).
					Updates(map[string]any{"directory_credential_version": 0, "version": record.Version + 1}).Error; err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s CommerceCatalog) RememberSupplierConnectionAlias(ctx context.Context, actor, connectionID, modelID, publicModelID string, refs ...string) error {
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cat := s.WithDB(tx)
		conn, err := cat.LockSupplierConnection(ctx, actor, connectionID)
		if err != nil {
			return err
		}
		row, previous, err := cat.readSupplierDirectoryRow(ctx, conn, modelID)
		if err != nil {
			return err
		}
		row.PublicModelID = publicModelID
		if len(refs) > 1 {
			row.ReferenceProvider, row.ReferenceModel = refs[0], refs[1]
		}
		if len(refs) > 2 && refs[2] != "" {
			row.SupplierModelID = refs[2]
		}
		changed, err := cat.writeSupplierDirectoryRow(ctx, conn.ID, row, previous, previous)
		if err != nil {
			return err
		}
		if !changed {
			return nil
		}
		return cat.bumpSupplierConnectionRevision(ctx, conn.ID)
	})
}

func (s CommerceCatalog) RecordSupplierConnectionVerification(ctx context.Context, actor string, selected SupplierConnection, model SupplierConnectionModel, proof SupplierConnectionVerification) (SupplierConnectionModel, error) {
	var out SupplierConnectionModel
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		cat := s.WithDB(tx)
		conn, err := cat.LockSupplierConnection(ctx, actor, selected.ID)
		if err != nil {
			return err
		}
		row, previous, err := cat.readSupplierDirectoryRow(ctx, conn, model.ID)
		if err != nil {
			return err
		}
		if !conn.Enabled || !sameSupplierConnection(conn, selected) || row.Model != model.Model || row.SourceModel != model.SourceModel ||
			row.Adapter != model.Adapter || row.BaseURL != model.BaseURL || !modelruntime.SameProviderOrigin(conn.BaseURL, row.BaseURL) ||
			!sameSupplierCapabilities(row.Capabilities, model.Capabilities) {
			return ErrCatalogVersion
		}
		if !publicOperation(proof.Operation) || proof.CheckedAt.IsZero() ||
			(proof.Status != "verified" && proof.Status != "failed" && (proof.Status != "submitted" || proof.Operation != modelruntime.Video)) {
			return ErrInvalidInput
		}
		row.Verifications = slices.DeleteFunc(row.Verifications, func(v SupplierConnectionVerification) bool { return v.Operation == proof.Operation })
		row.Verifications = append(row.Verifications, proof)
		row.VerificationStatus, row.VerificationCode, row.VerifiedOperation = proof.Status, proof.Code, proof.Operation
		row.VerifiedAt = nil
		if proof.Status == "verified" {
			row.VerifiedAt = &proof.CheckedAt
		}
		record := previous
		record.VerificationCredentialVersion, record.VerificationBaseURL = conn.CredentialVersion, row.BaseURL
		changed, err := cat.writeSupplierDirectoryRow(ctx, conn.ID, row, record, previous)
		if err != nil {
			return err
		}
		out = row
		if changed {
			out.Version = max(previous.Version, row.Version) + 1
			return cat.bumpSupplierConnectionRevision(ctx, conn.ID)
		}
		return nil
	})
	return out, err
}

func (s CommerceCatalog) readSupplierDirectoryRow(ctx context.Context, conn SupplierConnection, modelID string) (SupplierConnectionModel, supplierDirectoryRow, error) {
	rows, stored, err := s.supplierConnectionDirectory(ctx, conn)
	if err != nil {
		return SupplierConnectionModel{}, supplierDirectoryRow{}, err
	}
	for _, row := range rows {
		if row.ID == modelID {
			return row, stored[row.ID], nil
		}
	}
	return SupplierConnectionModel{}, supplierDirectoryRow{}, gorm.ErrRecordNotFound
}

func (s CommerceCatalog) writeSupplierDirectoryRow(ctx context.Context, connID string, row SupplierConnectionModel, record, previous supplierDirectoryRow) (bool, error) {
	version := max(previous.Version, row.Version) + 1
	row.Version = 0
	raw, err := json.Marshal(row)
	if err != nil {
		return false, err
	}
	if previous.Manual == record.Manual && previous.DirectoryCredentialVersion == record.DirectoryCredentialVersion &&
		previous.VerificationCredentialVersion == record.VerificationCredentialVersion && previous.VerificationBaseURL == record.VerificationBaseURL {
		var old SupplierConnectionModel
		if json.Unmarshal(previous.Definition, &old) == nil {
			normalized, _ := json.Marshal(old)
			if slices.Equal(normalized, raw) {
				return false, nil
			}
		}
	}
	fields := map[string]any{"connection_id": connID, "id": row.ID, "model": row.Model, "definition": string(raw),
		"version": version, "manual": record.Manual, "directory_credential_version": record.DirectoryCredentialVersion,
		"verification_credential_version": record.VerificationCredentialVersion, "verification_base_url": record.VerificationBaseURL}
	err = s.DB.WithContext(ctx).Table("tokenhub_supplier_connection_models").Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "connection_id"}, {Name: "id"}},
		DoUpdates: clause.AssignmentColumns([]string{"model", "definition", "version", "manual", "directory_credential_version", "verification_credential_version", "verification_base_url"}),
	}).Create(fields).Error
	return err == nil, err
}

func (s CommerceCatalog) bumpSupplierConnectionRevision(ctx context.Context, id string) error {
	return s.DB.WithContext(ctx).Table("tokenhub_supplier_connections").Where("credential_id=?", id).
		UpdateColumn("revision", gorm.Expr("revision+1")).Error
}

func clearSupplierVerification(row *SupplierConnectionModel) {
	row.VerifiedAt, row.VerificationStatus, row.VerificationCode, row.VerifiedOperation, row.Verifications = nil, "", "", "", nil
}

func supplierCapabilities(input []modelruntime.Capability) []modelruntime.Capability {
	out := make([]modelruntime.Capability, 0, len(input))
	for _, cap := range input {
		if !publicOperation(cap.Operation) {
			continue
		}
		i := slices.IndexFunc(out, func(c modelruntime.Capability) bool { return c.Operation == cap.Operation })
		if i == -1 {
			out = append(out, modelruntime.Capability{Operation: cap.Operation, Streaming: cap.Streaming})
		} else if cap.Streaming {
			out[i].Streaming = true
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Operation < out[j].Operation })
	return out
}

func sameSupplierCapabilities(a, b []modelruntime.Capability) bool {
	return slices.EqualFunc(supplierCapabilities(a), supplierCapabilities(b), func(a, b modelruntime.Capability) bool {
		return a.Operation == b.Operation && a.Streaming == b.Streaming
	})
}

func SupplierRuntimeModel(adapter, raw string) string {
	if len(raw) == 0 || len(raw) > 300 {
		return ""
	}
	for _, ch := range raw {
		if !(ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || strings.ContainsRune("._:@/+~-", ch)) {
			return ""
		}
	}
	if adapter == "gemini" {
		raw = strings.TrimPrefix(raw, "models/")
		if strings.ContainsAny(raw, "/:") {
			return ""
		}
	}
	for _, part := range strings.Split(raw, "/") {
		if part == "" || part == "." || part == ".." {
			return ""
		}
	}
	return raw
}
