package portal

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
	"github.com/tokpath/tokstudio/backend/internal/platform/mail"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	verificationCodeLifetime = 5 * time.Minute
	verificationCodeAttempts = 5
	verificationCodeAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	verificationSentMessage  = "已发送验证码，请在5分钟内使用"
)

var (
	errInvalidVerificationCode = errors.New("invalid verification code")
	errVerificationRate        = errors.New("verification request rate exceeded")
)

type verificationResendTooSoon struct{ remaining time.Duration }

func (*verificationResendTooSoon) Error() string { return "verification code has not expired" }

type emailVerification struct {
	ID, BrandID, Kind, Email, DisplayName string
	Generation, FailedAttempts            int
	ExpiresAt, CreatedAt                  time.Time
	CompletedAt                           *time.Time
}

func (emailVerification) TableName() string { return "portal_email_verifications" }

type emailVerificationCode struct {
	ID, VerificationID, Kind, IntentID, CodeHash, ProofCipher string
	Generation                                                int
	CredentialVersion                                         int64
	UsedAt                                                    *time.Time
}

func (emailVerificationCode) TableName() string { return "portal_email_verification_codes" }

func randomVerificationCode() (string, error) {
	var code [8]byte
	limit := big.NewInt(int64(len(verificationCodeAlphabet)))
	for {
		var digits int
		for i := range code {
			index, err := rand.Int(rand.Reader, limit)
			if err != nil {
				return "", err
			}
			code[i] = verificationCodeAlphabet[index.Int64()]
			if code[i] <= '9' {
				digits++
			}
		}
		if digits > 0 && digits < len(code) {
			return string(code[:]), nil
		}
	}
}

func validVerificationCode(code string) bool {
	if len(code) != 8 {
		return false
	}
	for _, c := range code {
		if !(c >= '0' && c <= '9' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

func (a *Application) verificationCodeHash(id, code string) string {
	mac := hmac.New(sha256.New, []byte(a.Config.AppKey))
	mac.Write([]byte("portal email verification:" + id + ":" + code))
	return hex.EncodeToString(mac.Sum(nil))
}

func (a *Application) issueVerificationCode(c *gin.Context, tx *gorm.DB, v emailVerification, code emailVerificationCode, proof, title string) error {
	code.ID, code.VerificationID, code.Generation = uuid.NewString(), v.ID, v.Generation
	if proof != "" {
		var err error
		code.ProofCipher, err = crypto.Seal(a.Config.AppKey, proof)
		if err != nil {
			return err
		}
	}
	// Keep past digests so a replacement cannot match a previously issued code.
	var raw string
	for {
		var err error
		raw, err = randomVerificationCode()
		if err != nil {
			return err
		}
		code.CodeHash = a.verificationCodeHash(v.ID, raw)
		var count int64
		if err = tx.Model(&emailVerificationCode{}).Where("verification_id=? AND code_hash=?", v.ID, code.CodeHash).Count(&count).Error; err != nil {
			return err
		}
		if count == 0 {
			break
		}
	}
	if err := tx.Create(&code).Error; err != nil {
		return err
	}
	locale := httpx.RequestLocale(c.Request)
	message := mail.Message{
		ID: uuid.NewString(), To: v.Email, BrandID: v.BrandID, Brand: brand(c).Name,
		Subject: httpx.LocalizedText(locale, title),
		Text: httpx.LocalizedText(locale, "你的验证码是") + "\n\n" + raw + "\n\n" +
			httpx.LocalizedText(locale, "验证码5分钟内有效。若非本人操作，请忽略。"),
	}
	jobKind := "verification"
	if code.Kind == "staff_password_reset" {
		jobKind = code.Kind
	}
	return a.enqueueMail(tx, code.ID, jobKind, v.ExpiresAt, message)
}

func (a *Application) allowVerificationSend(c *gin.Context, tx *gorm.DB, kind, email string) error {
	scope := "verification:" + brand(c).ID + ":" + kind
	for _, limit := range []struct {
		key string
		max int
	}{{":ip:" + c.ClientIP(), 20}, {":email:" + email, 5}} {
		count, err := authAttempts(tx, scope+limit.key)
		if err != nil {
			return err
		}
		if count > limit.max {
			return errVerificationRate
		}
	}
	return nil
}

func findEmailVerification(tx *gorm.DB, id, brandID, kind string) (emailVerification, error) {
	var v emailVerification
	parsed, err := uuid.Parse(id)
	if err != nil {
		return v, errInvalidVerificationCode
	}
	err = tx.Take(&v, "id=? AND brand_id=? AND kind=?", parsed.String(), brandID, kind).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || v.CompletedAt != nil {
		return v, errInvalidVerificationCode
	}
	return v, err
}

func lockVerificationRecipient(tx *gorm.DB, brandID, kind, email string) (emailVerification, error) {
	var latest emailVerification
	lock := "portal email verification:" + brandID + ":" + kind + ":" + email
	if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,0))", lock).Error; err != nil {
		return latest, err
	}
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("brand_id=? AND kind=? AND email=?", brandID, kind, email).Order("expires_at DESC, id DESC").Limit(1).Find(&latest).Error
	return latest, err
}

