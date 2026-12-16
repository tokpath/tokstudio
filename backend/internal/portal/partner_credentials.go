package portal

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/branding"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	pc "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const partnerCredentialPrefix = "thp_"

type partnerCredential struct {
	ID         string     `json:"id"`
	BrandID    string     `json:"-"`
	OperatorID string     `json:"-"`
	Name       string     `json:"name"`
	TokenHash  string     `json:"-"`
	Status     string     `json:"status" gorm:"-"`
	CreatedAt  time.Time  `json:"created_at"`
	UpdatedAt  time.Time  `json:"updated_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

func (partnerCredential) TableName() string { return "portal_partner_keys" }

func (k *partnerCredential) present() {
	k.Status = "active"
	if k.RevokedAt != nil {
		k.Status = "revoked"
	}
}

func (a *Application) authenticatePartner(c *gin.Context) (partnerCaller, error) {
	var caller partnerCaller
	denied := &partnerError{Status: 401, Code: "invalid_management_key", Message: "管理 Key 无效或不属于当前品牌"}
	auth := c.GetHeader("Authorization")
	token, ok := strings.CutPrefix(auth, "Bearer ")
	if !ok || !strings.HasPrefix(token, partnerCredentialPrefix) || len(token) != len(partnerCredentialPrefix)+48 {
		return caller, denied
	}
	brand, err := a.resolveRequestBrand(c)
	if errors.Is(err, branding.ErrNotFound) || errors.Is(err, branding.ErrInvalidInput) || errors.Is(err, organization.ErrNotFound) || (err == nil && brand.Status != "active") {
		return caller, denied
	}
	if err != nil {
		return caller, err
	}
	if brand.ID != a.Installation.BrandID && !a.allowLegacyChannel(c, brand.ID) {
		return caller, denied
	}
	var key partnerCredential
	err = a.DB.WithContext(c.Request.Context()).Table("portal_partner_keys k").Select("k.*").
		Joins("JOIN organization_operators o ON o.id=k.operator_id AND o.brand_id=k.brand_id").
		Where("k.brand_id=? AND k.token_hash=? AND k.revoked_at IS NULL AND o.kind='channel' AND o.parent_operator_id=?", a.Installation.BrandID, pc.HashToken(token), a.Installation.OperatorID).Take(&key).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return caller, denied
	}
	if err != nil {
		return caller, err
	}
	return partnerCaller{ID: key.ID, OperatorID: key.OperatorID, BrandID: key.BrandID}, nil
}

func (a *Application) partnerCredentialStaff(c *gin.Context) (organization.Operator, string, bool) {
	ctx := c.Request.Context()
	operatorID, actor := c.Param("operatorId"), subject(c).Staff.ID
	if err := a.Organization.RequireOperatorOwner(ctx, nil, actor, operatorID); err != nil {
		handleError(c, err)
		return organization.Operator{}, actor, false
	}
	op, err := a.Organization.GetOperator(ctx, nil, operatorID)
	if err != nil {
		handleError(c, err)
		return op, actor, false
	}
	if op.Kind != organization.Channel || op.ParentOperatorID == nil || *op.ParentOperatorID != a.Installation.OperatorID || !a.canEnterStaffBrand(brand(c).ID, op.BrandID) {
		handleError(c, organization.ErrForbidden)
		return op, actor, false
	}
	return op, actor, true
}

func (a *Application) partnerCredentials(c *gin.Context) {
	op, _, ok := a.partnerCredentialStaff(c)
	if !ok {
		return
	}
	items := []partnerCredential{}
	err := a.DB.WithContext(c.Request.Context()).Omit("token_hash").Where("operator_id=? AND brand_id=?", op.ID, op.BrandID).Order("created_at DESC,id DESC").Find(&items).Error
	if err != nil {
		handleError(c, err)
		return
	}
	for index := range items {
		items[index].present()
	}
	origin := strings.TrimSuffix(a.brandAPIEndpoint(c.Request.Context(), op.BrandID), "/v1")
	c.JSON(200, gin.H{"items": items, "api_origin": origin})
}

func (a *Application) partnerCredentialCommand(c *gin.Context) {
	op, actor, ok := a.partnerCredentialStaff(c)
	if !ok {
		return
	}
	var in partnerKeyCommand
	if !body(c, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	switch in.Action {
	case "create":
		if in.KeyID != "" || in.Name == "" || utf8.RuneCountInString(in.Name) > 100 || strings.ContainsRune(in.Name, 0) {
			handleError(c, organization.ErrInvalidInput)
			return
		}
	case "rotate", "revoke":
		id, err := uuid.Parse(in.KeyID)
		if err != nil || id == uuid.Nil || in.Name != "" {
			handleError(c, organization.ErrInvalidInput)
			return
		}
		in.KeyID = id.String()
	default:
		handleError(c, organization.ErrInvalidInput)
		return
	}
	ctx := c.Request.Context()
	var secret *string
	raw, err := a.command(c, "partner-key-admin:"+op.ID, in, func(tx *gorm.DB) (any, error) {
		return a.managePartnerKey(ctx, tx, op, actor, in, &secret)
	})
	if err != nil {
		handleError(c, err)
		return
	}
	c.JSON(200, gin.H{"key": json.RawMessage(raw), "secret": secret})
}

type partnerKeyCommand struct {
	Action string `json:"action"`
	Name   string `json:"name"`
	KeyID  string `json:"key_id"`
}

func (a *Application) managePartnerKey(ctx context.Context, tx *gorm.DB, op organization.Operator, actor string, in partnerKeyCommand, secret **string) (partnerCredential, error) {
	if op.Kind != organization.Channel || op.ParentOperatorID == nil || *op.ParentOperatorID != a.Installation.OperatorID {
		return partnerCredential{}, organization.ErrForbidden
	}

	if err := a.Organization.LockOperatorResponsibility(ctx, tx, op.ID); err != nil {
		return partnerCredential{}, err
	}
	if err := a.Organization.RequireOperatorOwner(ctx, tx, actor, op.ID); err != nil {
		return partnerCredential{}, err
	}
	if in.Action != "revoke" {
		current, err := a.Organization.GetOperator(ctx, tx, op.ID)
		if err != nil {
			return partnerCredential{}, err
		}
		if current.Lifecycle != "active" {
			return partnerCredential{}, organization.ErrBusinessClosed
		}
		if err := a.Organization.RequireNoTakeover(ctx, tx, op.ID); err != nil {
			return partnerCredential{}, err
		}
		if err := a.Organization.RequireUnfrozen(ctx, tx, op.BrandID, op.ID, "", "all_new_business"); err != nil {
			return partnerCredential{}, err
		}
	}
	var key partnerCredential
	now := time.Now().UTC()
	if in.Action == "create" {
		key = partnerCredential{ID: uuid.NewString(), BrandID: op.BrandID, OperatorID: op.ID, Name: in.Name, CreatedAt: now, UpdatedAt: now}
	} else {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&key, "id=? AND operator_id=? AND brand_id=?", in.KeyID, op.ID, op.BrandID).Error; err != nil {
			return partnerCredential{}, err
		}
		if key.RevokedAt != nil {
			if in.Action == "rotate" {
				return partnerCredential{}, organization.ErrConflict
			}
			key.present()
			return key, nil
		}
		key.UpdatedAt = now
	}
	if in.Action == "revoke" {
		key.RevokedAt = &now
	} else {
		token, err := pc.RandomToken(partnerCredentialPrefix)
		if err != nil {
			return partnerCredential{}, err
		}
		key.TokenHash = pc.HashToken(token)
		*secret = &token
	}
	var err error
	if in.Action == "create" {
		err = tx.Create(&key).Error
	} else {
		err = tx.Model(&key).Updates(map[string]any{"token_hash": key.TokenHash, "updated_at": key.UpdatedAt, "revoked_at": key.RevokedAt}).Error
	}
	if err != nil {
		return partnerCredential{}, err
	}
	if err = a.Organization.RecordPartnerKeyAction(tx, op.ID, actor, key.ID, in.Action); err != nil {
		return partnerCredential{}, err
	}
	key.present()
	return key, nil
}
