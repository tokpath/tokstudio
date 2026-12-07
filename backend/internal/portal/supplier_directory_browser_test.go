package portal

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

func TestSupplierModelDirectoryCapabilityDefaults(t *testing.T) {
	text := []string{"text"}
	textImage := []string{"text", "image"}
	textAudio := []string{"text", "audio"}
	chat := []modelruntime.Operation{modelruntime.Chat}
	chatResponses := []modelruntime.Operation{modelruntime.Chat, modelruntime.Responses}
	responses := []modelruntime.Operation{modelruntime.Responses}
	geminiAudio := []modelruntime.Operation{modelruntime.Chat, modelruntime.Responses, modelruntime.Transcription}
	image := []modelruntime.Operation{modelruntime.Image}
	imageEdit := []modelruntime.Operation{modelruntime.Image, modelruntime.ImageEdit}
	speech := []modelruntime.Operation{modelruntime.Speech}
	transcription := []modelruntime.Operation{modelruntime.Transcription}
	for _, tc := range []struct {
		provider, id, kind, adapter string
		input, output               []string
		operations, streaming       []modelruntime.Operation
	}{
		{"anthropic", "claude-fable-5", "", "anthropic", textImage, text, chatResponses, chatResponses},
		{"anthropic", "claude-sonnet-4-6", "", "anthropic", textImage, text, chatResponses, chatResponses},
		{"openai", "gpt-6.2-astra", "", "openai", textImage, text, chatResponses, chatResponses},
		{"openai", "gpt-5.3-codex", "", "openai", textImage, text, responses, responses},
		{"openai", "gpt-5.5-pro", "", "openai", textImage, text, responses, responses},
		{"openai", "gpt-5-search-api", "", "openai", text, text, chat, chat},
		{"openai", "gpt-4o-audio-preview", "", "openai", textAudio, textAudio, chat, chat},
		{"openai", "gpt-realtime", "", "openai", textAudio, textAudio, nil, nil},
		{"openai", "gpt-6-decision", "decision", "openai", text, text, nil, nil},
		{"openai", "gpt-3.5-turbo-instruct", "", "openai", text, text, nil, nil},
		{"openai", "gpt-image-2", "", "openai", textImage, []string{"image"}, imageEdit, imageEdit},
		{"openai", "dall-e-3", "", "openai", text, []string{"image"}, image, nil},
		{"openai", "gpt-transcribe", "", "openai", []string{"audio"}, text, transcription, transcription},
		{"openai", "whisper-1", "", "openai", []string{"audio"}, text, transcription, nil},
		{"google", "gemini-2.5-flash", "", "gemini", textAudio, text, geminiAudio, geminiAudio},
		{"google", "gemini-2.5-flash-native-audio-preview-12-2025", "", "gemini", textAudio, textAudio, nil, nil},
		{"google", "gemini-2.5-flash-image", "", "gemini", textImage, textImage, imageEdit, nil},
		{"google", "veo-3.0-generate-001", "", "gemini", text, []string{"video"}, []modelruntime.Operation{modelruntime.Video}, nil},
		{"google", "gemini-embedding-001", "", "gemini", text, nil, []modelruntime.Operation{modelruntime.Embedding}, nil},
		{"elevenlabs", "eleven_multilingual_v2", "", "elevenlabs", text, []string{"audio"}, speech, speech},
		{"elevenlabs", "eleven_text_to_sound_v2", "", "elevenlabs", text, []string{"audio"}, speech, nil},
		{"elevenlabs", "music_v2", "", "elevenlabs", text, []string{"audio"}, nil, nil},
		{"elevenlabs", "scribe_v1", "", "elevenlabs", []string{"audio"}, text, transcription, nil},
		{"deepseek", "deepseek-v4-pro", "", "openai", text, text, chat, chat},
		{"xai", "grok-4.7", "", "openai", textImage, text, chatResponses, chatResponses},
		{"cohere", "command-a", "", "", text, text, chat, nil},
	} {
		t.Run(tc.provider+"/"+tc.id, func(t *testing.T) {
			item := supplierDirectoryItem(modelpricing.DirectoryModel{
				Provider: tc.provider, ID: tc.id, Type: tc.kind, InputModalities: tc.input, OutputModalities: tc.output,
			})
			if item.Adapter != tc.adapter || !slices.Equal(item.Operations, tc.operations) || !slices.Equal(item.Streaming, tc.streaming) {
				t.Fatalf("got adapter=%q operations=%v streaming=%v, want %q %v %v", item.Adapter, item.Operations, item.Streaming,
					tc.adapter, tc.operations, tc.streaming)
			}
		})
	}
}

func TestPostgresSupplierModelDirectoryFiltersOneLocalSnapshot(t *testing.T) {
	f := setupPortal(t)
	f.login(t, "staff", "owner@example.test", "owner-password-test")
	endpoint := "/v1/operators/" + f.a.Installation.OperatorID + "/supplier-model-directory"
	read := func(query string) supplierModelDirectoryResponse {
		t.Helper()
		status, page, _ := f.call(t, http.MethodGet, endpoint+query, nil, "")
		mustOK(t, status, page)
		raw, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		var directory supplierModelDirectoryResponse
		if err = json.Unmarshal(raw, &directory); err != nil {
			t.Fatal(err)
		}
		return directory
	}
	if empty := read(""); empty.Source != "models.dev" || empty.SourceURL == "" ||
		empty.Companies == nil || empty.Items == nil || len(empty.Items) != 0 {
		t.Fatal(empty)
	}
	var calls atomic.Int64
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{
			"openai":{"name":"OpenAI","models":{"shared-chat":{"name":"Shared Chat","modalities":{"input":["text"],"output":["text"]},"cost":{"input":2,"output":5}}}},
			"anthropic":{"name":"Anthropic","models":{
				"shared-chat":{"name":"Shared Chat","modalities":{"input":["text","image"],"output":["text"]}},
				"claude-fable-5":{"name":"Claude Fable 5","aliases":["anthropic-fixture"],"modalities":{"input":["text","image"],"output":["text"]},"cost":{"input":3}}
			}},
			"router":{"name":"Router","models":{"openai/fixture-relay":{"canonical_model_id":"openai/shared-chat"}}}
		}`)
	}))
	t.Cleanup(source.Close)
	f.a.ModelPricing.TestDirectorySourceURL = source.URL
	if err := f.a.ModelPricing.RunDirectorySync(t.Context()); err != nil {
		t.Fatal(err)
	}
	all := read("?q=shared-chat&provider=openai&provider=anthropic")
	if len(all.Companies) != 2 || len(all.Items) != 2 || all.Items[0].Provider == all.Items[1].Provider {
		t.Fatal(all)
	}
	one := read("?provider=anthropic&q=anthropic-fixture")
	if len(one.Companies) != 2 || len(one.Items) != 1 {
		t.Fatal(one)
	}
	offer := one.Items[0]
	chatResponses := []modelruntime.Operation{modelruntime.Chat, modelruntime.Responses}
	if offer.ID != "claude-fable-5" || offer.Adapter != "anthropic" || !slices.Equal(offer.Operations, chatResponses) ||
		!slices.Equal(offer.Streaming, chatResponses) || offer.Pricing.Base["input"].String() != "3" || offer.Version == "" || offer.SyncedAt.IsZero() {
		t.Fatal(offer)
	}
	relay := read("?q=fixture-relay")
	if len(relay.Items) != 1 || relay.Items[0].Provider != "openai" || calls.Load() != 1 {
		t.Fatal(relay, calls.Load())
	}
}
