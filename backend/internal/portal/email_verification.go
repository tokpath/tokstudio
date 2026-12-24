package portal

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/tokpath/tokstudio/backend/internal/organization"
	"math/big"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"github.com/tokpath/tokstudio/backend/internal/platform/crypto"
	"github.com/tokpath/tokstudio/backend/internal/platform/httpx"
	"github.com/tokpath/tokstudio/backend/internal/platform/mail"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	verificationCodeLifetime = 5 * time.Minute
	verificationResendWindow = 24 * time.Hour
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
	GenerationID                          string
	IntentID                              *string
	ExpiresAt, CreatedAt                  time.Time
	PurgeAfter                            time.Time
	CompletedAt                           *time.Time
}

func (emailVerification) TableName() string { return "portal_email_verifications" }

type emailVerificationCode struct {
	MessageID, Kind, IntentID, CodeHash, ProofCipher string
	CredentialVersion                                int64
}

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

func (a *Application) issueVerificationCode(c *gin.Context, tx *gorm.DB, v emailVerification, code emailVerificationCode, proof, title string, accountLocale ...string) error {
	code.MessageID = uuid.NewString()
	if proof != "" {
		var err error
		code.ProofCipher, err = crypto.Seal(a.Config.AppKey, proof)
		if err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	// Keep only keyed digests for the bounded resend window so a replacement
	// cannot match a code from another generation of the same verification.
	seenKey := a.temporaryKey("otp-issued", v.ID)
	var raw string
	for {
		var err error
		raw, err = randomVerificationCode()
		if err != nil {
			return err
		}
		code.CodeHash = a.verificationCodeHash(v.ID, raw)
		fresh, err := reserveVerificationDigest.Run(ctx, a.Redis, []string{seenKey}, code.CodeHash, time.Until(v.PurgeAfter).Milliseconds()).Int()
		if err != nil {
			return errTemporaryUnavailable
		}
		if fresh == 1 {
			break
		}
	}
	encoded, err := json.Marshal(code)
	if err != nil {
		return err
	}
	if n, err := appendVerificationCode.Run(ctx, a.Redis, []string{a.verificationCacheKey(v)}, code.Kind, encoded).Int(); err != nil || n != 1 {
		return errTemporaryUnavailable
	}
	locale := httpx.RequestLocale(c.Request)
	// Reset mail goes to the owner, even if a different device requested it.
	if len(accountLocale) > 0 && accountLocale[0] != "" {
		locale = accountLocale[0]
	}
	message := mail.Message{
		ID: code.MessageID, To: v.Email, BrandID: v.BrandID, Brand: brand(c).Name,
		Subject: httpx.LocalizedText(locale, title),
		Text: httpx.LocalizedText(locale, "你的验证码是") + "\n\n" + raw + "\n\n" +
			httpx.LocalizedText(locale, "验证码5分钟内有效。若非本人操作，请忽略。"),
	}
	jobKind := "verification"
	if code.Kind == "staff_password_reset" {
		jobKind = code.Kind
	}
	return a.enqueueVerificationMail(ctx, tx, v, code, jobKind, message)
}

var reserveVerificationDigest = redis.NewScript(`
local added = redis.call('SADD', KEYS[1], ARGV[1])
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return added`)

var appendVerificationCode = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 0 then return 0 end
return redis.call('HSETNX', KEYS[1], ARGV[1], ARGV[2])`)

var countWrongVerification = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 0 then return 0 end
if redis.call('HSETNX', KEYS[1], ARGV[1], ARGV[2]) == 1 then
  redis.call('HINCRBY', KEYS[1], 'attempts', 1)
end
return 1`)

func (a *Application) verificationCacheKey(v emailVerification) string {
	return a.temporaryKey("otp", v.GenerationID)
}

func (a *Application) startVerificationGeneration(ctx context.Context, v *emailVerification, expiresAt time.Time) error {
	ttl := time.Until(expiresAt).Truncate(time.Millisecond)
	if a.Redis == nil || ttl <= 0 {
		return errTemporaryUnavailable
	}
	v.GenerationID, v.ExpiresAt = uuid.NewString(), expiresAt
	v.PurgeAfter = expiresAt.Add(verificationResendWindow)
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := a.Redis.TxPipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.HSet(ctx, a.verificationCacheKey(*v), "attempts", 0)
		pipe.PExpire(ctx, a.verificationCacheKey(*v), ttl)
		return nil
	})
	if err != nil {
		return errTemporaryUnavailable
	}
	return nil
}

