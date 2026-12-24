package catalog

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrSupplierConnectionInUse = errors.New("supplier credential is needed by existing requests")

type SupplierConnectionDeletion struct {
	ConnectionID        string                            `json:"connection_id"`
	Name                string                            `json:"name"`
	CredentialVersion   uint64                            `json:"credential_version"`
	DirectoryModelCount int64                             `json:"directory_model_count"`
	SupplierModelCount  int                               `json:"supplier_model_count"`
	RouteCount          int                               `json:"route_count"`
	PublicModelCount    int                               `json:"public_model_count"`
	PublicModels        []SupplierConnectionDeletionModel `json:"public_models"`
	PendingRequestCount int                               `json:"pending_request_count"`
	ConfirmationToken   string                            `json:"confirmation_token"`
}

type SupplierConnectionDeletionModel struct {
	ID                     string            `json:"id"`
	CallName               string            `json:"call_name"`
	PoolName               string            `json:"pool_name"`
	PoolNames              map[string]string `gorm:"serializer:json" json:"pool_names,omitempty"`
	RemainingRoutes        int               `json:"remaining_routes"`
	RemainingEnabledRoutes int               `json:"remaining_enabled_routes"`
}

type supplierDeletionResource struct {
	ID      string
	Version uint64
}

type supplierDeletionRoute struct {
	ID, PublicModelID string
	Version           uint64
	Detached          bool
}

type supplierDeletionPlan struct {
	preview SupplierConnectionDeletion
	routes  []supplierDeletionRoute
}

func (s CommerceCatalog) PreviewSupplierConnectionDeletion(ctx context.Context, actor, id string) (SupplierConnectionDeletion, error) {
	if !s.platform(actor) {
		return SupplierConnectionDeletion{}, ErrCatalogForbidden
	}
	if id == "" {
		return SupplierConnectionDeletion{}, ErrInvalidInput
	}
	var plan supplierDeletionPlan
	err := s.DB.WithContext(ctx).Transaction(func(db *gorm.DB) error {
		store := s.WithDB(db)
		if _, err := store.LockRevision(ctx); err != nil {
			return err
		}
		var err error
		plan, err = store.planSupplierConnectionDeletion(ctx, actor, id, false)
		return err
	})
	if err != nil {
		return SupplierConnectionDeletion{}, err
	}
	return plan.preview, nil
}

func (s CommerceCatalog) DeleteSupplierConnection(ctx context.Context, actor, id, confirmationToken string) (SupplierConnectionDeletion, error) {
	if !s.platform(actor) {
		return SupplierConnectionDeletion{}, ErrCatalogForbidden
	}
	if id == "" || len(confirmationToken) != sha256.Size*2 {
		return SupplierConnectionDeletion{}, ErrInvalidInput
	}
	var plan supplierDeletionPlan
	err := s.mutate(ctx, func(store CommerceCatalog) error {
		var err error
		plan, err = store.planSupplierConnectionDeletion(ctx, actor, id, true)
		if err != nil {
			return err
		}
		if !hmac.Equal([]byte(confirmationToken), []byte(plan.preview.ConfirmationToken)) {
			return ErrCatalogVersion
		}
		if plan.preview.PendingRequestCount > 0 {
			return ErrSupplierConnectionInUse
		}
		return store.deleteSupplierConnection(ctx, plan)
	})
	if err != nil {
		return SupplierConnectionDeletion{}, err
	}
	return plan.preview, nil
}

