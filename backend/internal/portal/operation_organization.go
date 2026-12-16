package portal

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	pc "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
)

type opChild struct {
	organization.Operator
	BrandName    string
	SupplyStatus string
	HasOwner     bool
	Pending      bool
}

func (o *operationCall) organization() (gin.H, error) {
	ctx, tx, p, actor, op, s := o.ctx, o.tx, o.p, o.actor, o.op, o.a.Organization
	switch o.spec.Method {
	case "operator.list", "operator.get":
		q := tx.Table("organization_operators c").Select(`c.*,b.name AS brand_name,a.status AS supply_status,
  EXISTS(SELECT 1 FROM organization_staff_memberships m WHERE m.operator_id=c.id AND m.role='owner') AS has_owner,
  EXISTS(SELECT 1 FROM organization_staff_invitations i WHERE i.operator_id=c.id AND i.role='owner' AND i.accepted_at IS NULL AND i.expires_at>now()) AS pending`).
			Joins("JOIN organization_supply_agreements a ON a.buyer_id=c.id AND a.supplier_id=c.parent_operator_id").
			Joins("JOIN organization_brands b ON b.id=c.brand_id").Where("c.parent_operator_id=?", op.ID)
		view := func(v opChild) gin.H {
			h := opObject(v.Operator)
			h["brand_name"], h["supply_status"] = v.BrandName, v.SupplyStatus
			h["owner_status"] = "missing"
			if v.HasOwner {
				h["owner_status"] = "active"
			} else if v.Pending {
				h["owner_status"] = "invited"
			}
			active := v.Lifecycle == "active" && v.SupplyStatus == "active"
			h["can_supply"] = active && o.may("supply.register")
			h["can_authorize"] = active && o.may("pool.setAuthorization")
			h["can_invite_owner"] = !v.HasOwner && v.Lifecycle != "exiting" && v.Lifecycle != "terminated" && o.may("operator.inviteOwner")
			return h
		}
		if p.has("buyer_id") {
			var row opChild
			if e := q.Take(&row, "c.id=?", p.str("buyer_id")).Error; e != nil {
				return nil, e
			}
			return gin.H{"operator": view(row)}, nil
		}
		if p.has("kind") {
			q = q.Where("c.kind=?", p.str("kind"))
		}
		if p.has("supply_status") {
			q = q.Where("a.status=?", p.str("supply_status"))
		}
		var rows []opChild
		if e := o.before(q, "c.created_at", "c.id").Find(&rows).Error; e != nil {
			return nil, e
		}
		return pageViews(o, rows, view)
	case "operator.create":
		if p.str("kind") == "channel" && p.has("brand_name") {
			return nil, opInvalid("brand_name")
		}
		v, e := s.CreateOperator(ctx, tx, organization.CreateOperatorInput{ActorStaffID: actor, ParentOperatorID: op.ID, Kind: organization.OperatorKind(p.str("kind")), Name: p.str("name"), LegalName: p.str("legal_name"), BrandName: p.str("brand_name"), SupplyTerms: p.str("supply_terms"), ContractAttachmentID: p.str("contract_attachment_id")})
		if e != nil {
			return nil, e
		}
		h := gin.H{"kind": v.Operator.Kind, "supply_status": v.Supply.Status, "name": v.Operator.Name, "brand_name": v.Brand.Name}
		if !o.preview() {
			o.target = v.Operator.ID
			h["buyer_id"], h["brand_id"] = v.Operator.ID, v.Brand.ID
		}
		return h, nil
	case "staff.invite", "operator.inviteOwner":
		return o.invite()
	case "staff.list":
		type row struct {
			organization.Membership
			Version     int64
			DisplayName string
			Email       string
			Grants      json.RawMessage
		}
		q := tx.Table("organization_staff_memberships m").Select(`m.*,s.email,s.display_name,
    COALESCE((SELECT jsonb_agg(action ORDER BY action) FROM organization_staff_grants g WHERE g.membership_id=m.id),'[]'::jsonb) AS grants`).
			Joins("JOIN portal_staff s ON s.id=m.staff_id").Where("m.operator_id=?", op.ID)
		if p.has("membership_id") {
			q = q.Where("m.id=?", p.str("membership_id"))
		}
		if p.has("role") {
			q = q.Where("m.role=?", p.str("role"))
		}
		if p.has("status") {
			q = q.Where("m.status=?", p.str("status"))
		}
		var rows []row
		if e := o.before(q, "m.created_at", "m.id").Find(&rows).Error; e != nil {
			return nil, e
		}
		return pageViews(o, rows, func(r row) gin.H {
			v := opObject(r.Membership)
			v["email"], v["display_name"], v["grants"], v["version"] = r.Email, r.DisplayName, r.Grants, r.Version
			return v
		})
	case "staff.setMembership":
		o.target = p.str("membership_id")
		var v struct {
			StaffID, Role string
			Version       int64
		}
		// Lock order matches human edits. An agent cannot edit its own grantor,
		// promote another owner or re-enable a suspended issuer indirectly.
		if err := tx.Exec("SELECT id FROM organization_operators WHERE id=? FOR UPDATE", op.ID).Error; err != nil {
			return nil, err
		}
		if e := tx.Table("organization_staff_memberships").Take(&v, "operator_id=? AND id=?", op.ID, o.target).Error; e != nil {
			return nil, e
		}
		if v.StaffID == actor || v.Role == "owner" {
			return nil, organization.ErrForbidden
		}
		if e := checkOpVersion(p, v.Version); e != nil {
			return nil, e
		}
		var issuer bool
		if e := tx.Raw("SELECT EXISTS(SELECT 1 FROM portal_operation_keys WHERE membership_id=? AND status<>'revoked')", o.target).Scan(&issuer).Error; e != nil {
			return nil, e
		}
		if issuer {
			return nil, organization.ErrForbidden
		}
		in := organization.SetMembershipInput{ActorStaffID: actor, OperatorID: op.ID, StaffID: v.StaffID, Role: p.str("role"), Status: p.str("status"), Grants: p.strings("grants")}
		return gin.H{"membership_id": o.target, "version": v.Version + 1, "role": in.Role, "member_status": in.Status}, s.SetMembership(ctx, tx, in)
	case "business.get":
		state, e := s.GetBusinessStatus(ctx, tx, op.ID)
		if e != nil {
			return nil, e
		}
		effective, e := s.EffectiveBusinessStatus(ctx, tx, op)
		if e != nil {
			return nil, e
		}
		readiness := []gin.H{}
		for _, feature := range []organization.BusinessFeature{organization.Registration, organization.NewPurchase, organization.ModelUsage, organization.Activity} {
			if op.Kind == organization.Platform && feature != organization.ModelUsage {
				continue
			}
			checks, e := o.a.Check(ctx, tx, op, feature)
			if e != nil {
				return nil, e
			}
			readiness = append(readiness, gin.H{"feature": feature, "requirements": checks, "enabled": state.Enabled(feature), "effective": effective.Enabled(feature)})
		}
		return gin.H{"version": state.Version, "business": state, "effective": effective, "readiness": readiness}, nil
	case "business.set":
		feature := organization.BusinessFeature(p.str("feature"))
		if op.Kind == organization.Platform && feature != organization.ModelUsage {
			return nil, organization.ErrForbidden
		}
		current, e := s.GetBusinessStatus(ctx, tx, op.ID)
		if e != nil {
			return nil, e
		}
		if e = checkOpVersion(p, current.Version); e != nil {
			return nil, e
		}
		evidence := strings.TrimSpace(p.str("evidence_reference"))
		if evidence == "" {
			evidence = "operation " + o.id
		}
		if current.Enabled(feature) == p.flag("enabled") {
			return gin.H{"feature": feature, "enabled": current.Enabled(feature), "version": current.Version, "status": "unchanged"}, nil
		}
		out, e := s.SetBusinessStatus(ctx, tx, organization.SetBusinessStatusInput{ActorStaffID: actor, OperatorID: op.ID, Feature: feature, Enabled: p.flag("enabled"), ExpectedVersion: current.Version, EvidenceReference: evidence}, o.a)
		return gin.H{"feature": feature, "enabled": out.Enabled(feature), "version": out.Version}, e
	}
	return nil, organization.ErrForbidden
}

