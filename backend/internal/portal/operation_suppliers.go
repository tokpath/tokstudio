package portal

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/cooperation"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func (o *operationCall) catalog() catalog.CommerceCatalog {
	c := o.a.Catalog.WithDB(o.tx)
	c.Operators = cooperation.CatalogDirectory{Organization: o.a.Organization, Tx: o.tx}
	return c
}

// DNS checks precede the catalog write lock. The outbound transport always
// checks destinations again before attaching any supplier credential.
func (o *operationCall) validateSupplierURL() error {
	p := o.p
	switch o.spec.Method {
	case "supplier.create", "supplier.update":
	case "supplierModel.batchSave":
		if !p.has("new_connection") {
			return nil
		}
		if e := o.require("supplier.create"); e != nil {
			return e
		}
		p = opParams(p["new_connection"].(map[string]any))
	default:
		return nil
	}
	if !p.has("base_url") {
		return nil
	}
	adapter := p.str("adapter")
	if adapter == "" && o.spec.Method == "supplier.update" {
		conn, err := o.catalog().SupplierConnection(o.ctx, o.op.ID, p.str("connection_id"))
		if err != nil {
			return err
		}
		adapter = conn.Adapter
	}
	base, _, e := catalog.NormalizeSupplierConnectionURL(p.str("base_url"), adapter)
	if e != nil {
		return opInvalid("base_url")
	}
	ctx, cancel := context.WithTimeout(o.ctx, 5*time.Second)
	defer cancel()
	if e = o.a.guardEndpoint(ctx, base); e != nil {
		return supplierPublicError(errSupplierDestination)
	}
	return nil
}

func (o *operationCall) suppliers() (result gin.H, err error) {
	defer func() {
		if e := supplierPublicError(err); e != nil {
			err = e
		}
	}()
	p, ctx, op, cat := o.p, o.ctx, o.op.ID, o.catalog()
	id := p.str("connection_id")
	switch o.spec.Method {
	case "supplier.list", "supplier.get":
		return o.connectionList()
	case "supplier.create", "supplier.update":
		return o.saveConnection()
	case "supplier.discover", "supplier.verify":
		return o.supplierProbe()
	case "supplier.previewDelete":
		preview, e := cat.PreviewSupplierConnectionDeletion(ctx, op, id)
		if e != nil {
			return nil, e
		}
		return opObject(preview), nil
	case "supplier.delete":
		deleted, e := cat.DeleteSupplierConnection(ctx, op, id, p.str("confirmation_token"))
		if errors.Is(e, catalog.ErrCatalogVersion) {
			return nil, &partnerError{Status: 409, Code: "supplier_connection_delete_preview_changed", Message: "密钥或关联配置已变化。请重新查看影响并确认删除。"}
		}
		if errors.Is(e, catalog.ErrSupplierConnectionInUse) {
			return nil, &partnerError{Status: 409, Code: "supplier_connection_delete_in_use", Message: "仍有请求或视频结果依赖此密钥。请等待请求和结果处理完毕，再重新查看删除影响。"}
		}
		return gin.H{"connection_id": id, "supplier_model_count": deleted.SupplierModelCount, "route_count": deleted.RouteCount}, e
	case "supplierModel.list", "supplierModel.get":
		return o.supplierModels()
	case "supplierModel.batchSave":
		return o.batchSupplierModels()
	case "supplierModel.save":
		return o.saveSupplierModel()
	}
	return nil, organization.ErrForbidden
}

func matchesOpSearch(query string, fields ...string) bool {
	query = strings.ToLower(strings.TrimSpace(query))
	return query == "" || slices.ContainsFunc(fields, func(s string) bool { return strings.Contains(strings.ToLower(s), query) })
}

