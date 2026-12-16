package portal

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/incentives"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	pc "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
	"github.com/tokpath/tokstudio/backend/internal/platform/mail"
	"gorm.io/gorm"
)

type staffDelivery struct {
	Email, Role     string
	DeliveryMode    string `json:"delivery_mode"`
	DisplayName     string `json:"display_name"`
	InitialPassword string `json:"initial_password"`
}

func (a *Application) inviteStaff(c *gin.Context, op organization.Operator, actor string, firstOwner bool) {
	var in staffDelivery
	if !body(c, &in) {
		return
	}
	if e := a.validateDelivery(op, firstOwner, &in); e != nil {
		handleError(c, e)
		return
	}
	scope := "staff-invite:"
	if firstOwner {
		scope = "first-owner-invite:"
	}
	raw, e := a.command(c, scope+op.ID, in, func(tx *gorm.DB) (any, error) {
		return a.deliverStaff(c, tx, op, actor, brand(c).ID, firstOwner, in)
	})
	a.staffInvitationResponse(c, raw, e)
}

func (a *Application) validateDelivery(op organization.Operator, firstOwner bool, in *staffDelivery) error {
	if firstOwner {
		if in.Role != "" && in.Role != "owner" {
			return organization.ErrInvalidInput
		}
		in.Role = "owner"

	}
	if a.Config.Casdoor.enabled() {
		if in.InitialPassword != "" || (in.DeliveryMode != "" && in.DeliveryMode != "email") {
			return organization.ErrForbidden
		}
		in.DeliveryMode = "email"
	}
	if in.DeliveryMode == "" {
		in.DeliveryMode = "manual"
	}
	if in.DeliveryMode != "manual" && in.DeliveryMode != "email" {
		return organization.ErrInvalidInput
	}
	if in.DeliveryMode == "email" && !a.Mail.AvailableForBrand(op.BrandID) {
		return incentives.ErrNotReady
	}

	return nil
}

