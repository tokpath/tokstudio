package portal

import (
	"crypto/subtle"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

// Tie the form to the specific pending identity it displayed. A second sign-in
// can replace the browser's HttpOnly cookie while the first tab is still open.
func (a *Application) staffLinkID(c *gin.Context) string {
	return a.temporaryFingerprint("staff-link", c.GetString("casdoorSignupKey"))
}

func (a *Application) casdoorStaffLinkInfo(c *gin.Context) {
	flow := c.MustGet("casdoorSignup").(casdoorFlow)
	c.JSON(http.StatusOK, gin.H{"link_id": a.staffLinkID(c), "account": flow.Account})
}

func (a *Application) casdoorLinkStaff(c *gin.Context) {
	var in struct {
		LinkID   string `json:"link_id"`
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !body(c, &in) {
		return
	}
	if _, ok := key(c); !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(in.LinkID), []byte(a.staffLinkID(c))) != 1 {
		fail(c, 401, "session_expired", "会话已失效，请重新登录", false)
		return
	}

	ctx := c.Request.Context()
	flow := c.MustGet("casdoorSignup").(casdoorFlow)
	email, err := organization.NormalizeEmail(in.Email)
	if err != nil || len(in.Password) == 0 || len(in.Password) > 72 {
		handleError(c, organization.ErrInvalidCredentials)
		return
	}
	if err = a.limitAuth(ctx, []string{
		"staff-link:ip:" + c.ClientIP(),
		"staff-link:subject:" + flow.Subject,
		"staff-link:email:" + email,
	}, 30, 10, 10); err != nil {
		handleError(c, err)
		return
	}

	// Check the old credential before taking locks. A temporary password
	// delivered by another operator must not let them claim the employee.
	var id identity
	err = a.DB.WithContext(ctx).First(&id.Staff, "email=?", email).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		// Match the password check cost even for an unknown address.
		_, _ = federatedStaffHash()
		handleError(c, organization.ErrInvalidCredentials)
		return
	}
	if err != nil {
		handleError(c, err)
		return
	}
	if !organization.CheckPassword(id.Staff.PasswordHash, in.Password) || id.Staff.Status != "active" || id.Staff.MustChangePassword {
		handleError(c, organization.ErrInvalidCredentials)
		return
	}
	hash, err := federatedStaffHash()
	if err != nil {
		handleError(c, err)
		return
	}

	cookie := a.casdoorCookie(c, "signup")
	ref, _ := c.Cookie(cookie.Name)
	err = a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Both directions are unique. Never reassign a subject or staff ID.
		insert := tx.Exec(`INSERT INTO portal_casdoor_staff(issuer,subject,staff_id)
			VALUES (?,?,?) ON CONFLICT DO NOTHING`, a.Config.Casdoor.Issuer, flow.Subject, id.Staff.ID)
		if insert.Error != nil {
			return insert.Error
		}
		if insert.RowsAffected != 1 {
			return organization.ErrInvalidCredentials
		}
		// Retire the local password and previous sessions only if the original
		// credential is still current. No changes to memberships or email proof.
		update := tx.Exec(`UPDATE portal_staff SET password_hash=?,version=version+1
			WHERE id=? AND email=? AND status='active' AND NOT must_change_password AND version=?`,
			hash, id.Staff.ID, email, id.Staff.Version)
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return organization.ErrInvalidCredentials
		}
		id.Staff.Version++
		id.Staff.PasswordHash = hash
		if err := a.issueCasdoorStaffSession(c, tx, flow, &id); err != nil {
			return err
		}
		// GETDEL is the last check, so retries after a typo are possible but
		// expiry, logout or a new sign-in during verification abort the write.
		used, err := a.takeCasdoor(ctx, "signup", ref)
		if err != nil {
			return err
		}
		if used != flow {
			return organization.ErrInvalidVerification
		}
		return nil
	})
	if errors.Is(err, organization.ErrForbidden) {
		err = organization.ErrInvalidCredentials
	}
	if err != nil {
		handleError(c, err)
		return
	}
	cookie.MaxAge = -1
	http.SetCookie(c.Writer, cookie)
	a.setCookie(c, id.Token, id.Session.ExpiresAt)
	c.Set("identity", &id)
	a.sessionResponse(c)
}
