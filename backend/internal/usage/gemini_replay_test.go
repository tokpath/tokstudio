package usage

import (
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestGeminiReplayMatchesTheOriginalWireProtocol(t *testing.T) {
	s := new(Service)
	chat := modelruntime.Request{PublicModel: "model-a", Operation: modelruntime.Chat}
	gemini := chat
	setBody := func(raw string) {
		t.Helper()
		if err := gemini.SetNativeBody(modelruntime.ProtocolGeminiGenerateContent, []byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	setBody(`{"contents":[{"role":"user","parts":[{"text":"ok"}]}]}`)
	legacy, native := s.requestFingerprint(chat), s.requestFingerprint(gemini)
	if native == legacy || s.sameRequestFingerprint(native, legacy, chat) {
		t.Fatal("portable Chat can replay an incompatible native response")
	}
	if !s.sameRequestFingerprint(legacy, native, gemini) {
		t.Fatal("historical Gemini replay lost its portable Chat result")
	}
	setBody(`{"contents":[{"parts":[{"text":"ok"}],"role":"user"}]}`)
	if native != s.requestFingerprint(gemini) {
		t.Fatal("JSON field order changed the Gemini idempotency check")
	}
	setBody(`{"contents":[{"parts":[{"text":"different"}],"role":"user"}]}`)
	if s.sameRequestFingerprint(native, s.requestFingerprint(gemini), gemini) {
		t.Fatal("a different native payload can replay the original")
	}
}
