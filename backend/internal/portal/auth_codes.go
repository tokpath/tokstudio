package portal

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"gorm.io/gorm"
)

func (a *Application) emailAccountExists(ctx context.Context, tx *gorm.DB, brandID, email string) (bool, error) {
	if a.Config.Casdoor.enabled() {
		return a.Organization.RegistrationEmailInUse(ctx, tx, brandID, email)
	}
	var staffID string
	if err := tx.Table("portal_staff").Where("email=? AND status='active'", email).Limit(1).Pluck("id", &staffID).Error; err != nil {
		return false, err
	}
	if staffID != "" && a.staffAtBrand(ctx, staffID, brandID) {
		return true, nil
	}
	return a.Organization.RegistrationEmailInUse(ctx, tx, brandID, email)
}

func (a *Application) emailContinue(c *gin.Context) {
	var in struct {
		Email      string `json:"email"`
		InviteCode string `json:"invite_code,omitempty"`
	}
	if !body(c, &in) {
		return
	}
	if _, ok := key(c); !ok {
		return
	}
	email, err := organization.NormalizeEmail(in.Email)
	if err != nil {
		handleError(c, err)
		return
	}
	ctx, brandID := c.Request.Context(), brand(c).ID
	if err = a.limitAuth(ctx, []string{"email-entry:ip:" + c.ClientIP(), "email-entry:email:" + brandID + ":" + email}, 60, 20); err != nil {
		handleError(c, err)
		return
	}
	passwordStep := gin.H{"kind": "password"}
	if a.Config.Casdoor.enabled() {
		remaining, err := a.Redis.PTTL(ctx, c.GetString("casdoorSignupKey")).Result()
		if err != nil {
			handleError(c, errTemporaryUnavailable)
			return
		}
		if remaining < verificationCodeLifetime {
			fail(c, 401, "session_expired", "会话已失效，请重新登录", false)
			return
		}
		in.InviteCode = c.MustGet("casdoorSignup").(casdoorFlow).InviteCode
	}
	if a.internalHostname(bareHost(a.requestHost(c))) {
		c.JSON(200, passwordStep)
		return
	}
	exists, err := a.emailAccountExists(ctx, a.DB.WithContext(ctx), brandID, email)
	if err != nil {
		handleError(c, err)
		return
	}
	if exists {
		if a.casdoorLinkAllowed(c) {
			a.sendCasdoorLinkCode(c, email)
			return
		}
		if a.Config.Casdoor.enabled() {
			handleError(c, organization.ErrEmailAlreadyRegistered)
			return
		}
		c.JSON(200, passwordStep)
		return
	}
	if !a.verificationMailAvailable(c, "registration") {
		return
	}

	in.Email, in.InviteCode = email, strings.ToUpper(strings.TrimSpace(in.InviteCode))
	scope := "registration-code:" + brandID
	if a.Config.Casdoor.enabled() {
		scope = "casdoor-email:" + a.temporaryFingerprint("signup", c.GetString("casdoorSignupKey"))
	}
	raw, err := a.command(c, scope, in, func(tx *gorm.DB) (any, error) {
		latest, err := lockVerificationRecipient(tx, brandID, "registration", email)
		if err != nil {
			return nil, err
		}
		if exists, err := a.emailAccountExists(ctx, tx, brandID, email); err != nil || exists {
			if exists && a.Config.Casdoor.enabled() {
				return nil, organization.ErrEmailAlreadyRegistered
			}
			return passwordStep, err
		}
		if remaining := time.Until(latest.ExpiresAt); remaining > 0 && latest.CompletedAt == nil {
			return nil, &verificationResendTooSoon{remaining: remaining}
		}
		attribution, err := a.Organization.ResolveRegistrationIntent(ctx, tx, brandID, in.InviteCode)
		if err != nil {
			return nil, err
		}
		v, err := a.newCustomerEmailVerification(c, tx, "registration", email)
		if err != nil {
			return nil, err
		}
		result, err := a.sendUnboundRegistrationCode(c, tx, v, attribution.Operator)
		if err != nil {
			return nil, err
		}
		result["kind"] = "registration"
		return result, nil
	})
	verificationCodeSent(c, raw, err)
}

