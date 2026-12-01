package portal

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

const authRateWindow = 10 * time.Minute

var authRate = redis.NewScript(`
for i, key in ipairs(KEYS) do
  if tonumber(redis.call('GET', key) or '0') >= tonumber(ARGV[i + 1]) then return 0 end
end
for _, key in ipairs(KEYS) do
  if redis.call('INCR', key) == 1 then redis.call('PEXPIRE', key, ARGV[1]) end
end
return 1`)

func (a *Application) limitAuth(ctx context.Context, scopes []string, limits ...int) error {
	if a.Redis == nil {
		return errTemporaryUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	keys, args := make([]string, len(scopes)), []any{authRateWindow.Milliseconds()}
	for i, scope := range scopes {
		keys[i] = a.temporaryKey("auth-rate", a.temporaryFingerprint("auth-rate", scope))
		args = append(args, limits[i])
	}
	allowed, err := authRate.Run(ctx, a.Redis, keys, args...).Int()
	if err != nil {
		return errTemporaryUnavailable
	}
	if allowed != 1 {
		return errVerificationRate
	}
	return nil
}
