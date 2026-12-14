// Package logx 提供 zerolog 结构化日志，和启动错误脱敏。
package logx

import (
	"io"
	"os"
	"strings"
	"time"

	"github.com/rs/zerolog"
)

// New 创建 JSON 日志器。生产环境写 stdout，字段名统一小写下划线。
func New(level string, w io.Writer) zerolog.Logger {
	if w == nil {
		w = os.Stdout
	}
	zerolog.TimeFieldFormat = time.RFC3339Nano
	lvl, err := zerolog.ParseLevel(strings.ToLower(level))
	if err != nil {
		lvl = zerolog.InfoLevel
	}
	return zerolog.New(w).Level(lvl).With().Timestamp().Str("service", "tokenhub").Logger()
}

// ErrorMessage keeps startup failure details unless the message contains a
// connection string, credential or signed URL. Never log request bodies here.
func ErrorMessage(err error) string {
	if err == nil {
		return ""
	}
	text := err.Error()
	lower := strings.ToLower(text)
	for _, marker := range []string{"bearer ", "postgres://", "postgresql://", "redis://", "rediss://", "password=", "secret=", "token=", "authorization:", "x-amz-signature=", "apikey=", "api_key="} {
		if strings.Contains(lower, marker) {
			return "[REDACTED]"
		}
	}
	return text
}