func (a *Application) newCustomerEmailVerification(c *gin.Context, tx *gorm.DB, kind, email string) (emailVerification, error) {
	if err := a.allowVerificationSend(c, kind, email); err != nil {
		return emailVerification{}, err
	}
	ctx := c.Request.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	v := emailVerification{ID: uuid.NewString(), BrandID: brand(c).ID, Kind: kind, Email: email, CreatedAt: now}
	if err := a.startVerificationGeneration(ctx, &v, now.Add(verificationCodeLifetime)); err != nil {
		return v, err
	}
	if err := tx.Create(&v).Error; err != nil {
		return v, err
	}
	if a.Config.Casdoor.enabled() {
		if stored, err := a.writeTemporary(ctx, a.temporaryKey("casdoor-email", v.ID), c.GetString("casdoorSignupKey"), v.ExpiresAt); err != nil || !stored {
			return v, errTemporaryUnavailable
		}
	}
	return v, nil
}

// The email code proves control of the address. The password and final
// affiliation are supplied once the recipient can prove control of it.
func (a *Application) sendUnboundRegistrationCode(c *gin.Context, tx *gorm.DB, v emailVerification, op organization.Operator) (gin.H, error) {
	if err := a.issueVerificationCode(c, tx, v, emailVerificationCode{Kind: "registration"}, "", "验证邮箱并完成注册"); err != nil {
		return nil, err
	}
	return gin.H{"registration_id": v.ID, "verification_required": true, "expires_at": v.ExpiresAt, "operator": a.operatorDTO(c.Request.Context(), op)}, nil
}

func (a *Application) register(c *gin.Context) {
	var in struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		DisplayName string `json:"display_name"`
		InviteCode  string `json:"invite_code"`
		Next        string `json:"next"`
	}
	if !body(c, &in) {
		return
	}
	email, err := organization.NormalizeEmail(in.Email)
	if err != nil {
		handleError(c, err)
		return
	}
	in.Email, in.Next = email, safeCustomerNext(in.Next)
	if !a.verificationMailAvailable(c, "registration") {
		return
	}
	ctx, brandID := c.Request.Context(), brand(c).ID
	raw, err := a.command(c, "registration-code:"+brandID, in, func(tx *gorm.DB) (any, error) {
		latest, err := lockVerificationRecipient(tx, brandID, "registration", email)
		if err != nil {
			return nil, err
		}
		if remaining := time.Until(latest.ExpiresAt); remaining > 0 && latest.CompletedAt == nil {
			return nil, &verificationResendTooSoon{remaining: remaining}
		}
		if err = a.allowVerificationSend(c, "registration", email); err != nil {
			return nil, err
		}
		ch, err := a.Organization.BeginRegistration(ctx, tx, organization.RegistrationIntentRequest{
			BrandID: brandID, Email: email, Password: in.Password, InviteCode: in.InviteCode, VerificationLifetime: verificationCodeLifetime,
		})
		if err != nil {
			return nil, err
		}
		v := emailVerification{ID: ch.Intent.ID, BrandID: brandID, Kind: "registration", Email: email, DisplayName: in.DisplayName, IntentID: &ch.Intent.ID, CreatedAt: time.Now().UTC()}
		if err = a.startVerificationGeneration(ctx, &v, ch.Intent.ExpiresAt); err != nil {
			return nil, err
		}
		if err = tx.Create(&v).Error; err != nil {
			return nil, err
		}
		var previousID string
		if latest.IntentID != nil && latest.CompletedAt == nil {
			previousID = *latest.IntentID
		}
		return a.sendRegistrationCode(c, tx, v, ch, previousID)
	})
	verificationCodeSent(c, raw, err)
}