func (a *Application) deliverStaff(c *gin.Context, tx *gorm.DB, op organization.Operator, actor, siteID string, firstOwner bool, in staffDelivery) (gin.H, error) {
	ctx := c.Request.Context()
	email, e := organization.NormalizeEmail(in.Email)
	if e != nil {
		return nil, e
	}
	// Serialize provisioning across all operators; an existing account is never reset.
	if e = tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", "staff-email:"+email).Error; e != nil {
		return nil, e
	}
	if a.Config.Casdoor.enabled() {
		var unavailable bool
		if e = tx.Raw(`SELECT EXISTS(SELECT 1 FROM portal_staff s WHERE s.email=? AND
				(s.status <> 'active' OR NOT EXISTS(SELECT 1 FROM portal_casdoor_staff m WHERE m.staff_id=s.id AND m.issuer=?)))`,
			email, a.Config.Casdoor.Issuer).Scan(&unavailable).Error; e != nil {
			return nil, e
		}
		if unavailable {
			return nil, organization.ErrEmailAlreadyRegistered
		}
	}
	var inv organization.StaffInvitation
	if firstOwner {
		inv, e = a.Organization.InviteFirstOwner(ctx, tx, actor, op.ID, email)
	} else {
		inv, e = a.Organization.InviteStaff(ctx, tx, actor, op.ID, email, in.Role)
	}
	if e != nil {
		return nil, e
	}
	if in.Role == "owner" {
		if e = expireReplacedOwnerInvitations(tx, op.ID); e != nil {
			return nil, e
		}
	}
	scheme := "https"
	if !a.Config.IsProduction() {
		scheme = "http"
	}
	origin := scheme + "://" + a.requestHost(c)
	if in.DeliveryMode == "manual" {
		var existing Staff
		e = tx.Where("email=?", inv.Email).Take(&existing).Error
		if errors.Is(e, gorm.ErrRecordNotFound) {
			hash, err := organization.HashPassword(in.InitialPassword)
			if err != nil {
				return nil, err
			}
			staff := Staff{ID: uuid.NewString(), Email: inv.Email, DisplayName: strings.TrimSpace(in.DisplayName), PasswordHash: hash, Version: 1, Status: "active", MustChangePassword: true, CreatedAt: time.Now().UTC()}
			if staff.DisplayName == "" {
				staff.DisplayName = inv.Email
			}
			if e = tx.Create(&staff).Error; e != nil {
				return nil, e
			}
			if _, e = a.Organization.AcceptAuthenticatedStaffInvitation(ctx, tx, inv.Token, staff.ID, staff.Email); e != nil {
				return nil, e
			}
			return gin.H{"id": staff.ID, "status": "account_created", "email": staff.Email, "access_url": origin + "/login", "requires_password_change": true, "message": "账号已开通，请将登录入口、邮箱和初始密码交给负责人；首次登录需要修改密码"}, nil
		}
		if e != nil {
			return nil, e
		}
		if existing.Status != "active" {
			return nil, organization.ErrInvalidCredentials
		}
	}
	proof, e := pc.RandomToken("staff_")
	if e != nil {
		return nil, e
	}
	kind := "staff_invitation"
	if in.DeliveryMode == "manual" {
		kind = "staff_invitation_manual"
	}
	record := challenge{ID: uuid.NewString(), IntentID: inv.ID, BrandID: siteID, Kind: kind, DisplayName: inv.Email, ProofHash: pc.HashToken(proof), ExpiresAt: inv.ExpiresAt, CreatedAt: time.Now().UTC()}
	if e = tx.Create(&record).Error; e != nil {
		return nil, e
	}
	token := record.ID + "." + proof + "." + inv.Token
	link := origin + "/staff-invitation?token=" + url.QueryEscape(token)
	if in.DeliveryMode == "manual" {
		if err := a.writeTemporarySecret(ctx, a.temporaryKey("staff-invite-link", record.ID), link, inv.ExpiresAt); err != nil {
			return nil, err
		}
		return gin.H{"id": inv.ID, "status": "invitation_created", "email": inv.Email, "link_ref": record.ID, "message": "此邮箱已有经营人员账号，原密码保持不变。请将邀请链接交给本人，72 小时内使用原密码接受邀请"}, nil
	}
	b, e := a.Organization.GetBrand(ctx, tx, op.BrandID)
	if e != nil {
		return nil, e
	}
	message := mail.Message{ID: uuid.NewString(), To: inv.Email, BrandID: op.BrandID, Brand: b.Name, Subject: httpx.LocalizedText(httpx.RequestLocale(c.Request), "经营人员邀请"), Text: strings.ReplaceAll(httpx.LocalizedText(httpx.RequestLocale(c.Request), "您受邀加入 {name}。请使用此邮箱接受邀请："), "{name}", op.Name) + "\n" + link}
	return commandResult(inv.ID, "invitation_queued"), a.enqueueMail(tx, record.ID, "staff_invitation", inv.ExpiresAt, message)
}

func (a *Application) staffInvitationResponse(c *gin.Context, raw json.RawMessage, err error) {
	if err != nil {
		handleError(c, err)
		return
	}
	var result gin.H
	if err = json.Unmarshal(raw, &result); err != nil {
		handleError(c, err)
		return
	}
	if id, ok := result["link_ref"].(string); ok {
		delete(result, "link_ref")
		ctx := c.Request.Context()
		var available challenge
		err = a.DB.WithContext(ctx).Select("id").Take(&available,
			"id=? AND kind='staff_invitation_manual' AND completed_at IS NULL AND expires_at>clock_timestamp()", id).Error
		if err == nil {
			var link string
			var found bool
			link, found, err = a.readTemporarySecret(ctx, a.temporaryKey("staff-invite-link", id))
			if err == nil && found {
				result["access_url"] = link
			}
		}
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			handleError(c, err)
			return
		}
		if result["access_url"] == nil {
			result["message"] = "此邀请链接已失效。若对方尚未加入，请重新邀请。"
		}
	}
	if message, ok := result["message"].(string); ok {
		result["message"] = httpx.LocalizedText(httpx.RequestLocale(c.Request), message)
	}
	c.JSON(http.StatusOK, result)
}