func (o *operationCall) connectionList() (gin.H, error) {
	ctx, op, p, cat := o.ctx, o.op.ID, o.p, o.catalog()
	list, e := cat.SupplierConnections(ctx, op)
	if e != nil {
		return nil, e
	}
	keys, models, e := cat.AdminSupplierListing(ctx, op)
	if e != nil {
		return nil, e
	}
	safe := map[string]catalog.SupplierCredentialListing{}
	counts := map[string]int{}
	for _, k := range keys {
		safe[k.ID] = k
	}
	for _, m := range models {
		counts[m.CredentialID]++
	}
	items := []gin.H{}
	for _, conn := range list {
		if p.has("connection_id") && p.str("connection_id") != conn.ID || p.has("enabled") && p.flag("enabled") != conn.Enabled || p.has("adapter") && p.str("adapter") != conn.Adapter || !matchesOpSearch(p.str("query"), conn.ID, conn.Name, conn.BaseURL) {
			continue
		}
		item := opObject(conn)
		item["key_preview"] = safe[conn.ID].KeyPreview
		item["base_url"] = safe[conn.ID].DisplayBaseURL
		if conn.Legacy {
			item["base_url"] = catalog.SupplierDisplayURL(conn.BaseURL)
		}
		item["configured_count"] = counts[conn.ID]
		item["credential_only"] = conn.BaseURL == ""
		if p.has("connection_id") {
			candidates, e := cat.SupplierConnectionModels(ctx, op, conn.ID)
			if e != nil {
				return nil, e
			}
			proofs := []gin.H{}
			for _, r := range candidates {
				if len(r.Verifications) > 0 {
					proofs = append(proofs, gin.H{"candidate_id": r.ID, "verifications": r.Verifications})
				}
			}
			var routes int64
			if e = o.tx.Table("tokenhub_upstreams").Where("definition->>'credential_id'=? AND COALESCE(definition->>'route_detached','false')='false'", conn.ID).Count(&routes).Error; e != nil {
				return nil, e
			}
			return gin.H{"connection": item, "candidate_count": len(candidates), "configured_count": counts[conn.ID], "route_count": routes, "probes": proofs}, nil
		}
		items = append(items, item)
	}
	if p.has("connection_id") {
		return nil, organization.ErrNotFound
	}
	return opSlice(o, items, func(h gin.H) string { return h["id"].(string) })
}

func (o *operationCall) saveConnection() (gin.H, error) {
	p, ctx, op, cat := o.p, o.ctx, o.op.ID, o.catalog()
	var in catalog.SupplierConnectionInput
	if e := p.decode(&in); e != nil {
		return nil, e
	}
	in.ID = p.str("connection_id")
	var current catalog.SupplierConnection
	if in.ID != "" {
		row, e := cat.SupplierConnection(ctx, op, in.ID)
		if e != nil {
			return nil, e
		}
		current = row
		if e = checkOpVersion(p, int64(row.Version)); e != nil {
			return nil, e
		}
		if uint64(p.num("expected_credential_version")) != row.CredentialVersion {
			return nil, opConflict(p.num("expected_credential_version"), int64(row.CredentialVersion))
		}
		if !p.has("name") {
			in.Name = row.Name
		}
		if !p.has("base_url") {
			in.BaseURL = row.BaseURL
		}
		if !p.has("adapter") {
			in.Adapter = row.Adapter
		}
		// Credentials saved without an origin may be completed by staff, or by
		// supplying the secret explicitly. Never send an unknown secret to a new URL.
		if row.BaseURL == "" && in.BaseURL != "" && strings.TrimSpace(in.APIKey) == "" {
			return nil, catalog.ErrSupplierConnectionEndpoint
		}
	}
	var v catalog.SupplierConnection
	if in.BaseURL == "" {
		if in.Adapter != "" || strings.TrimSpace(in.Name) == "" || supplierContainsSecret(in.Name, in.APIKey) {
			return nil, opInvalid("name")
		}
		enabled := current.Enabled || in.ID == ""
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		if in.ID != "" && enabled == current.Enabled && current.Name == strings.TrimSpace(in.Name) && strings.TrimSpace(in.APIKey) == "" {
			return gin.H{"status": "unchanged", "connection_id": current.ID, "version": current.Version, "credential_version": current.CredentialVersion, "enabled": enabled, "base_url": "", "adapter": ""}, nil
		}
		if in.ID == "" {
			in.ID = uuid.NewString()
			current.ProviderID = uuid.NewString()
		}
		_, e := cat.SaveCredential(ctx, op, in.ID, current.ProviderID, in.Name, in.APIKey, enabled, current.CredentialVersion)
		if e != nil {
			return nil, e
		}
		v, e = cat.SupplierConnection(ctx, op, in.ID)
		if e != nil {
			return nil, e
		}
	} else {
		var e error
		v, e = cat.SaveSupplierConnection(ctx, op, in)
		if e != nil {
			return nil, e
		}
	}
	h := gin.H{"version": v.Version, "credential_version": v.CredentialVersion, "base_url": catalog.SupplierDisplayURL(v.BaseURL), "adapter": v.Adapter, "enabled": v.Enabled}
	if current.ID != "" && current.Version == v.Version && current.CredentialVersion == v.CredentialVersion {
		h["status"] = "unchanged"
	}
	if !o.preview() || current.ID != "" {
		o.target = v.ID
		h["connection_id"] = v.ID
	}
	return h, nil
}

