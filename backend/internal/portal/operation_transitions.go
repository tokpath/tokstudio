package portal

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/remediation"
)

func (o *operationCall) transitions() (gin.H, error) {
	ctx, tx, p, op, actor := o.ctx, o.tx, o.p, o.op, o.actor
	org := o.a.Organization
	s := *o.a.Remediation
	s.DB = tx
	id := p.str("takeover_id")
	var v remediation.Takeover
	var err error
	switch o.spec.Method {
	case "restriction.list":
		q, e := org.ScopeFreezesQuery(ctx, tx, actor, op.ID)
		if e != nil {
			return nil, e
		}
		q = o.filter(q, "scope_kind", "scope_id", "action", "enabled")
		var rows []organization.ScopeFreeze
		if e = o.before(q, "updated_at", "(scope_kind||':'||scope_id::text||':'||action)").Find(&rows).Error; e != nil {
			return nil, e
		}
		return pageViews(o, rows, func(r organization.ScopeFreeze) gin.H {
			item := opObject(r)
			item["restriction_id"] = r.ScopeKind + ":" + r.ScopeID + ":" + r.Action
			item["id"] = item["restriction_id"]
			item["created_at"] = r.UpdatedAt
			return item
		})
	case "restriction.create", "restriction.update":
		in := organization.ScopeFreezeInput{OperatorID: op.ID, ActorStaffID: actor, ScopeKind: p.str("scope_kind"), ScopeID: p.str("scope_id"), Action: p.str("action"), Enabled: true, Evidence: strings.TrimSpace(p.str("evidence")), Explanation: strings.TrimSpace(p.str("explanation"))}
		if p.has("review_due_at") {
			t := p.when("review_due_at")
			in.ReviewDueAt = &t
		}
		if o.spec.Method == "restriction.update" {
			parts := strings.Split(p.str("restriction_id"), ":")
			if len(parts) != 3 {
				return nil, opInvalid("restriction_id")
			}
			if _, e := uuid.Parse(parts[1]); e != nil {
				return nil, opInvalid("restriction_id")
			}
			in.ScopeKind, in.ScopeID, in.Action = parts[0], parts[1], parts[2]
			in.Enabled = p.flag("enabled")
			in.ExpectedVersion = p.num("expected_version")
			if !in.Enabled && in.ReviewDueAt != nil {
				return nil, opInvalid("review_due_at")
			}
			q, e := org.ScopeFreezesQuery(ctx, tx, actor, op.ID)
			if e != nil {
				return nil, e
			}
			var old organization.ScopeFreeze
			if e = q.Take(&old, "scope_kind=? AND scope_id=? AND action=?", in.ScopeKind, in.ScopeID, in.Action).Error; e != nil {
				return nil, e
			}
			if e = checkOpVersion(p, old.Version); e != nil {
				return nil, e
			}
		}
		r, e := org.SetScopeFreeze(ctx, tx, in)
		o.target = in.ScopeKind + ":" + in.ScopeID + ":" + in.Action
		return gin.H{"restriction_id": o.target, "version": r.Version, "enabled": r.Enabled}, e
	case "exit.notify":
		r, e := org.ReportExit(ctx, tx, actor, op.ID, p.str("note"))
		h := gin.H{"parent_id": r.ParentID, "scope_id": op.ID}
		if !o.preview() {
			h["notice_id"] = r.ID
			o.target = r.ID
		}
		return h, e
	case "takeover.list":
		return o.transitionList()
	case "takeover.begin":
		v, err = s.BeginTakeover(ctx, remediation.TakeoverInput{ChannelID: p.str("channel_id"), TermsSummary: p.str("terms_summary"), ActorID: actor, BrandOperatorID: op.ID, BusinessKey: o.businessID, Evidence: p.str("evidence")})
		if err == nil && o.preview() {
			v, err = s.RefreshTakeover(ctx, actor, op.ID, v.ID)
			v.ID = ""
		}
	case "takeover.refresh":
		v, err = s.RefreshTakeover(ctx, actor, op.ID, id)
	case "takeover.execute":
		v, err = s.ExecuteTakeover(ctx, actor, op.ID, id, p.str("expected_snapshot"))
	case "takeover.cancel":
		v, err = s.CancelTakeover(ctx, actor, op.ID, id, p.str("evidence"))
	default:
		return nil, organization.ErrForbidden
	}
	if err != nil {
		return nil, err
	}
	o.target = v.ID
	h := gin.H{"channel_id": v.ChannelID, "state": v.State, "snapshot_fingerprint": v.SnapshotFingerprint, "blockers": append([]remediation.TakeoverBlocker{}, v.Blockers...)}
	if v.ID != "" {
		h["takeover_id"] = v.ID
	}
	if len(v.Snapshot) > 0 {
		var projection struct {
			Customers map[string]int64 `json:"customers"`
		}
		if err = json.Unmarshal(v.Snapshot, &projection); err != nil {
			return nil, err
		}
		h["customer_count"] = len(projection.Customers)
	}
	return h, nil
}

// Page the two chronological projections together. Neither actor details nor
// individual customer assets in approval snapshots cross a workspace boundary.
func (o *operationCall) transitionList() (gin.H, error) {
	exits := o.tx.Table("organization_exit_notices x").Select("x.id,x.created_at,'exit' AS kind,x.operator_id AS subject_id,x.parent_id,NULL::text AS state,x.note,'' AS snapshot_fingerprint").Where("x.operator_id=? OR x.parent_id=?", o.op.ID, o.op.ID)
	if !o.has("cooperation.manage") {
		exits = exits.Where("false")
	}
	transfers := o.tx.Table("remediation_takeovers r").Select("r.id,r.created_at,'takeover' AS kind,r.channel_id AS subject_id,r.brand_operator_id AS parent_id,r.state,r.terms_summary AS note,r.snapshot_fingerprint").Where("r.channel_id=? OR r.brand_operator_id=?", o.op.ID, o.op.ID)
	q := o.tx.Table("(? UNION ALL ?) AS actions", exits, transfers)
	if o.p.has("channel_id") {
		q = q.Where("subject_id=?", o.p.str("channel_id"))
	}
	type item struct {
		ID                  string    `json:"id"`
		CreatedAt           time.Time `json:"created_at"`
		Kind                string    `json:"kind"`
		SubjectID           string    `json:"subject_id"`
		ParentID            string    `json:"parent_id"`
		State               string    `json:"state,omitempty"`
		Note                string    `json:"note"`
		SnapshotFingerprint string    `json:"snapshot_fingerprint,omitempty"`
	}
	return opRows[item](o, o.filter(q, "kind"), nil)
}