func (a *Application) resendRegistration(c *gin.Context) {
	var in struct {
		RegistrationID string `json:"registration_id"`
		InviteCode     string `json:"invite_code,omitempty"`
	}
	if !body(c, &in) || !a.verificationMailAvailable(c, "registration") {
		return
	}
	ctx, brandID := c.Request.Context(), brand(c).ID
	raw, err := a.command(c, "registration-resend:"+brandID, in, func(tx *gorm.DB) (any, error) {
		v, err := a.beginVerificationResend(c, tx, in.RegistrationID, "registration")
		if err != nil {
			return nil, err
		}
		if v.IntentID == nil {
			if exists, err := a.emailAccountExists(ctx, tx, brandID, v.Email); err != nil {
				return nil, err
			} else if exists {
				return nil, organization.ErrEmailAlreadyRegistered
			}
			attribution, err := a.Organization.ResolveRegistrationIntent(ctx, tx, brandID, in.InviteCode)
			if err != nil {
				return nil, err
			}
			expiresAt := time.Now().UTC().Truncate(time.Microsecond).Add(verificationCodeLifetime)
			if err = a.startVerificationGeneration(ctx, &v, expiresAt); err != nil {
				return nil, err
			}
			if err = tx.Model(&v).Select("generation_id", "expires_at", "purge_after").Updates(&v).Error; err != nil {
				return nil, err
			}
			return a.sendUnboundRegistrationCode(c, tx, v, attribution.Operator)
		}
		if in.InviteCode != "" {
			return nil, organization.ErrInvalidInput
		}
		previousID := *v.IntentID
		ch, err := a.Organization.RenewRegistration(ctx, tx, previousID, verificationCodeLifetime)
		if err != nil {
			return nil, err
		}
		v.IntentID = &ch.Intent.ID
		if err = a.startVerificationGeneration(ctx, &v, ch.Intent.ExpiresAt); err != nil {
			return nil, err
		}
		if err = tx.Model(&v).Select("generation_id", "intent_id", "expires_at", "purge_after").Updates(&v).Error; err != nil {
			return nil, err
		}
		return a.sendRegistrationCode(c, tx, v, ch, previousID)
	})
	verificationCodeSent(c, raw, err)
}

func (a *Application) sendRegistrationCode(c *gin.Context, tx *gorm.DB, v emailVerification, ch organization.VerificationChallenge, previousID string) (gin.H, error) {
	ctx := c.Request.Context()
	var err error
	if previousID == "" {
		_, err = a.Incentives.PrepareRegistrationPromise(ctx, tx, ch.Intent)
	} else {
		err = a.Incentives.ReplaceExpiredRegistrationPromise(ctx, tx, previousID, ch.Intent)
	}
	if err != nil {
		return nil, err
	}
	op, err := a.Organization.GetOperator(ctx, tx, ch.Intent.OperatorID)
	if err != nil {
		return nil, err
	}
	code := emailVerificationCode{Kind: "registration", IntentID: ch.Intent.ID}
	if err = a.issueVerificationCode(c, tx, v, code, ch.VerificationToken, "验证邮箱并完成注册"); err != nil {
		return nil, err
	}
	return gin.H{"registration_id": v.ID, "verification_required": true, "expires_at": v.ExpiresAt, "operator": a.operatorDTO(ctx, op)}, nil
}

