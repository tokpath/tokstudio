package portal

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	pc "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func (a *Application) operationKeys(c *gin.Context) {
	owner, ok := a.operationOwner(c)
	if !ok {
		return
	}
	items := []operationKey{}
	if e := a.DB.WithContext(c.Request.Context()).Omit("token_hash").Where("operator_id=?", owner.op.ID).Order("created_at DESC,id DESC").Find(&items).Error; e != nil {
		handleError(c, e)
		return
	}
	cards := []gin.H{}
	for _, m := range operationMethods {
		if owner.mayGrant(m) {
			cards = append(cards, m.card())
		}
	}
	c.JSON(200, gin.H{"operator_id": owner.op.ID, "environment": a.operationEnvironment(), "items": items, "methods": cards, "api_enabled": !a.Config.DisableOperationAPI})
}

func (a *Application) operationKeyDetails(c *gin.Context) {
	owner, ok := a.operationOwner(c)
	if !ok {
		return
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		handleError(c, organization.ErrNotFound)
		return
	}
	ctx := c.Request.Context()
	var key operationKey
	db := a.DB.WithContext(ctx)
	if err = db.Omit("token_hash").Take(&key, "id=? AND operator_id=?", id.String(), owner.op.ID).Error; err != nil {
		handleError(c, err)
		return
	}
	var grantor struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err = db.Table("organization_staff_memberships m").Select("s.id,s.display_name AS name").Joins("JOIN portal_staff s ON s.id=m.staff_id").Where("m.id=? AND m.operator_id=?", key.MembershipID, owner.op.ID).Take(&grantor).Error; err != nil {
		handleError(c, err)
		return
	}
	effective := []string{}
	if key.Status == "active" {
		i, e := a.operationIdentity(ctx, db, key, false)
		if e != nil && !errors.Is(e, organization.ErrForbidden) {
			handleError(c, e)
			return
		}
		if e == nil {
			for _, name := range key.Methods {
				if i.allows(operationIndex[name]) {
					effective = append(effective, name)
				}
			}
		}
	}
	history := []operationActivity{}
	if err = db.Omit("receipt", "fingerprint").Where("operator_id=? AND (key_id=? OR (source='credential' AND target=?))", owner.op.ID, key.ID, key.ID).Order("created_at DESC,id DESC").Limit(30).Find(&history).Error; err != nil {
		handleError(c, err)
		return
	}
	c.JSON(200, gin.H{"key": key, "grantor": grantor, "effective_methods": effective, "activity": history})
}

type operationKeyEdit struct {
	Action  string   `json:"action"`
	KeyID   string   `json:"key_id"`
	Version int64    `json:"expected_version"`
	Name    string   `json:"name"`
	Methods []string `json:"methods"`
}

func (in *operationKeyEdit) validate(owner operationIdentity) error {
	in.Name = strings.TrimSpace(in.Name)
	switch in.Action {
	case "create":
		if in.KeyID != "" || in.Version != 0 {
			return organization.ErrInvalidInput
		}
	case "edit", "disable", "enable", "rotate", "revoke":
		id, e := uuid.Parse(in.KeyID)
		if e != nil || id == uuid.Nil || in.Version <= 0 {
			return organization.ErrInvalidInput
		}
		in.KeyID = id.String()
	default:
		return organization.ErrInvalidInput
	}
	if in.Action != "create" && in.Action != "edit" {
		if in.Name != "" || in.Methods != nil {
			return organization.ErrInvalidInput
		}
		return nil
	}
	if in.Name == "" || utf8.RuneCountInString(in.Name) > 100 || len(in.Methods) == 0 || len(in.Methods) > len(operationMethods) {
		return organization.ErrInvalidInput
	}
	slices.Sort(in.Methods)
	for n, method := range in.Methods {
		if !owner.mayGrant(operationIndex[method]) {
			return organization.ErrForbidden
		}
		if n > 0 && in.Methods[n-1] == method {
			return organization.ErrInvalidInput
		}
	}
	return nil
}

func (a *Application) operationKeyChange(c *gin.Context) {
	owner, ok := a.operationOwner(c)
	if !ok {
		return
	}
	var in operationKeyEdit
	data, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 65536))
	if err != nil || strictOperationJSON(data, &in) != nil || decodePartnerParams(data, &in) != nil {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	if err = in.validate(owner); err != nil {
		handleError(c, err)
		return
	}
	ctx, actor, op := c.Request.Context(), owner.member.StaffID, owner.op.ID
	var secret *string
	raw, err := a.command(c, "operation-credential:"+op+":"+actor, in, func(tx *gorm.DB) (any, error) {
		if e := a.Organization.RequireOperatorOwner(ctx, tx, actor, op); e != nil {
			return nil, e
		}
		t := time.Now().UTC()
		k := operationKey{ID: uuid.NewString(), OperatorID: op, MembershipID: owner.member.ID, CreatedAt: t, Status: "active"}
		if in.Action != "create" {
			k = operationKey{}
			if e := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&k, "id=? AND operator_id=?", in.KeyID, op).Error; e != nil {
				return nil, e
			}
			if k.Status == "revoked" || k.Version != in.Version {
				return nil, organization.ErrConflict
			}
		}
		before := k.Status
		oldMethods := k.Methods
		switch in.Action {
		case "create", "edit":
			k.Name, k.Methods = in.Name, in.Methods
		case "disable":
			if k.Status != "active" {
				return nil, organization.ErrConflict
			}
			k.Status = "disabled"
		case "enable":
			if k.Status != "disabled" {
				return nil, organization.ErrConflict
			}
			k.Status = "active"
		case "revoke":
			k.Status = "revoked"
		}
		// Another owner may shut down an orphaned credential. An edit never
		// transfers the issuing membership to the person doing the edit.
		if in.Action != "disable" && in.Action != "revoke" {
			grantor, e := a.operationIdentity(ctx, tx, k, true)
			if e != nil {
				return nil, e
			}
			if grantor.frozen || grantor.transition != "" || grantor.op.Lifecycle != "active" {
				return nil, organization.ErrBusinessClosed
			}
			for _, name := range k.Methods {
				if !grantor.allows(operationIndex[name]) {
					return nil, organization.ErrForbidden
				}
			}
		}
		if in.Action == "create" || in.Action == "rotate" {
			token, e := pc.RandomToken(operationKeyPrefix)
			if e != nil {
				return nil, e
			}
			k.TokenHash = pc.HashToken(token)
			k.Hint = token[:8] + "…" + token[len(token)-4:]
			secret = &token
		}
		k.Version++
		k.UpdatedAt = t
		if in.Action == "create" {
			if e := tx.Create(&k).Error; e != nil {
				return nil, e
			}
		} else if e := tx.Model(&k).Select("version", "updated_at", "name", "methods", "status", "token_hash", "hint").Updates(&k).Error; e != nil {
			return nil, e
		}
		activity := newActivity(c, op, actor, "credential", "credential."+in.Action, k.ID)
		activity.Summary = opJSON(gin.H{"before": before, "status": k.Status, "version": k.Version, "methods": k.Methods, "previous_methods": oldMethods})
		if e := tx.Create(&activity).Error; e != nil {
			return nil, e
		}
		return gin.H{"id": k.ID, "status": k.Status, "version": k.Version}, nil
	})
	if err != nil {
		handleError(c, err)
		return
	}
	c.JSON(200, gin.H{"key": raw, "secret": secret})
}
