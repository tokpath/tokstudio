package logx

import (
	"errors"
	"testing"
)

func TestErrorMessage(t *testing.T) {
	for _, raw := range []string{"Bearer super-secret", "open postgres://user:secret@host", "dial REDISS://ignored", "password=unsafe", "GET https://example.test/object?X-Amz-Signature=example", "Authorization: Basic unsafe"} {
		if ErrorMessage(errors.New(raw)) != "[REDACTED]" {
			t.Fatal("credential-bearing error was logged")
		}
	}
	if ErrorMessage(errors.New("health check failed")) != "health check failed" || ErrorMessage(nil) != "" {
		t.Fatal("ordinary error text changed")
	}
}
