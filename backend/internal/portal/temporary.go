package portal

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/tokpath/tokstudio/backend/internal/platform/crypto"
)

var errTemporaryUnavailable = errors.New("temporary portal storage is unavailable")

func (a *Application) temporaryKey(kind string, parts ...string) string {
	return "tokenhub:portal:" + a.Installation.BrandID + ":" + kind + ":" + strings.Join(parts, ":")
}

func (a *Application) temporaryFingerprint(scope string, value any) string {
	raw, _ := json.Marshal(value)
	mac := hmac.New(sha256.New, []byte(a.Config.AppKey))
	mac.Write([]byte(scope + "\x00"))
	mac.Write(raw)
	return hex.EncodeToString(mac.Sum(nil))
}

func (a *Application) readTemporary(ctx context.Context, key string, dst any) (bool, error) {
	if a.Redis == nil {
		return false, errTemporaryUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	raw, err := a.Redis.Get(ctx, key).Bytes()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil || json.Unmarshal(raw, dst) != nil {
		return false, errTemporaryUnavailable
	}
	return true, nil
}

func (a *Application) writeTemporary(ctx context.Context, key string, value any, expiresAt time.Time) (bool, error) {
	ttl := time.Until(expiresAt).Milliseconds()
	if a.Redis == nil || ttl <= 0 {
		return false, errTemporaryUnavailable
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	err = a.Redis.Do(ctx, "SET", key, raw, "PX", ttl, "NX").Err()
	if errors.Is(err, redis.Nil) {
		return false, nil
	}
	if err != nil {
		return false, errTemporaryUnavailable
	}
	return true, nil
}

func (a *Application) writeTemporarySecret(ctx context.Context, key, value string, expiresAt time.Time) error {
	sealed, err := crypto.Seal(a.Config.AppKey, value)
	if err != nil {
		return err
	}
	stored, err := a.writeTemporary(ctx, key, sealed, expiresAt)
	if err == nil && !stored {
		err = errTemporaryUnavailable
	}
	return err
}

func (a *Application) readTemporarySecret(ctx context.Context, key string) (string, bool, error) {
	var sealed string
	found, err := a.readTemporary(ctx, key, &sealed)
	if err != nil || !found {
		return "", found, err
	}
	plain, err := crypto.Open(a.Config.AppKey, sealed)
	if err != nil {
		return "", false, errTemporaryUnavailable
	}
	return plain, true, nil
}

func (a *Application) deleteTemporary(ctx context.Context, key string) {
	if a.Redis == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = a.Redis.Del(ctx, key).Err()
}
