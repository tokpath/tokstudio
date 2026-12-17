package portal

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	pc "github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"gorm.io/gorm"
)

func (a *Application) casdoorLogin(c *gin.Context, flow casdoorFlow) (string, error) {
	ctx := c.Request.Context()
	var id identity
	err := a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if flow.Kind == "staff" {
			return a.casdoorStaff(c, tx, flow, &id)
		}
		var customer string
		if err := tx.Table("portal_casdoor_customers").Where("issuer=? AND subject=? AND brand_id=?", a.Config.Casdoor.Issuer, flow.Subject, flow.BrandID).Pluck("customer_id", &customer).Error; err != nil || customer == "" {
			return err
		}
		return a.casdoorCustomer(c, tx, customer, &id)
	})
	if err != nil {
		return "", err
	}
	if id.Token == "" {
		cookie := a.casdoorCookie(c, "signup")
		// Leave time to enter a code requested at the end of the email step.
		lifetime := 10*time.Minute + verificationCodeLifetime
		q := url.Values{"casdoor": {"register"}, "invite_code": {flow.InviteCode}, "next": {flow.Next}}
		if flow.Kind == "staff" {
			if !a.staffCredentialHost(c) {
				return "/login?casdoor=staff-entry", nil
			}
			lifetime = 10 * time.Minute
			q = url.Values{"casdoor": {"link-staff"}, "next": {flow.Next}}
		}
		cookie.MaxAge = int(lifetime.Seconds())
		cookie.Value, err = a.saveCasdoor(ctx, "signup", flow, lifetime)
		if err != nil {
			return "", err
		}
		http.SetCookie(c.Writer, cookie)
		return "/login?" + q.Encode(), nil
	}
	a.setCookie(c, id.Token, id.Session.ExpiresAt)
	if flow.Kind == "staff" {
		return "/login?casdoor=staff&next=" + url.QueryEscape(flow.Next), nil
	}
	if flow.Next != "" {
		return flow.Next, nil
	}
	return "/workspace", nil
}

func (a *Application) casdoorCustomer(c *gin.Context, tx *gorm.DB, customer string, id *identity) error {
	result, err := a.Organization.LoginFederatedCustomer(c.Request.Context(), tx, brand(c).ID, customer)
	if err != nil {
		return err
	}
	id.Customer, id.Token = result.Principal, result.AccessToken
	id.Session = browserSession{AuthSource: "casdoor", Kind: "customer", BrandID: brand(c).ID, SubjectID: customer, CredentialVersion: id.Customer.CredentialVersion, TokenHash: pc.HashToken(id.Token), ExpiresAt: result.ExpiresAt, CreatedAt: time.Now().UTC()}
	return tx.Create(&id.Session).Error
}

func (a *Application) casdoorStaff(c *gin.Context, tx *gorm.DB, flow casdoorFlow, id *identity) error {
	ctx := c.Request.Context()
	issuer := a.Config.Casdoor.Issuer
	var staffID string
	if err := tx.Table("portal_casdoor_staff").Where("issuer=? AND subject=?", issuer, flow.Subject).Pluck("staff_id", &staffID).Error; err != nil {
		return err
	}
	if staffID != "" {
		if err := tx.First(&id.Staff, "id=? AND status='active'", staffID).Error; err != nil {
			return err
		}
	}
	if flow.Invitation != "" {
		// Only an emailed invitation proves ownership of the invited address.
		ch, proof, err := a.verifiedChallenge(c, tx, flow.Invitation, "staff_invitation")
		if err != nil || ch.CompletedAt != nil {
			return organization.ErrInvalidVerification
		}
		email := strings.ToLower(strings.TrimSpace(ch.DisplayName))
		if staffID == "" {
			if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", "staff-email:"+email).Error; err != nil {
				return err
			}
			hash, err := federatedStaffHash()
			if err != nil {
				return err
			}
			id.Staff = Staff{ID: uuid.NewString(), Email: email, DisplayName: email, PasswordHash: hash, Version: 1, Status: "active", EmailVerified: true, CreatedAt: time.Now().UTC()}
			if err := tx.Create(&id.Staff).Error; err != nil {
				return err
			}
			if err := tx.Exec("INSERT INTO portal_casdoor_staff(issuer,subject,staff_id) VALUES(?,?,?)", issuer, flow.Subject, id.Staff.ID).Error; err != nil {
				return err
			}
		}
		if email != id.Staff.Email {
			return organization.ErrInvalidCredentials
		}
		if _, err = a.Organization.AcceptAuthenticatedStaffInvitation(ctx, tx, proof, id.Staff.ID, email); err != nil {
			return err
		}
		if err = tx.Model(&ch).Update("completed_at", time.Now()).Error; err != nil {
			return err
		}
	}
	if id.Staff.ID == "" {
		// An unlinked staff sign-in is only a pending identity. Invitations
		// above must succeed on their own and never fall back to a password.
		return nil
	}
	return a.issueCasdoorStaffSession(c, tx, flow, id)
}

