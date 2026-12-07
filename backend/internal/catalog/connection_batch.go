package catalog

import (
	"context"
	"strings"

	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

const MaxSupplierModelBatch = 200

type SupplierModelBatchOptions struct {
	ConnectionID    string
	Name            string
	BaseURL         string
	APIKey          string
	Adapter         string
	ExpectedVersion *uint64
	Models          []SupplierModel
}

type SupplierModelBatchItem struct {
	Model   string `json:"model"`
	Adapter string `json:"adapter"`
	Status  string `json:"status"`
	ID      string `json:"id"`
}

type SupplierModelBatchResult struct {
	ConnectionID string                   `json:"connection_id"`
	Items        []SupplierModelBatchItem `json:"items"`
}

func SupplierAdapterSupports(adapter string, operation modelruntime.Operation) bool {
	if !publicOperation(operation) {
		return false
	}
	switch adapter {
	case "openai", "gemini":
		return true
	case "anthropic":
		return operation == modelruntime.Chat || operation == modelruntime.Responses
	case "openrouter":
		return operation == modelruntime.Chat || operation == modelruntime.Responses || operation == modelruntime.Embedding ||
			operation == modelruntime.Speech || operation == modelruntime.Transcription
	case "elevenlabs":
		return operation == modelruntime.Speech || operation == modelruntime.Transcription
	default:
		return false
	}
}

func SupplierAdapterSupportsStreaming(adapter string, operation modelruntime.Operation) bool {
	if !SupplierAdapterSupports(adapter, operation) {
		return false
	}
	switch operation {
	case modelruntime.Chat, modelruntime.Responses:
		return true
	case modelruntime.Image, modelruntime.ImageEdit:
		return adapter == "openai"
	case modelruntime.Speech:
		return adapter != "openrouter"
	case modelruntime.Transcription:
		return adapter == "openai" || adapter == "gemini"
	default:
		return false
	}
}

type supplierBatchIdentity struct{ adapter, model string }

// SaveSupplierModelBatch creates supplier models and their credential scope
// together. Existing models keep their configuration and existing bindings.
func (s CommerceCatalog) SaveSupplierModelBatch(ctx context.Context, actor string, in SupplierModelBatchOptions) (SupplierModelBatchResult, error) {
	var result SupplierModelBatchResult
	if !s.platform(actor) {
		return result, ErrCatalogForbidden
	}
	if len(in.Models) == 0 || len(in.Models) > MaxSupplierModelBatch {
		return result, ErrInvalidInput
	}
	for _, row := range in.Models {
		if row.Model == "" || SupplierRuntimeModel(row.Provider, row.Model) != row.Model || len(row.Capabilities) == 0 {
			return result, ErrInvalidInput
		}
		for _, capability := range row.Capabilities {
			if !SupplierAdapterSupports(row.Provider, capability.Operation) ||
				capability.Streaming && !SupplierAdapterSupportsStreaming(row.Provider, capability.Operation) {
				return result, ErrInvalidInput
			}
		}
	}
	err := s.mutateIfChanged(ctx, func(tx CommerceCatalog) (bool, error) {
		conn, changed, err := tx.supplierBatchConnection(ctx, actor, in)
		if err != nil {
			return false, err
		}
		secret, err := tx.SupplierConnectionSecret(ctx, actor, conn)
		if err != nil {
			return false, err
		}
		if len(secret) >= 8 && (strings.Contains(conn.Name, secret) || strings.Contains(conn.BaseURL, secret)) {
			return false, ErrInvalidInput
		}
		configured, _, err := tx.legacySupplierDefinitions(ctx, conn.CredentialID)
		if err != nil {
			return false, err
		}
		ids := make(map[supplierBatchIdentity]string, len(configured)+len(in.Models))
		for _, row := range configured {
			key := supplierBatchIdentity{row.Provider, SupplierRuntimeModel(row.Provider, row.Model)}
			if ids[key] == "" {
				ids[key] = row.ID
			}
		}
		result.ConnectionID = conn.ID
		result.Items = make([]SupplierModelBatchItem, 0, len(in.Models))
		for _, row := range in.Models {
			if row.Model == secret || row.SourceModel == secret || len(secret) >= 8 &&
				(strings.Contains(row.Model, secret) || strings.Contains(row.SourceModel, secret)) {
				return false, ErrInvalidInput
			}
			key := supplierBatchIdentity{row.Provider, row.Model}
			item := SupplierModelBatchItem{Model: row.Model, Adapter: row.Provider, Status: "existing", ID: ids[key]}
			if item.ID == "" {
				row.ID, row.CredentialID, row.Enabled = uuid.NewString(), conn.CredentialID, true
				row.BaseURL, err = supplierConnectionModelBase(conn, row.Provider)
				if err != nil {
					return false, err
				}
				if err := tx.saveSupplierModel(ctx, actor, row, 0); err != nil {
					return false, err
				}
				changed = true
				ids[key], item.ID, item.Status = row.ID, row.ID, "created"
			}
			result.Items = append(result.Items, item)
		}
		return changed, nil
	})
	if err != nil {
		return SupplierModelBatchResult{}, err
	}
	return result, nil
}

func (s CommerceCatalog) supplierBatchConnection(ctx context.Context, actor string, in SupplierModelBatchOptions) (SupplierConnection, bool, error) {
	adapter := in.Adapter
	if adapter == "" {
		adapter = in.Models[0].Provider
	}
	save := SupplierConnectionInput{ID: in.ConnectionID, Name: in.Name, BaseURL: in.BaseURL, Adapter: adapter, APIKey: in.APIKey}
	if in.ConnectionID == "" {
		if in.ExpectedVersion != nil && *in.ExpectedVersion != 0 {
			return SupplierConnection{}, false, ErrCatalogVersion
		}
		conn, err := s.saveSupplierConnection(ctx, actor, save)
		return conn, err == nil, err
	}
	current, err := s.LockSupplierConnection(ctx, actor, in.ConnectionID)
	if err != nil {
		return SupplierConnection{}, false, err
	}
	if !current.Enabled {
		return SupplierConnection{}, false, ErrInvalidInput
	}
	if in.ExpectedVersion != nil && current.Version != *in.ExpectedVersion {
		return SupplierConnection{}, false, ErrCatalogVersion
	}
	if !current.Legacy && strings.TrimSpace(in.BaseURL) == "" && strings.TrimSpace(in.APIKey) == "" && strings.TrimSpace(in.Name) == "" {
		return current, false, nil
	}
	if current.Adapter != "" {
		save.Adapter = current.Adapter
	}
	if strings.TrimSpace(save.BaseURL) == "" {
		save.BaseURL = current.BaseURL
	}
	if strings.TrimSpace(save.Name) == "" {
		save.Name = current.Name
	}
	if !current.Legacy && in.ExpectedVersion == nil && (save.APIKey != "" || save.Name != current.Name) {
		return SupplierConnection{}, false, ErrCatalogVersion
	}
	save.ExpectedVersion = current.Version
	conn, err := s.saveSupplierConnection(ctx, actor, save)
	return conn, err == nil && conn.Version != current.Version, err
}
