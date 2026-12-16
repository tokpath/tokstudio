package portal

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/branding"
	"github.com/tokpath/tokstudio/backend/internal/organization"
)

func (o *operationCall) appearance() (gin.H, error) {
	ctx, p, tx, actor, op, a := o.ctx, o.p, o.tx, o.actor, o.op, o.a
	scope, target, channel := "brand", op.BrandID, ""
	if op.Kind == organization.Channel {
		scope, target, channel = "channel", op.ID, op.ID
	}
	s := a.Branding
	switch o.spec.Method {
	case "appearance.get", "appearance.save":
		cfg, e := s.ThemeConfiguration(ctx, tx, actor, scope, target)
		if e != nil {
			return nil, e
		}
		if o.spec.Method == "appearance.get" {
			current, e := s.ResolveTheme(ctx, tx, op.BrandID, channel)
			if e != nil {
				return nil, e
			}
			inherited := gin.H{}
			parent := gin.H{}
			if channel != "" {
				// Resolve the brand defaults without disclosing another operator's private settings.
				base, e := s.ResolveTheme(ctx, tx, op.BrandID, "")
				if e != nil {
					return nil, e
				}
				parent = opObject(base.Theme)
			}
			for field := range opObject(current.Theme) {
				if _, ok := opObject(cfg.Values)[field]; ok {
					continue
				}
				inherited[field] = "default"
				if _, ok := parent[field]; ok {
					inherited[field] = "brand"
				}
			}
			return gin.H{"version": cfg.Version, "scope": scope, "values": cfg.Values, "effective": current.Theme, "inherited_from": inherited}, nil
		}
		if e = checkOpVersion(p, cfg.Version); e != nil {
			return nil, e
		}
		values := opObject(cfg.Values)
		supplied := p["values"].(map[string]any)
		if len(supplied) == 0 && !p.has("inherit") {
			return nil, opInvalid("values")
		}
		for k, v := range supplied {
			values[k] = v
		}
		for _, k := range p.strings("inherit") {
			if _, ok := supplied[k]; ok {
				return nil, opInvalid("inherit")
			}
			delete(values, k)
		}
		in := branding.SetThemeInput{ActorStaffID: actor, TargetID: target, ExpectedVersion: cfg.Version}
		if e = opParams(values).decode(&in.Values); e != nil {
			return nil, e
		}
		var out branding.ThemeConfig
		if channel != "" {
			out, e = s.SetChannelTheme(ctx, tx, in)
		} else {
			out, e = s.SetBrandTheme(ctx, tx, in)
		}
		return gin.H{"version": out.Version}, e
	case "appearance.uploadLogo":
		if len(o.input) > branding.MaxLogoBytes {
			return nil, opInvalid("file")
		}
		o.remote = func() (gin.H, error) {
			asset, e := s.UploadLogo(ctx, branding.UploadLogoInput{ActorStaffID: actor, ScopeType: scope, ScopeID: target, Filename: o.filename, ContentType: o.media, Data: o.input})
			return gin.H{"asset_id": asset.ID, "url": asset.URL, "sha256": asset.SHA256}, e
		}
		return gin.H{}, nil
	case "appearance.downloadLogo":
		id := p.str("asset_id")
		var count int64
		if e := tx.Table("branding_logo_assets").Where("id=? AND scope_type=? AND scope_id=? AND brand_id=? AND status='ready'", id, scope, target, op.BrandID).Count(&count).Error; e != nil {
			return nil, e
		}
		if count != 1 {
			return nil, organization.ErrNotFound
		}
		asset, data, e := s.ReadLogo(ctx, actor, id)
		if e != nil {
			return nil, e
		}
		return o.file(asset.Filename, asset.ContentType, data)
	case "contract.upload":
		if o.media != "" && o.media != "application/octet-stream" && http.DetectContentType(o.input) != o.media {
			return nil, opInvalid("file")
		}
		o.remote = func() (gin.H, error) {
			row, e := a.saveContract(ctx, op, actor, o.businessID, o.filename, o.input)
			sum := sha256.Sum256(o.input)
			return gin.H{"contract_id": row.ID, "sha256": hex.EncodeToString(sum[:]), "size_bytes": row.SizeBytes}, e
		}
		return gin.H{}, nil
	case "contract.list":
		q := cooperationContractScope(tx, op.ID)
		if p.has("contract_id") {
			q = q.Where("id=?", p.str("contract_id"))
		}
		var rows []cooperationContract
		if e := o.before(q, "created_at", "id").Find(&rows).Error; e != nil {
			return nil, e
		}
		ids := make([]string, 0, len(rows))
		parties := map[string][]string{}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
		if len(ids) > 0 {
			var agreements []struct{ ContractAttachmentID, BuyerID string }
			if e := tx.Table("organization_supply_agreements").Select("contract_attachment_id,buyer_id").Where("contract_attachment_id IN ? AND (supplier_id=? OR buyer_id=?)", ids, op.ID, op.ID).Order("buyer_id").Find(&agreements).Error; e != nil {
				return nil, e
			}
			for _, r := range agreements {
				parties[r.ContractAttachmentID] = append(parties[r.ContractAttachmentID], r.BuyerID)
			}
		}
		return pageViews(o, rows, func(v cooperationContract) gin.H {
			out := opObject(v)
			out["supplier_id"] = v.OperatorID
			out["buyer_ids"] = append([]string{}, parties[v.ID]...)
			if v.OperatorID != op.ID {
				delete(out, "created_by")
			}
			return out
		})
	case "contract.download":
		row, data, e := a.loadContract(ctx, op.ID, p.str("contract_id"))
		if e != nil {
			return nil, e
		}
		return o.file(row.Filename, row.ContentType, data)
	case "domain.list":
		q := tx.Table("branding_domains")
		if op.Kind == organization.Platform {
			if !o.has("domains.manage") {
				return nil, organization.ErrForbidden
			}
			q = q.Where("brand_id IN (SELECT brand_id FROM organization_operators WHERE kind='oem' AND parent_operator_id=?)", op.ID)
		} else {
			if !o.has("branding.manage") {
				return nil, organization.ErrForbidden
			}
			q = q.Where("brand_id=?", op.BrandID)
		}
		if p.has("domain_id") {
			q = q.Where("id=?", p.str("domain_id"))
		}
		return opRows(o, o.filter(q, "brand_id", "status"), func(d branding.Domain) gin.H {
			item := opObject(d)
			delete(item, "verification_token")
			delete(item, "provider_reference")
			delete(item, "provider_instructions")
			if o.may("domain.register") || o.may("domain.verify") {
				item["dns_records"] = a.domainInstructions(d)
			}
			item["can_verify"] = o.may("domain.verify")
			item["can_enable"] = o.may("domain.enable") && d.Status != "active" && d.CheckedAt != nil && time.Since(*d.CheckedAt) < 10*time.Minute && d.VerifiedAt != nil && d.TLSReady && d.RouteReady && d.ProviderReference != ""
			item["can_disable"] = o.may("domain.disable") && d.Status == "active"
			return item
		})
	case "domain.register":
		host, e := branding.NormalizeDomain(p.str("hostname"))
		if e != nil || a.internalHostname(host) || a.officialHostname(host) {
			return nil, opInvalid("hostname")
		}
		challenge, e := s.RequestDomain(ctx, tx, actor, op.BrandID, host)
		if e != nil {
			return nil, e
		}
		d := challenge.Domain
		if o.preview() {
			return gin.H{"hostname": d.Hostname}, nil
		}
		o.target = d.ID
		// The DNS proof remains available to authorized callers via domain.list.
		o.secret = gin.H{"dns_records": a.domainInstructions(d)}
		return gin.H{"domain_id": d.ID, "hostname": d.Hostname, "version": d.Version}, nil
	case "domain.verify", "domain.enable", "domain.disable":
		d, e := s.GetDomain(ctx, tx, actor, p.str("domain_id"))
		if e != nil {
			return nil, e
		}
		b, e := a.Organization.GetBrand(ctx, tx, d.BrandID)
		if e != nil {
			return nil, e
		}
		owner, e := a.Organization.GetOperator(ctx, tx, b.OwnerOperatorID)
		if e != nil {
			return nil, e
		}
		if owner.Kind != organization.OEM {
			return nil, organization.ErrForbidden
		}
		if op.Kind == organization.Platform {
			if !o.has("domains.manage") || owner.ParentOperatorID == nil || *owner.ParentOperatorID != op.ID {
				return nil, organization.ErrForbidden
			}
		} else if !o.has("branding.manage") || owner.ID != op.ID {
			return nil, organization.ErrForbidden
		}
		if p.has("brand_id") && d.BrandID != p.str("brand_id") {
			return nil, organization.ErrForbidden
		}
		if e = checkOpVersion(p, d.Version); e != nil {
			return nil, e
		}
		if o.spec.Method == "domain.verify" {
			o.remote = func() (gin.H, error) {
				after, e := s.VerifyDomainRevision(ctx, actor, d.ID, d.Version, a.DomainVerifier)
				return gin.H{"domain_status": after.Status, "version": after.Version, "tls_ready": after.TLSReady, "route_ready": after.RouteReady}, e
			}
			return gin.H{"domain_id": d.ID}, nil
		}
		enable := o.spec.Method == "domain.enable"
		if enable == (d.Status == "active") {
			return gin.H{"domain_id": d.ID, "domain_status": d.Status, "version": d.Version, "status": "unchanged"}, nil
		}
		after, e := s.SetDomainEnabled(ctx, tx, actor, d.ID, enable, d.Version)
		return gin.H{"domain_id": d.ID, "domain_status": after.Status, "version": after.Version}, e
	}
	return nil, organization.ErrForbidden
}