func (a *Application) issueCasdoorStaffSession(c *gin.Context, tx *gorm.DB, flow casdoorFlow, id *identity) error {
	ctx := c.Request.Context()
	memberships, err := a.Organization.MembershipsForStaff(ctx, tx, id.Staff.ID)
	if err != nil {
		return err
	}
	for _, ws := range memberships {
		if !a.canEnterStaffBrand(flow.BrandID, ws.Operator.BrandID) {
			continue
		}
		id.Token, err = pc.RandomToken("ths_")
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		id.Session = browserSession{AuthSource: "casdoor", Kind: "staff", BrandID: flow.BrandID, SubjectID: id.Staff.ID, CredentialVersion: id.Staff.Version, TokenHash: pc.HashToken(id.Token), CreatedAt: now, ExpiresAt: now.Add(12 * time.Hour)}
		return tx.Create(&id.Session).Error
	}
	return organization.ErrForbidden
}

// The existing credential row supplies session versioning. Never expose a local password.
func randomFederatedPassword() (string, error) {
	raw, err := pc.RandomToken("")
	if err != nil {
		return "", err
	}
	return raw[:24] + "Aa1!", nil
}

func federatedStaffHash() (string, error) {
	password, err := randomFederatedPassword()
	if err != nil {
		return "", err
	}
	return organization.HashPassword(password)
}

func (a *Application) casdoorPending(kind string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if kind == "staff" && !a.staffCredentialHost(c) {
			handleError(c, organization.ErrForbidden)
			return
		}
		raw, _ := c.Cookie(a.casdoorCookie(c, "signup").Name)
		if raw == "" || len(raw) > 256 {
			fail(c, 401, "session_expired", "会话已失效，请重新登录", false)
			return
		}
		var flow casdoorFlow
		key := a.casdoorKey("signup", raw)
		value, ok, err := a.readTemporarySecret(c.Request.Context(), key)
		if err != nil {
			handleError(c, err)
			return
		}
		if !ok || json.Unmarshal([]byte(value), &flow) != nil || flow.Kind != kind || flow.Invitation != "" || flow.Subject == "" || flow.Origin != a.casdoorOrigin(c) || flow.BrandID != brand(c).ID {
			fail(c, 401, "session_expired", "会话已失效，请重新登录", false)
			return
		}
		c.Set("casdoorSignup", flow)
		c.Set("casdoorSignupKey", key)
		c.Next()
	}
}

func (a *Application) casdoorRegister(c *gin.Context) {
	var in verificationInput
	if !body(c, &in) {
		return
	}
	if _, ok := key(c); !ok {
		return
	}
	flow := c.MustGet("casdoorSignup").(casdoorFlow)
	if in.Token != "" || in.Password != "" || in.RegistrationID == "" || !strings.EqualFold(strings.TrimSpace(in.InviteCode), strings.TrimSpace(flow.InviteCode)) {
		handleError(c, organization.ErrInvalidInput)
		return
	}
	a.confirmCasdoorCustomer(c, in.RegistrationID, func(tx *gorm.DB, verified *emailVerification, used *emailVerificationCode) (string, error) {
		password, err := randomFederatedPassword()
		if err != nil {
			return "", err
		}
		in.Password = password
		return a.completeRegistrationCode(c, tx, in, verified, used)
	})
}

func (a *Application) confirmCasdoorCustomer(c *gin.Context, verificationID string, verify func(*gorm.DB, *emailVerification, *emailVerificationCode) (string, error)) {
	if _, err := uuid.Parse(verificationID); err != nil {
		handleError(c, errInvalidVerificationCode)
		return
	}
	ctx := c.Request.Context()
	flow := c.MustGet("casdoorSignup").(casdoorFlow)
	var binding string
	found, err := a.readTemporary(ctx, a.temporaryKey("casdoor-email", verificationID), &binding)
	if err != nil {
		handleError(c, err)
		return
	}
	if !found || binding != c.GetString("casdoorSignupKey") {
		handleError(c, organization.ErrInvalidVerification)
		return
	}
	var id identity
	var verified emailVerification
	var used emailVerificationCode
	err = a.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		customer, err := verify(tx, &verified, &used)
		if err != nil {
			return err
		}
		insert := tx.Exec("INSERT INTO portal_casdoor_customers(issuer,subject,brand_id,customer_id) VALUES(?,?,?,?) ON CONFLICT DO NOTHING", a.Config.Casdoor.Issuer, flow.Subject, flow.BrandID, customer)
		if insert.Error != nil {
			return insert.Error
		}
		if insert.RowsAffected != 1 {
			return organization.ErrConflict
		}
		return a.casdoorCustomer(c, tx, customer, &id)
	})
	if err != nil {
		verificationCompleted(c, nil, err)
		return
	}
	a.consumeVerificationCode(ctx, verified, used)
	a.deleteTemporary(ctx, a.temporaryKey("casdoor-email", verificationID))
	a.deleteTemporary(ctx, c.GetString("casdoorSignupKey"))
	cookie := a.casdoorCookie(c, "signup")
	cookie.MaxAge = -1
	http.SetCookie(c.Writer, cookie)
	a.setCookie(c, id.Token, id.Session.ExpiresAt)
	c.Set("identity", &id)
	a.sessionResponse(c)
}