func (a *Application) allowVerificationSend(c *gin.Context, kind, email string) error {
	scope := "verification:" + brand(c).ID + ":" + kind
	return a.limitAuth(c.Request.Context(), []string{scope + ":ip:" + c.ClientIP(), scope + ":email:" + email}, 20, 5)
}

func findEmailVerification(tx *gorm.DB, id, brandID, kind string) (emailVerification, error) {
	var v emailVerification
	parsed, err := uuid.Parse(id)
	if err != nil {
		return v, errInvalidVerificationCode
	}
	err = tx.Take(&v, "id=? AND brand_id=? AND kind=? AND purge_after>clock_timestamp()", parsed.String(), brandID, kind).Error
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
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("brand_id=? AND kind=? AND email=? AND purge_after>clock_timestamp()", brandID, kind, email).Order("expires_at DESC, id DESC").Limit(1).Find(&latest).Error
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
	return latest, a.allowVerificationSend(c, kind, latest.Email)
}

func (a *Application) matchVerificationCode(c *gin.Context, tx *gorm.DB, kind, id, raw string, input any) (emailVerification, emailVerificationCode, error) {
	if !validVerificationCode(raw) {
		return emailVerification{}, emailVerificationCode{}, errInvalidVerificationCode
	}
	v, err := findEmailVerification(tx.Clauses(clause.Locking{Strength: "UPDATE"}), id, brand(c).ID, kind)
	if err != nil {
		return v, emailVerificationCode{}, err
	}
	if !v.ExpiresAt.After(time.Now()) {
		return v, emailVerificationCode{}, errInvalidVerificationCode
	}
	if a.Redis == nil {
		return v, emailVerificationCode{}, errTemporaryUnavailable
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	cacheKey := a.verificationCacheKey(v)
	guessField := "guess:" + c.GetHeader("Idempotency-Key")
	fingerprint := a.temporaryFingerprint("otp-guess", input)
	fields := []string{"attempts", guessField, kind}
	if kind == "password_reset" {
		fields = append(fields, "staff_password_reset")
	}
	values, err := a.Redis.HMGet(ctx, cacheKey, fields...).Result()
	if err != nil {
		return v, emailVerificationCode{}, errTemporaryUnavailable
	}
	if prior, ok := values[1].(string); ok {
		if prior != fingerprint {
			return v, emailVerificationCode{}, organization.ErrConflict
		}
		return v, emailVerificationCode{}, errInvalidVerificationCode
	}
	attempts, ok := values[0].(string)
	count, err := strconv.Atoi(attempts)
	if !ok || err != nil || count >= verificationCodeAttempts {
		return v, emailVerificationCode{}, errInvalidVerificationCode
	}
	hash := a.verificationCodeHash(v.ID, raw)
	for _, value := range values[2:] {
		if value == nil {
			continue
		}
		var code emailVerificationCode
		if text, ok := value.(string); !ok || json.Unmarshal([]byte(text), &code) != nil {
			return v, emailVerificationCode{}, errTemporaryUnavailable
		}
		if subtle.ConstantTimeCompare([]byte(hash), []byte(code.CodeHash)) == 1 {
			return v, code, nil
		}
	}
	if err = countWrongVerification.Run(ctx, a.Redis, []string{cacheKey}, guessField, fingerprint).Err(); err != nil {
		return v, emailVerificationCode{}, errTemporaryUnavailable
	}
	return v, emailVerificationCode{}, errInvalidVerificationCode
}

func (a *Application) consumeVerificationCode(ctx context.Context, v emailVerification, code emailVerificationCode) {
	if code.MessageID == "" || a.Redis == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_, _ = a.Redis.Pipelined(ctx, func(pipe redis.Pipeliner) error {
		pipe.HDel(ctx, a.verificationCacheKey(v), code.Kind)
		pipe.Del(ctx, a.temporaryKey("otp-mail", code.MessageID))
		return nil
	})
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
	if _, sent := response["expires_at"]; sent {
		response["server_time"] = time.Now().UTC()
		response["message"] = httpx.LocalizedText(httpx.RequestLocale(c.Request), verificationSentMessage)
	}
	c.JSON(200, response)
}

func verificationCompleted(c *gin.Context, raw json.RawMessage, err error) {
	if err == nil && string(raw) == "null" {
		err = errInvalidVerificationCode
	}
	jsonResponse(c, raw, err)
}
