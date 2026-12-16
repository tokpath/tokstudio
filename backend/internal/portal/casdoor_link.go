package portal

import (
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"gorm.io/gorm"
)

const casdoorLinkKind = "casdoor_link"

func (a *Application) casdoorLinkAllowed(c *gin.Context) bool {
	host := bareHost(a.requestHost(c))
	return a.Config.Casdoor.enabled() && !a.internalHostname(host) &&
		strings.EqualFold(host, a.Config.OfficialHost) && brand(c).ID == a.storefrontBrand()
}

func (a *Application) sendCasdoorLinkCode(c *gin.Context, email string) {
	if !a.verificationMailAvailable(c, casdoorLinkKind) {
		return
	}
	ctx, brandID := c.Request.Context(), brand(c).ID
	signup := c.GetString("casdoorSignupKey")
	scope := "casdoor-email:link:" + a.temporaryFingerprint("signup", signup)
	raw, err := a.command(c, scope, email, func(tx *gorm.DB) (any, error) {
		latest, err := lockVerificationRecipient(tx, brandID, casdoorLinkKind, email)
		if err != nil {
			return nil, err
		}
		if remaining := time.Until(latest.ExpiresAt); remaining > 0 && latest.CompletedAt == nil {
			return nil, &verificationResendTooSoon{remaining: remaining}
		}
		customer, version, err := a.Organization.LockVerifiedCustomerEmail(ctx, tx, brandID, email)
		if err != nil {
			return nil, err
		}
		var linked bool
		if err = tx.Raw("SELECT EXISTS(SELECT 1 FROM portal_casdoor_customers WHERE customer_id=?)", customer).Scan(&linked).Error; err != nil {
			return nil, err
		}
		if linked {
			return nil, organization.ErrEmailAlreadyRegistered
		}
		v, err := a.newCustomerEmailVerification(c, tx, casdoorLinkKind, email)
		if err != nil {
			return nil, err
		}
		code := emailVerificationCode{Kind: casdoorLinkKind, IntentID: customer, CredentialVersion: version}
		if err = a.issueVerificationCode(c, tx, v, code, "", "确认将原账户绑定到 Casdoor"); err != nil {
			return nil, err
		}
		return gin.H{"kind": "link", "verification_id": v.ID, "expires_at": v.ExpiresAt}, nil
	})
	verificationCodeSent(c, raw, err)
}

func (a *Application) casdoorLink(c *gin.Context) {
	if !a.casdoorLinkAllowed(c) {
		handleError(c, organization.ErrForbidden)
		return
	}
	var in struct {
		ID   string `json:"verification_id"`
		Code string `json:"code"`
	}
	if !body(c, &in) {
		return
	}
	if _, ok := key(c); !ok {
		return
	}
	a.confirmCasdoorCustomer(c, in.ID, func(tx *gorm.DB, verified *emailVerification, used *emailVerificationCode) (string, error) {
		v, code, err := a.matchVerificationCode(c, tx, casdoorLinkKind, in.ID, in.Code, in)
		if err != nil {
			return "", err
		}
		customer, version, err := a.Organization.LockVerifiedCustomerEmail(c.Request.Context(), tx, v.BrandID, v.Email)
		if err != nil {
			return "", err
		}
		if customer != code.IntentID || version != code.CredentialVersion {
			return "", organization.ErrInvalidVerification
		}
		if err = tx.Model(&v).Update("completed_at", time.Now().UTC()).Error; err != nil {
			return "", err
		}
		*verified, *used = v, code
		return customer, nil
	})
}