func expireReplacedOwnerInvitations(tx *gorm.DB, operatorID string) error {
	return tx.Exec(`WITH expired AS (
 UPDATE portal_challenges ch SET expires_at = i.expires_at
 FROM organization_staff_invitations i
 WHERE ch.intent_id = i.id AND i.operator_id = ? AND i.role = 'owner'
 AND i.accepted_at IS NULL AND i.expires_at <= CURRENT_TIMESTAMP AND ch.expires_at > i.expires_at
 AND ch.kind IN ('staff_invitation', 'staff_invitation_manual') AND ch.completed_at IS NULL
 RETURNING ch.id, ch.expires_at
)
UPDATE portal_messages m SET expires_at = e.expires_at
FROM expired e WHERE m.subject_id = e.id AND m.status = 'pending' AND m.expires_at > e.expires_at`, operatorID).Error
}

func (a *Application) acceptStaff(c *gin.Context) {
	var in struct {
		Token, Password string
		DisplayName     string `json:"display_name"`
	}
	if !body(c, &in) {
		return
	}
	if err := a.throttle(c.Request.Context(), "staff-accept:"+c.ClientIP()); err != nil {
		handleError(c, err)
		return
	}
	ctx := c.Request.Context()
	var manualChallengeID string
	raw, e := a.command(c, "staff-accept:"+brand(c).ID, in, func(tx *gorm.DB) (any, error) {
		ch, proof, e := a.verifiedChallenge(c, tx, in.Token, "")
		if e != nil {
			return nil, e
		}
		if ch.Kind != "staff_invitation" && ch.Kind != "staff_invitation_manual" {
			return nil, organization.ErrInvalidVerification
		}
		email := strings.ToLower(strings.TrimSpace(ch.DisplayName))
		if e = tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", "staff-email:"+email).Error; e != nil {
			return nil, e
		}
		var staff Staff
		e = tx.Where("email=?", email).Take(&staff).Error
		if errors.Is(e, gorm.ErrRecordNotFound) {
			if ch.Kind == "staff_invitation_manual" {
				return nil, organization.ErrInvalidCredentials
			}
			hash, err := organization.HashPassword(in.Password)
			if err != nil {
				return nil, err
			}
			staff = Staff{ID: uuid.NewString(), Email: email, DisplayName: in.DisplayName, PasswordHash: hash, Version: 1, Status: "active", EmailVerified: true, CreatedAt: time.Now()}
			if staff.DisplayName == "" {
				staff.DisplayName = email
			}
			if e = tx.Create(&staff).Error; e != nil {
				return nil, e
			}
		} else if e != nil {
			return nil, e
		} else if staff.Status != "active" || !organization.CheckPassword(staff.PasswordHash, in.Password) {
			return nil, organization.ErrInvalidCredentials
		}
		if ch.Kind == "staff_invitation" && !staff.EmailVerified {
			if e = tx.Model(&staff).Update("email_verified", true).Error; e != nil {
				return nil, e
			}
		}
		if _, e = a.Organization.AcceptAuthenticatedStaffInvitation(ctx, tx, proof, staff.ID, staff.Email); e != nil {
			return nil, e
		}
		if e = tx.Model(&challenge{}).Where("id=?", ch.ID).Update("completed_at", time.Now()).Error; e != nil {
			return nil, e
		}
		if ch.Kind == "staff_invitation_manual" {
			manualChallengeID = ch.ID
		}
		return commandResult(staff.ID, "staff_invitation_accepted"), nil
	})
	if e == nil && manualChallengeID != "" {
		a.deleteTemporary(ctx, a.temporaryKey("staff-invite-link", manualChallengeID))
	}
	jsonResponse(c, raw, e)
}

func (a *Application) emailChange(c *gin.Context) {
	var in struct {
		CurrentPassword string `json:"current_password"`
		NewEmail        string `json:"new_email"`
	}
	if !body(c, &in) {
		return
	}
	if !a.Mail.AvailableForBrand(brand(c).ID) {
		handleError(c, incentives.ErrNotReady)
		return
	}
	id := subject(c)
	raw, e := a.command(c, "email-change:"+id.Customer.Customer.ID, in, func(tx *gorm.DB) (any, error) {
		ch, e := a.Organization.BeginEmailChange(c.Request.Context(), tx, id.Customer.Customer.ID, in.CurrentPassword, in.NewEmail)
		if e != nil {
			return nil, e
		}
		e = a.queueEmailChange(tx, c, ch)
		return commandResult(ch.Intent.ID, "verification_queued"), e
	})
	jsonResponse(c, raw, e)
}
