package portal

import (
	"slices"
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestOpenAPIModelEntriesDistinguishModes(t *testing.T) {
	model := catalog.PublicCatalogModel{CallModes: []catalog.PublicCallMode{
		{Operation: modelruntime.Chat, Protocol: "openai", Streaming: true},
		{Operation: modelruntime.Messages, Protocol: "anthropic"},
		{Operation: modelruntime.Chat, Protocol: "gemini", Streaming: true},
		{Operation: modelruntime.Responses, Protocol: "openai", Streaming: true},
		{Operation: modelruntime.ImageEdit, Protocol: "openai"},
		{Operation: modelruntime.Speech, Protocol: "elevenlabs"},
	}}
	find := func(entries []openAPIModelEntry, method, path string) *openAPIModelEntry {
		for _, entry := range entries {
			if entry.Method == method && entry.Path == path {
				return &entry
			}
		}
		return nil
	}
	entries := openAPIModelEntries(model, true)
	for _, tc := range []struct {
		method, path, auth, scheme, transport string
	}{
		{"POST", "/v1/chat/completions", "Authorization", "bearer", "sse"},
		{"POST", "/v1/messages", "x-api-key", "raw", "sync"},
		{"GET", "/v1/responses", "Authorization", "bearer", "ws"},
		{"POST", "/v1beta/models/{model}:streamGenerateContent", "x-goog-api-key", "raw", "sse"},
		{"POST", "/v1/text-to-speech/{voice_id}", "xi-api-key", "raw", "sync"},
		{"POST", "/v1/images/edits/async", "Authorization", "bearer", "async"},
		{"POST", "/v1/images/batches", "Authorization", "bearer", "batch"},
	} {
		entry := find(entries, tc.method, tc.path)
		if entry == nil || entry.AuthHeader != tc.auth || entry.AuthScheme != tc.scheme ||
			!slices.Equal(entry.Transports, []string{tc.transport}) || entry.Headers == nil || entry.Query == nil {
			t.Fatalf("wrong entry for %s %s: %v", tc.method, tc.path, entry)
		}
	}
	if find(entries, "POST", "/v1beta/models/{model}:generateContent") != nil ||
		find(entries, "POST", "/v1beta/models/{model}:streamGenerateContent").Query["alt"] != "sse" ||
		find(entries, "POST", "/v1/messages").Headers["anthropic-version"] != "2023-06-01" {
		t.Fatal("native protocol support did not preserve independent modes and parameters")
	}
	if find(openAPIModelEntries(model, false), "POST", "/v1/images/batches") != nil {
		t.Fatal("image batch advertised without task storage")
	}
}
