package portal

import (
	"errors"
	"fmt"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func (o *operationCall) supplierModels() (gin.H, error) {
	ctx, op, p, cat := o.ctx, o.op.ID, o.p, o.catalog()
	id := p.str("connection_id")
	if p.str("view") == "candidates" {
		if id == "" || p.has("enabled") {
			return nil, opInvalid("connection_id")
		}
		conn, rows, e := cat.SupplierConnectionInventory(ctx, op, id)
		if e != nil {
			return nil, e
		}
		out := []gin.H{}
		for _, v := range rows {
			if p.has("adapter") && v.Adapter != p.str("adapter") || !matchesOpSearch(p.str("query"), v.Model, v.SourceModel) {
				continue
			}
			item := opObject(v)
			item["candidate_id"] = v.ID
			delete(item, "id")
			item["base_url"] = catalog.SupplierDisplayURL(v.BaseURL)
			out = append(out, item)
		}
		page, e := opSlice(o, out, func(h gin.H) string { return h["candidate_id"].(string) })
		if e == nil {
			page["revision"] = conn.Revision
			page["connection_id"] = id
			page["discovery_status"] = conn.DiscoveryStatus
		}
		return page, e
	}
	_, rows, e := cat.AdminSupplierListing(ctx, op)
	if e != nil {
		return nil, e
	}
	out := []gin.H{}
	for _, v := range rows {
		if id != "" && id != v.CredentialID || p.has("supplier_model_id") && v.ID != p.str("supplier_model_id") || p.has("adapter") && v.Provider != p.str("adapter") || p.has("enabled") && v.Enabled != p.flag("enabled") || !matchesOpSearch(p.str("query"), v.Model, v.SourceModel, v.ID) {
			continue
		}
		item := opObject(v)
		item["connection_id"] = v.CredentialID
		item["adapter"] = v.Provider
		if p.has("supplier_model_id") {
			var bindings []struct {
				ID      string `json:"id"`
				ModelID string `json:"model_id"`
				PoolID  string `json:"pool_id"`
				Enabled bool   `json:"enabled"`
			}
			e := o.tx.Table("tokenhub_upstreams u").Select("u.id,m.id AS model_id,m.pool_id, (u.definition->>'enabled')::bool AS enabled").Joins("JOIN tokenhub_public_models m ON m.id=u.public_model_id").Where("u.definition->>'supplier_model_id'=? AND COALESCE(u.definition->>'route_detached','false')='false'", v.ID).Order("u.id").Find(&bindings).Error
			return gin.H{"supplier_model": item, "routes": bindings}, e
		}
		out = append(out, item)
	}
	if p.has("supplier_model_id") {
		return nil, organization.ErrNotFound
	}
	return opSlice(o, out, func(h gin.H) string { return h["id"].(string) })
}

func (o *operationCall) prepareSupplier(row opParams) (catalog.SupplierModel, error) {
	var input supplierModelBatchRow
	if e := row.decode(&input); e != nil {
		return catalog.SupplierModel{}, e
	}
	pricing := *o.a.ModelPricing
	pricing.DB = o.tx
	model, e := prepareSupplierBatchModel(o.ctx, &pricing, input)
	if e != nil {
		return model, e
	}
	for _, cap := range model.Capabilities {
		if cap.Streaming && !catalog.SupplierAdapterSupportsStreaming(model.Provider, cap.Operation) {
			return model, opInvalid("streaming_operations")
		}
	}
	return model, nil
}

func (o *operationCall) batchSupplierModels() (gin.H, error) {
	p, ctx, cat, op := o.p, o.ctx, o.catalog(), o.op.ID
	if p.has("connection_id") == p.has("new_connection") {
		return nil, opInvalid("connection_id")
	}
	in := catalog.SupplierModelBatchOptions{ConnectionID: p.str("connection_id")}
	if p.has("new_connection") {
		if e := o.require("supplier.create"); e != nil {
			return nil, e
		}
		if p.has("expected_version") {
			return nil, opInvalid("expected_version")
		}
		row := opParams(p["new_connection"].(map[string]any))
		in.Name, in.BaseURL, in.Adapter, in.APIKey = row.str("name"), row.str("base_url"), row.str("adapter"), row.str("api_key")
	} else {
		if !p.has("expected_version") {
			return nil, opInvalid("expected_version")
		}
		ver := uint64(p.num("expected_version"))
		in.ExpectedVersion = &ver
	}
	seen := map[[2]string]bool{}
	for i, row := range p.items("models") {
		v, e := o.prepareSupplier(row)
		key := [2]string{v.Provider, v.Model}
		if e != nil || seen[key] {
			if e != nil && !errors.Is(e, catalog.ErrInvalidInput) {
				var invalid *partnerError
				if !errors.As(e, &invalid) {
					return nil, e
				}
			}
			return nil, &partnerError{Status: 400, Code: "invalid_params", Message: "请求参数格式错误或超出限制", Details: gin.H{"field": fmt.Sprintf("models[%d]", i), "items": opFailedItems(p.items("models"), "", i, "invalid")}}
		}
		seen[key] = true
		in.Models = append(in.Models, v)
	}
	out, e := cat.SaveSupplierModelBatch(ctx, op, in)
	if e != nil {
		return nil, e
	}
	items := []gin.H{}
	changed := false
	for i, v := range out.Items {
		h := opObject(v)
		h["index"] = i
		if v.Status == "created" {
			changed = true
		}
		if o.preview() && v.Status == "created" {
			delete(h, "id")
			h["status"] = "preview"
		}
		items = append(items, h)
	}
	h := gin.H{"items": items, "count": len(items)}
	if !changed && in.ConnectionID != "" {
		h["status"] = "unchanged"
	}
	if in.ConnectionID != "" || !o.preview() {
		h["connection_id"] = out.ConnectionID
		o.target = out.ConnectionID
	}
	return h, nil
}

func (o *operationCall) saveSupplierModel() (gin.H, error) {
	p, ctx, op, cat := o.p, o.ctx, o.op.ID, o.catalog()
	conn, e := cat.SupplierConnection(ctx, op, p.str("connection_id"))
	if e != nil {
		return nil, e
	}
	v, e := o.prepareSupplier(p)
	if e != nil {
		return nil, e
	}
	secret, e := cat.SupplierConnectionSecret(ctx, op, conn)
	if e != nil {
		return nil, e
	}
	if supplierContainsSecret(v.SourceModel, secret) || supplierContainsSecret(v.Model, secret) {
		return nil, opInvalid("model")
	}
	if p.str("view") == "candidates" {
		if p.has("supplier_model_id") || p.has("native_protocols") || p.has("enabled") || p.has("reference_model") || v.Provider != conn.Adapter {
			return nil, opInvalid("view")
		}
		if e = checkOpVersion(p, int64(conn.Revision)); e != nil {
			return nil, e
		}
		rows := []catalog.SupplierConnectionModel{{Model: v.Model, SourceModel: v.SourceModel, Source: "manual", Adapter: v.Provider, Capabilities: v.Capabilities, CapabilitySource: "manual"}}
		if e = cat.AddSupplierConnectionModels(ctx, op, conn.ID, rows); e != nil {
			return nil, e
		}
		after, items, e := cat.SupplierConnectionInventory(ctx, op, conn.ID)
		if e != nil {
			return nil, e
		}
		for _, item := range items {
			if item.Adapter == v.Provider && item.Model == v.Model {
				h := gin.H{"connection_id": conn.ID, "revision": after.Revision}
				if !o.preview() {
					h["candidate_id"] = item.ID
				}
				return h, nil
			}
		}
		return nil, organization.ErrNotFound
	}
	ver := uint64(p.num("expected_version"))
	v.Enabled = true
	v.CredentialID = conn.ID
	if ver > 0 {
		old, e := cat.SupplierModel(ctx, p.str("supplier_model_id"))
		if e != nil {
			return nil, e
		}
		if e = checkOpVersion(p, int64(old.Version)); e != nil {
			return nil, e
		}
		v.ID = old.ID
		v.Enabled = old.Enabled
		if !p.has("native_protocols") && v.Provider == old.Provider && v.CredentialID == old.CredentialID && v.Model == old.Model {
			v.NativeProtocols = old.NativeProtocols
		}
	} else {
		if p.has("supplier_model_id") {
			return nil, opInvalid("supplier_model_id")
		}
		v.ID = uuid.NewString()
	}
	if p.has("enabled") {
		v.Enabled = p.flag("enabled")
	}
	v.BaseURL, e = conn.ModelBaseURL(v.Provider)
	if e != nil {
		return nil, e
	}
	var n int64
	if e = o.tx.Table("tokenhub_supplier_models").Where("id<>? AND definition->>'credential_id'=? AND definition->>'model'=? AND definition->>'provider'=?", v.ID, conn.ID, v.Model, v.Provider).Count(&n).Error; e != nil {
		return nil, e
	}
	if n != 0 {
		return nil, organization.ErrConflict
	}
	if e = cat.SaveSupplierModel(ctx, op, v, ver); e != nil {
		return nil, e
	}
	h := gin.H{"version": ver + 1, "connection_id": conn.ID}
	if ver > 0 || !o.preview() {
		h["supplier_model_id"] = v.ID
		o.target = v.ID
	}
	return h, nil
}