func (a *Application) beginVerificationResend(c *gin.Context, tx *gorm.DB, id, kind string) (emailVerification, error) {
	brandID := brand(c).ID
	v, err := findEmailVerification(tx, id, brandID, kind)
	if err != nil {
		return v, err
	}
	latest, err := lockVerificationRecipient(tx, brandID, kind, v.Email)
	if err != nil {
		return v, err
	}
	if remaining := time.Until(latest.ExpiresAt); remaining > 0 {
		return v, &verificationResendTooSoon{remaining: remaining}
	}
	if latest.ID != v.ID || latest.CompletedAt != nil {
		return v, errInvalidVerificationCode
	}
	return latest, a.allowVerificationSend(c, tx, kind, latest.Email)
}

func rotateEmailVerification(tx *gorm.DB, v *emailVerification, expiresAt time.Time) error {
	if err := retireVerificationCodes(tx, *v); err != nil {
		return err
	}
	v.Generation++
	v.ExpiresAt, v.FailedAttempts = expiresAt, 0
	return tx.Model(v).Select("generation", "expires_at", "failed_attempts").Updates(v).Error
}

func retireVerificationCodes(tx *gorm.DB, v emailVerification) error {
	previous := tx.Model(&emailVerificationCode{}).Where("verification_id=? AND generation=?", v.ID, v.Generation)
	if err := retireVerificationMail(tx, previous.Select("id")); err != nil {
		return err
	}
	return tx.Model(&emailVerificationCode{}).Where("verification_id=? AND generation=?", v.ID, v.Generation).Update("proof_cipher", "").Error
}

func retireVerificationMail(tx *gorm.DB, subjects any) error {
	return tx.Model(&queuedMessage{}).Where("subject_id IN (?) AND status='pending'", subjects).Updates(map[string]any{
		"status": "expired", "ciphertext": "", "expires_at": gorm.Expr("LEAST(expires_at, clock_timestamp())"),
	}).Error
}

// A missing code with no error denotes a bad guess that must be committed with
// the idempotent operation, even though the eventual HTTP response is an error.
func (a *Application) matchVerificationCode(tx *gorm.DB, brandID, kind, id, raw string) (emailVerification, emailVerificationCode, error) {
	if !validVerificationCode(raw) {
		return emailVerification{}, emailVerificationCode{}, errInvalidVerificationCode
	}
	v, err := findEmailVerification(tx.Clauses(clause.Locking{Strength: "UPDATE"}), id, brandID, kind)
	if err != nil {
		return v, emailVerificationCode{}, err
	}
	if !v.ExpiresAt.After(time.Now()) || v.FailedAttempts >= verificationCodeAttempts {
		return v, emailVerificationCode{}, errInvalidVerificationCode
	}
	var codes []emailVerificationCode
	if err = tx.Where("verification_id=? AND generation=? AND used_at IS NULL", v.ID, v.Generation).Find(&codes).Error; err != nil {
		return v, emailVerificationCode{}, err
	}
	hash := a.verificationCodeHash(v.ID, raw)
	for _, code := range codes {
		if subtle.ConstantTimeCompare([]byte(hash), []byte(code.CodeHash)) == 1 {
			return v, code, nil
		}
	}
	err = tx.Model(&v).Update("failed_attempts", v.FailedAttempts+1).Error
	return v, emailVerificationCode{}, err
}

func consumeVerificationCode(tx *gorm.DB, code emailVerificationCode, now time.Time) error {
	if err := tx.Model(&code).Updates(map[string]any{"used_at": now, "proof_cipher": ""}).Error; err != nil {
		return err
	}
	return retireVerificationMail(tx, []string{code.ID})
}

func verificationCodeSent(c *gin.Context, raw json.RawMessage, err error) {
	if err != nil {
		var soon *verificationResendTooSoon
		if errors.As(err, &soon) {
			seconds := int((soon.remaining + time.Second - 1) / time.Second)
			c.Header("Retry-After", strconv.Itoa(seconds))
		}
		handleError(c, err)
		return
	}
	var response gin.H
	if err = json.Unmarshal(raw, &response); err != nil {
		handleError(c, err)
		return
	}
	response["server_time"] = time.Now().UTC()
	response["message"] = httpx.LocalizedText(httpx.RequestLocale(c.Request), verificationSentMessage)
	c.JSON(200, response)
}

func verificationCompleted(c *gin.Context, raw json.RawMessage, err error) {
	if err == nil && string(raw) == "null" {
		err = errInvalidVerificationCode
	}
	jsonResponse(c, raw, err)
}