func (o *operationCall) supplierProbe() (gin.H, error) {
	p, ctx, op, a := o.p, o.ctx, o.op.ID, o.a
	cat := o.catalog()
	conn, e := cat.SupplierConnection(ctx, op, p.str("connection_id"))
	if e != nil {
		return nil, e
	}
	if e = checkOpVersion(p, int64(conn.Version)); e != nil {
		return nil, e
	}
	if p.num("expected_credential_version") != int64(conn.CredentialVersion) {
		return nil, opConflict(p.num("expected_credential_version"), int64(conn.CredentialVersion))
	}
	if !conn.Enabled || conn.BaseURL == "" {
		return nil, errSupplierDestination
	}
	if o.spec.Method == "supplier.discover" {
		o.remote = func() (gin.H, error) {
			models, outcome, e := a.readSupplierDirectory(ctx, a.Catalog, op, conn)
			if e != nil {
				return nil, e
			}
			if e = a.Catalog.StoreSupplierConnectionDirectory(ctx, op, conn, models, outcome.status); e != nil {
				return nil, e
			}
			after, e := a.Catalog.SupplierConnection(ctx, op, conn.ID)
			result := gin.H{"status": outcome.status, "discovery_status": outcome.status, "count": len(models), "revision": after.Revision}
			addProbeDiagnostics(result, outcome.httpStatus, outcome.code)
			return result, e
		}
		return gin.H{"connection_id": conn.ID}, nil
	}
	if int64(conn.Revision) != p.num("expected_revision") {
		return nil, opConflict(p.num("expected_revision"), int64(conn.Revision))
	}
	models, e := cat.SupplierConnectionModels(ctx, op, conn.ID)
	if e != nil {
		return nil, e
	}
	pos := slices.IndexFunc(models, func(m catalog.SupplierConnectionModel) bool { return m.ID == p.str("candidate_id") })
	if pos < 0 {
		return nil, organization.ErrNotFound
	}
	model := models[pos]
	operation := supplierOperation(p.str("operation"))
	if operation == "" || !supplierProbeSupported(model.Adapter, operation) || catalog.SupplierRuntimeModel(model.Adapter, model.Model) == "" {
		return nil, errSupplierProbeUnsupported
	}
	if supplierMediaOperation(operation) && !p.flag("allow_media") {
		return nil, errSupplierMediaConfirmation
	}
	if !modelruntime.SameProviderOrigin(conn.BaseURL, model.BaseURL) {
		return nil, errSupplierDestination
	}
	o.remote = func() (gin.H, error) {
		run, cancel := context.WithTimeout(context.WithoutCancel(ctx), supplierProbeWindow)
		defer cancel()
		proof, e := a.performSupplierProbe(run, op, conn, model, operation)
		if e != nil {
			return nil, e
		}
		_, e = a.Catalog.RecordSupplierConnectionVerification(run, op, conn, model, proof)
		if e != nil {
			return nil, e
		}
		result := gin.H{"status": proof.Status, "verification": proof}
		addProbeDiagnostics(result, proof.HTTPStatus, proof.Code)
		return result, nil
	}
	return gin.H{"candidate_id": model.ID, "connection_id": conn.ID}, nil
}

// Only publish the normalized outcome, never a provider body, URL or error string.
func addProbeDiagnostics(result gin.H, status int, code string) {
	if status != 0 {
		result["http_status"] = status
	}
	if code != "" && code != "submission_accepted" {
		result["error_code"] = code
	}
}