func (s CommerceCatalog) planSupplierConnectionDeletion(ctx context.Context, actor, id string, lockRoutes bool) (supplierDeletionPlan, error) {
	conn, err := s.LockSupplierConnection(ctx, actor, id)
	if err != nil {
		return supplierDeletionPlan{}, err
	}
	db := s.DB.WithContext(ctx)
	var key struct{ Ciphertext string }
	if err := db.Table("tokenhub_provider_credentials").Select("ciphertext").Where("id=?", id).Take(&key).Error; err != nil {
		return supplierDeletionPlan{}, err
	}
	preview := SupplierConnectionDeletion{ConnectionID: conn.ID, Name: conn.Name, CredentialVersion: conn.CredentialVersion,
		PublicModels: []SupplierConnectionDeletionModel{}}
	var directory []supplierDeletionResource
	if err := db.Table("tokenhub_supplier_connection_models").Select("id,version").Where("connection_id=?", id).
		Order("id").Find(&directory).Error; err != nil {
		return supplierDeletionPlan{}, err
	}
	preview.DirectoryModelCount = int64(len(directory))
	var models []supplierDeletionResource
	modelScope := db.Table("tokenhub_supplier_models").Where("definition->>'credential_id'=?", id)
	if err := modelScope.Select("id,version").Order("id").Find(&models).Error; err != nil {
		return supplierDeletionPlan{}, err
	}
	var routes []supplierDeletionRoute
	query := db.Table("tokenhub_upstreams u").
		Select("u.id,u.public_model_id,u.version,COALESCE(u.definition->>'route_detached','false')='true' AS detached").
		Where(`u.definition->>'credential_id'=? OR u.definition->>'supplier_model_id' IN (
			SELECT id FROM tokenhub_supplier_models WHERE definition->>'credential_id'=?
		)`, id, id).Order("u.id")
	if lockRoutes {
		query = query.Clauses(clause.Locking{Strength: "UPDATE", Table: clause.Table{Name: "u"}})
	}
	if err := query.Find(&routes).Error; err != nil {
		return supplierDeletionPlan{}, err
	}
	var routeIDs, publicModelIDs []string
	for _, route := range routes {
		routeIDs = append(routeIDs, route.ID)
		if !route.Detached {
			preview.RouteCount++
			publicModelIDs = append(publicModelIDs, route.PublicModelID)
		}
	}
	if len(publicModelIDs) > 0 {
		if err := db.Table("tokenhub_public_models m").
			Select(`m.id,m.call_name,p.name AS pool_name,p.names AS pool_names,COUNT(u.id) AS remaining_routes,
				COUNT(c.id) FILTER (WHERE u.definition->>'enabled'='true' AND u.definition->>'healthy'='true'
					AND u.definition->>'identity'=m.definition->>'identity') AS remaining_enabled_routes`).
			Joins("JOIN tokenhub_model_pools p ON p.id=m.pool_id").
			Joins(`LEFT JOIN tokenhub_upstreams u ON u.public_model_id=m.id AND u.id NOT IN ?
				AND COALESCE(u.definition->>'route_detached','false')='false'`, routeIDs).
			Joins(`LEFT JOIN tokenhub_provider_credentials c ON c.id=u.definition->>'credential_id' AND c.provider_id=u.provider_id
				AND c.enabled`).
			Where("m.id IN ?", publicModelIDs).Group("m.id,p.id").Order("m.call_name,p.name,m.id").Find(&preview.PublicModels).Error; err != nil {
			return supplierDeletionPlan{}, err
		}
	}
	preview.SupplierModelCount, preview.PublicModelCount = len(models), len(preview.PublicModels)
	// The plan covers the targeted state so unrelated catalog writes do not
	// invalidate a confirmation. Live requests are rechecked at execution.
	snapshot, err := json.Marshal(struct {
		Preview                              SupplierConnectionDeletion
		ConnectionVersion, DirectoryRevision uint64
		KeyDigest                            [sha256.Size]byte
		Directory, Models                    []supplierDeletionResource
		Routes                               []supplierDeletionRoute
	}{preview, conn.Version, conn.Revision, sha256.Sum256([]byte(key.Ciphertext)), directory, models, routes})
	if err != nil {
		return supplierDeletionPlan{}, err
	}
	mac := hmac.New(sha256.New, []byte(s.EncryptionKey))
	mac.Write([]byte("supplier-connection-deletion\x00"))
	mac.Write(snapshot)
	preview.ConfirmationToken = hex.EncodeToString(mac.Sum(nil))
	preview.PendingRequestCount, err = s.supplierDeletionPendingRequestCount(ctx, id, routeIDs)
	return supplierDeletionPlan{preview: preview, routes: routes}, err
}

func (s CommerceCatalog) supplierDeletionPendingRequestCount(ctx context.Context, id string, routes []string) (int, error) {
	var active []string
	if len(routes) > 0 {
		if err := s.DB.WithContext(ctx).Model(&routeLease{}).Where("upstream_id IN ? AND finished_at IS NULL AND expires_at>clock_timestamp()", routes).
			Distinct().Pluck("request_id", &active).Error; err != nil {
			return 0, err
		}
	}
	if s.SupplierDeletionPendingRequests == nil {
		return len(active), nil
	}
	video, err := s.SupplierDeletionPendingRequests(ctx, s.DB, id)
	if err != nil {
		return 0, err
	}
	requests := make(map[string]struct{}, len(active)+len(video))
	for _, request := range append(active, video...) {
		requests[request] = struct{}{}
	}
	return len(requests), nil
}

func (s CommerceCatalog) deleteSupplierConnection(ctx context.Context, plan supplierDeletionPlan) error {
	db := s.DB.WithContext(ctx)
	if len(plan.routes) > 0 {
		routeIDs := make([]string, 0, len(plan.routes))
		for _, route := range plan.routes {
			routeIDs = append(routeIDs, route.ID)
		}
		if err := db.Exec(`DELETE FROM tokenhub_upstreams u WHERE u.id IN ?
			AND NOT EXISTS (SELECT 1 FROM tokenhub_route_health h WHERE h.upstream_id=u.id)
			AND NOT EXISTS (SELECT 1 FROM tokenhub_route_leases l WHERE l.upstream_id=u.id)`, routeIDs).Error; err != nil {
			return err
		}
		// Retain the upstream identity for route observations and existing
		// leases. Remove the binding and clear every way it can dispatch.
		if err := db.Exec(`UPDATE tokenhub_upstreams SET version=version+1,
			definition=jsonb_build_object('id',id,'public_model_id',public_model_id,'provider_id',provider_id,
				'enabled',false,'healthy',false,'route_detached',true,'version',version+1)
			WHERE id IN ?`, routeIDs).Error; err != nil {
			return err
		}
	}
	if len(plan.preview.PublicModels) > 0 {
		modelIDs := make([]string, 0, len(plan.preview.PublicModels))
		for _, model := range plan.preview.PublicModels {
			modelIDs = append(modelIDs, model.ID)
		}
		if err := db.Exec(`INSERT INTO tokenhub_route_policies(model_id,strategy,version)
			SELECT id,'priority',1 FROM tokenhub_public_models WHERE id IN ?
			ON CONFLICT (model_id) DO UPDATE SET version=tokenhub_route_policies.version+1`, modelIDs).Error; err != nil {
			return err
		}
	}
	id := plan.preview.ConnectionID
	for _, statement := range []string{
		"DELETE FROM tokenhub_supplier_connection_models WHERE connection_id=?",
		"DELETE FROM tokenhub_supplier_models WHERE definition->>'credential_id'=?",
		"DELETE FROM tokenhub_supplier_connections WHERE credential_id=?",
		"DELETE FROM tokenhub_provider_credentials WHERE id=?",
	} {
		if err := db.Exec(statement, id).Error; err != nil {
			return err
		}
	}
	return nil
}