// A tool may initiate delivery. Only the human issuer can collect the sealed
// handover from their own space, once. No reusable login material is returned
// to the tool, stored in its receipt or embedded in the activity feed.
func (o *operationCall) invite() (gin.H, error) {
	a, p, op := o.a, o.p, o.op
	firstOwner := o.spec.Method == "operator.inviteOwner"
	if firstOwner {
		child, e := a.Organization.GetOperator(o.ctx, o.tx, p.str("buyer_id"))
		if e != nil {
			return nil, e
		}
		if child.ParentOperatorID == nil || *child.ParentOperatorID != op.ID {
			return nil, organization.ErrForbidden
		}
		op = child
	}
	in := staffDelivery{Email: p.str("email"), DisplayName: p.str("display_name"), Role: p.str("role"), DeliveryMode: p.str("delivery_mode")}
	if e := a.validateDelivery(op, firstOwner, &in); e != nil {
		return nil, e
	}
	if in.DeliveryMode == "manual" {
		token, e := pc.RandomToken("A1-")
		if e != nil {
			return nil, e
		}
		in.InitialPassword = token[:29]
	}
	site, e := a.resolveRequestBrand(o.c)
	if e != nil {
		return nil, e
	}
	result, e := a.deliverStaff(o.c, o.tx, op, o.actor, site.ID, firstOwner, in)
	if e != nil {
		return nil, e
	}
	o.target = op.ID
	out := gin.H{"id": result["id"], "status": result["status"], "delivery_mode": in.DeliveryMode}
	if in.DeliveryMode == "manual" {
		handover := gin.H{"email": result["email"], "access_url": result["access_url"]}
		if ref, ok := result["link_ref"].(string); ok {
			key := a.temporaryKey("staff-invite-link", ref)
			link, found, e := a.readTemporarySecret(o.ctx, key)
			a.deleteTemporary(o.ctx, key)
			if e != nil || !found {
				return nil, errTemporaryUnavailable
			}
			handover["access_url"] = link
		} else {
			handover["initial_password"] = in.InitialPassword
		}
		key := a.temporaryKey("staff-handover", o.op.ID, o.actor, o.id)
		expires := time.Now().UTC().Add(72 * time.Hour)
		if e = a.writeTemporarySecret(o.ctx, key, string(opJSON(handover)), expires); e != nil {
			return nil, e
		}
		o.cleanup = func() { a.deleteTemporary(o.ctx, key) }
		out["handover_expires_at"] = expires
	}
	return out, nil
}

func (a *Application) operatorDelivery(c *gin.Context) {
	i, ok := a.operationOwner(c)
	if !ok {
		return
	}
	id, e := uuid.Parse(c.Param("id"))
	if e != nil || a.Redis == nil {
		handleError(c, organization.ErrNotFound)
		return
	}
	secret := a.temporaryKey("staff-handover", i.op.ID, i.member.StaffID, id.String())
	ctx := c.Request.Context()
	var activity operationActivity
	if e = a.DB.WithContext(ctx).Select("id").Take(&activity, "id=? AND operator_id=? AND staff_id=? AND method IN ?", id.String(), i.op.ID, i.member.StaffID, []string{"operator.inviteOwner", "staff.invite"}).Error; e != nil {
		handleError(c, organization.ErrNotFound)
		return
	}
	raw, e := a.Redis.GetDel(ctx, secret).Bytes()
	var sealed string
	if e != nil || json.Unmarshal(raw, &sealed) != nil {
		handleError(c, organization.ErrNotFound)
		return
	}
	value, e := pc.Open(a.Config.AppKey, sealed)
	if e != nil {
		handleError(c, errTemporaryUnavailable)
		return
	}
	c.Data(200, "application/json", []byte(value))
}