type registrationConfirmation struct {
	Password    string `json:"password,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	InviteCode  string `json:"invite_code,omitempty"`
	OperatorID  string `json:"operator_id,omitempty"`
}

type verificationInput struct {
	Token          string `json:"token,omitempty"`
	RegistrationID string `json:"registration_id,omitempty"`
	Code           string `json:"code,omitempty"`
	registrationConfirmation
}

func (a *Application) completeRegistrationCode(c *gin.Context, tx *gorm.DB, in verificationInput, verification *emailVerification, consumed *emailVerificationCode) (string, error) {
	v, code, err := a.matchVerificationCode(c, tx, "registration", in.RegistrationID, in.Code, in)
	if err != nil {
		return "", err
	}
	ctx := c.Request.Context()
	intentID, displayName := code.IntentID, v.DisplayName
	var proof string
	if v.IntentID == nil {
		displayName = strings.TrimSpace(in.DisplayName)
		if displayName == "" || utf8.RuneCountInString(displayName) > 80 || in.OperatorID == "" {
			return "", organization.ErrInvalidInput
		}
		if exists, err := a.emailAccountExists(ctx, tx, v.BrandID, v.Email); err != nil {
			return "", err
		} else if exists {
			return "", organization.ErrEmailAlreadyRegistered
		}
		ch, err := a.Organization.BeginRegistration(ctx, tx, organization.RegistrationIntentRequest{
			BrandID: v.BrandID, Email: v.Email, Password: in.Password, InviteCode: in.InviteCode, VerificationLifetime: verificationCodeLifetime,
		})
		if err != nil {
			return "", err
		}
		if ch.Intent.OperatorID != in.OperatorID {
			return "", organization.ErrConflict
		}
		intentID, proof = ch.Intent.ID, ch.VerificationToken
	} else {
		if in.registrationConfirmation != (registrationConfirmation{}) {
			return "", organization.ErrInvalidInput
		}
		proof, err = crypto.Open(a.Config.AppKey, code.ProofCipher)
		if err != nil {
			return "", err
		}
	}
	intent, err := a.Organization.VerifyRegistration(ctx, tx, intentID, proof)
	if err != nil {
		return "", verificationCodeError(err)
	}
	var rewards organization.RegistrationHook = a.Incentives
	if v.IntentID == nil {
		// The email code promises no reward. Reserve the actual reward after the
		// organization lock is held, in the same transaction as its delivery.
		rewards = organization.RegistrationHookFunc(func(ctx context.Context, tx *gorm.DB, result organization.RegistrationResult) error {
			if _, err := a.Incentives.PrepareRegistrationPromise(ctx, tx, intent); err != nil {
				return err
			}
			return a.Incentives.OnRegistered(ctx, tx, result)
		})
	}
	result, err := a.Organization.CompleteRegistration(ctx, tx, organization.CompleteRegistrationInput{IntentID: intentID, VerificationToken: proof, DisplayName: displayName}, rewards)
	if err != nil {
		return "", verificationCodeError(err)
	}
	now := time.Now().UTC()
	if err = tx.Model(&v).Updates(map[string]any{"completed_at": now, "intent_id": intentID}).Error; err != nil {
		return "", err
	}
	*verification, *consumed = v, code
	return result.Customer.ID, nil
}

func (a *Application) passwordReset(c *gin.Context) {
	var in struct {
		Email string `json:"email"`
	}
	if !body(c, &in) {
		return
	}
	email, err := organization.NormalizeEmail(in.Email)
	if err != nil {
		handleError(c, err)
		return
	}
	in.Email = email
	if !a.verificationMailAvailable(c, "password_reset") {
		return
	}
	brandID := brand(c).ID
	raw, err := a.command(c, "password-reset-code:"+brandID, in, func(tx *gorm.DB) (any, error) {
		latest, err := lockVerificationRecipient(tx, brandID, "password_reset", email)
		if err != nil {
			return nil, err
		}
		if err = a.allowVerificationSend(c, "password_reset", email); err != nil {
			return nil, err
		}
		// An existing request also has an opaque record when no account exists.
		if latest.ExpiresAt.After(time.Now()) {
			return passwordResetCodeResult(latest), nil
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		v := emailVerification{ID: uuid.NewString(), BrandID: brandID, Kind: "password_reset", Email: email, CreatedAt: now}
		if err = a.startVerificationGeneration(c.Request.Context(), &v, now.Add(verificationCodeLifetime)); err != nil {
			return nil, err
		}
		if err = tx.Create(&v).Error; err != nil {
			return nil, err
		}
		return passwordResetCodeResult(v), a.sendPasswordResetCodes(c, tx, v)
	})
	verificationCodeSent(c, raw, err)
}

func (a *Application) resendPasswordReset(c *gin.Context) {
	var in struct {
		ID string `json:"id"`
	}
	if !body(c, &in) || !a.verificationMailAvailable(c, "password_reset") {
		return
	}
	raw, err := a.command(c, "password-reset-resend:"+brand(c).ID, in, func(tx *gorm.DB) (any, error) {
		v, err := a.beginVerificationResend(c, tx, in.ID, "password_reset")
		if err != nil {
			return nil, err
		}
		expiresAt := time.Now().UTC().Truncate(time.Microsecond).Add(verificationCodeLifetime)
		if err = a.startVerificationGeneration(c.Request.Context(), &v, expiresAt); err != nil {
			return nil, err
		}
		if err = tx.Model(&v).Select("generation_id", "expires_at", "purge_after").Updates(&v).Error; err != nil {
			return nil, err
		}
		return passwordResetCodeResult(v), a.sendPasswordResetCodes(c, tx, v)
	})
	verificationCodeSent(c, raw, err)
}

func passwordResetCodeResult(v emailVerification) gin.H {
	return gin.H{"id": v.ID, "status": "accepted", "expires_at": v.ExpiresAt}
}

func (a *Application) sendPasswordResetCodes(c *gin.Context, tx *gorm.DB, v emailVerification) error {
	if a.recoveryHost(v.BrandID) {
		var staff Staff
		err := tx.Take(&staff, "email=? AND status='active'", v.Email).Error
		if err == nil {
			code := emailVerificationCode{Kind: "staff_password_reset", IntentID: staff.ID, CredentialVersion: staff.Version}
			if err = a.issueVerificationCode(c, tx, v, code, "", "重置经营人员密码", staff.DisplayLocale); err != nil {
				return err
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	if a.internalHostname(bareHost(a.requestHost(c))) {
		return nil
	}
	ch, err := a.Organization.BeginPasswordReset(c.Request.Context(), tx, v.BrandID, v.Email)
	if errors.Is(err, organization.ErrNotFound) || errors.Is(err, organization.ErrInvalidCredentials) {
		return nil
	}
	if err != nil {
		return err
	}
	code := emailVerificationCode{Kind: "password_reset", IntentID: ch.Intent.ID}
	return a.issueVerificationCode(c, tx, v, code, ch.VerificationToken, "重置客户登录密码", ch.DisplayLocale)
}

func (a *Application) completePasswordResetCode(c *gin.Context, tx *gorm.DB, id, raw, password string, input any, verification *emailVerification, consumed *emailVerificationCode) (any, error) {
	v, code, err := a.matchVerificationCode(c, tx, "password_reset", id, raw, input)
	if err != nil {
		return nil, err
	}
	status := "password_changed"
	if code.Kind == "staff_password_reset" {
		if !a.recoveryHost(v.BrandID) {
			return nil, errInvalidVerificationCode
		}
		if err = a.resetStaffPassword(tx, code.IntentID, code.CredentialVersion, password); err != nil {
			return nil, verificationCodeError(err)
		}
		status = "password_reset"
	} else {
		ctx := c.Request.Context()
		proof, err := crypto.Open(a.Config.AppKey, code.ProofCipher)
		if err != nil {
			return nil, err
		}
		if _, err = a.Organization.VerifyEmail(ctx, tx, code.IntentID, proof); err != nil {
			return nil, verificationCodeError(err)
		}
		if err = a.Organization.CompletePasswordReset(ctx, tx, code.IntentID, proof, password); err != nil {
			return nil, verificationCodeError(err)
		}
	}
	*verification, *consumed = v, code
	return commandResult(v.ID, status), nil
}

func verificationCodeError(err error) error {
	if errors.Is(err, organization.ErrInvalidVerification) {
		return errInvalidVerificationCode
	}
	return err
}

func (a *Application) verificationMailAvailable(c *gin.Context, kind string) bool {
	if a.Mail.AvailableForBrand(brand(c).ID) {
		return true
	}
	message := "验证邮件尚未配置"
	if kind == "registration" {
		message = "当前经营方尚未配置验证邮件，请联系经营方"
	}
	fail(c, 409, "pending_configuration", message, false)
	return false
}
