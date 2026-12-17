package portal

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

type supplierDirectoryEntry struct {
	ID                         string   `json:"id"`
	Name                       string   `json:"name"`
	ModelID                    string   `json:"model_id"`
	Type                       string   `json:"type"`
	Mode                       string   `json:"mode"`
	SupportedOperations        []string `json:"supported_operations"`
	SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
	CanDoSpeechToText          bool     `json:"can_do_speech_to_text"`
	CanDoTextToSpeech          bool     `json:"can_do_text_to_speech"`
	Streaming                  bool     `json:"streaming"`
	InputTokenLimit            int64    `json:"inputTokenLimit"`
	OutputTokenLimit           int64    `json:"outputTokenLimit"`
	ContextLength              int64    `json:"context_length"`
	Architecture               struct {
		InputModalities  []string `json:"input_modalities"`
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
}

type supplierDirectoryPage struct {
	Data          []supplierDirectoryEntry `json:"data"`
	Models        []supplierDirectoryEntry `json:"models"`
	HasMore       bool                     `json:"has_more"`
	LastID        string                   `json:"last_id"`
	NextCursor    string                   `json:"next_cursor"`
	NextPageToken string                   `json:"next_page_token"`
	GeminiToken   string                   `json:"nextPageToken"`
}

type supplierDiscovery struct {
	status, code string
	httpStatus   int
}

func (s *supplierHTTP) discover(ctx context.Context) ([]catalog.SupplierConnectionModel, supplierDiscovery) {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	path, query := "/models", url.Values{}
	switch s.adapter {
	case "anthropic":
		query.Set("limit", "100")
	case "gemini":
		query.Set("pageSize", "100")
	case "openrouter":
		u, _ := url.Parse(s.baseURL)
		if u.Hostname() == "openrouter.ai" || u.Hostname() == "eu.openrouter.ai" {
			path = "/models/user"
		}
	}
	seenTokens := map[string]bool{}
	seenModels := map[string]bool{}
	models := []catalog.SupplierConnectionModel{}
	result := supplierDiscovery{status: "failed"}
	for page := 0; page < 50; page++ {
		response, err := s.request(ctx, http.MethodGet, path, query, nil, "", 4<<20)
		result.httpStatus = response.status
		result.code = supplierVerificationFailure(response.status, err)
		if err != nil {
			return nil, result
		}
		switch response.status {
		case http.StatusUnauthorized, http.StatusForbidden:
			result.status = "unauthorized"
		case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
			result.status, result.code = "unsupported", "unsupported"
		}
		if response.status != http.StatusOK {
			if result.code == "" {
				result.code = "invalid_response"
			}
			return nil, result
		}
		entries, cursorKey, cursor, ok := decodeSupplierDirectoryPage(s.adapter, response.body)
		if !ok || len(cursor) > 2048 || cursor != "" && (seenTokens[cursor] || s.containsSecret(cursor)) {
			result.code = "invalid_response"
			return nil, result
		}
		for _, entry := range entries {
			row := directorySupplierModel(s.adapter, entry)
			if row.Model == "" || s.containsSecret(row.SourceModel) || seenModels[row.Model] {
				continue
			}
			seenModels[row.Model] = true
			models = append(models, row)
			if len(models) > catalog.MaxSupplierDirectoryModels {
				result.code = "directory_limit"
				return nil, result
			}
		}
		if cursor == "" {
			switch {
			case len(models) > 0:
				result.status = "discovered"
				return models, result
			case len(entries) == 0 && len(seenTokens) == 0:
				result.status = "empty"
				return nil, result
			default:
				result.code = "invalid_response"
				return nil, result
			}
		}
		seenTokens[cursor] = true
		query.Set(cursorKey, cursor)
	}
	result.code = "directory_limit"
	return nil, result
}

func decodeSupplierDirectoryPage(adapter string, body []byte) ([]supplierDirectoryEntry, string, string, bool) {
	if adapter == "elevenlabs" {
		var entries []supplierDirectoryEntry
		ok := json.Unmarshal(body, &entries) == nil && entries != nil
		return entries, "", "", ok
	}
	var page supplierDirectoryPage
	if json.Unmarshal(body, &page) != nil {
		return nil, "", "", false
	}
	if adapter == "gemini" {
		return page.Models, "pageToken", page.GeminiToken, page.Models != nil
	}
	switch {
	case page.Data == nil:
		return nil, "", "", false
	case page.NextPageToken != "":
		return page.Data, "page_token", page.NextPageToken, true
	case page.NextCursor != "":
		return page.Data, "cursor", page.NextCursor, true
	case page.HasMore:
		if page.LastID == "" && len(page.Data) > 0 {
			page.LastID = page.Data[len(page.Data)-1].ID
		}
		key := "after"
		if adapter == "anthropic" {
			key = "after_id"
		}
		return page.Data, key, page.LastID, page.LastID != ""
	default:
		return page.Data, "", "", true
	}
}

func directorySupplierModel(adapter string, e supplierDirectoryEntry) catalog.SupplierConnectionModel {
	id := e.ID
	switch adapter {
	case "gemini":
		id = e.Name
	case "elevenlabs":
		id = e.ModelID
	}
	model := catalog.SupplierRuntimeModel(adapter, id)
	row := catalog.SupplierConnectionModel{
		Model: model, SourceModel: id, Source: "directory", Adapter: adapter,
		InputModalities: supplierModalities(e.Architecture.InputModalities), OutputModalities: supplierModalities(e.Architecture.OutputModalities),
		InputTokenLimit: max(0, e.InputTokenLimit), OutputTokenLimit: max(0, e.OutputTokenLimit), ContextLength: max(0, e.ContextLength),
		Capabilities: []modelruntime.Capability{}, CapabilitySource: "supplier",
	}
	add := func(op modelruntime.Operation) {
		if op != "" && !slices.ContainsFunc(row.Capabilities, func(cap modelruntime.Capability) bool { return cap.Operation == op }) {
			row.Capabilities = append(row.Capabilities, modelruntime.Capability{Operation: op, Streaming: e.Streaming && (op == modelruntime.Chat || op == modelruntime.Responses)})
		}
	}
	for _, op := range e.SupportedOperations {
		add(supplierOperation(op))
	}
	add(supplierOperation(e.Type))
	add(supplierOperation(e.Mode))
	switch adapter {
	case "anthropic":
		add(modelruntime.Chat)
	case "gemini":
		for _, method := range e.SupportedGenerationMethods {
			switch method {
			case "embedContent", "batchEmbedContents":
				add(modelruntime.Embedding)
			case "generateContent":
				op := guessSupplierOperation(adapter, model)
				if op == modelruntime.Chat {
					add(op)
				}
			case "predict":
				if strings.HasPrefix(model, "imagen-") {
					add(modelruntime.Image)
				}
			case "predictLongRunning":
				add(modelruntime.Video)
			}
		}
	case "elevenlabs":
		if e.CanDoTextToSpeech {
			add(modelruntime.Speech)
		}
		if e.CanDoSpeechToText {
			add(modelruntime.Transcription)
		}
	default:
		if len(row.Capabilities) == 0 && slices.Contains(row.OutputModalities, "text") && guessSupplierOperation(adapter, model) == modelruntime.Chat {
			add(modelruntime.Chat)
		}
	}
	if len(row.Capabilities) == 0 {
		row.CapabilitySource = "inferred"
		add(guessSupplierOperation(adapter, model))
	}
	return row
}

func supplierModalities(values []string) []string {
	var out []string
	for _, value := range values {
		switch value {
		case "text", "image", "audio", "video", "file", "pdf":
			if !slices.Contains(out, value) {
				out = append(out, value)
			}
		}
	}
	slices.Sort(out)
	return out
}

func supplierOperation(value string) modelruntime.Operation {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "chat", "chat_completion", "chat.completions", "messages":
		return modelruntime.Chat
	case "responses":
		return modelruntime.Responses
	case "embedding", "embeddings":
		return modelruntime.Embedding
	case "image", "image_generation":
		return modelruntime.Image
	case "image_edit":
		return modelruntime.ImageEdit
	case "speech", "tts", "text_to_speech":
		return modelruntime.Speech
	case "transcription", "stt", "speech_to_text":
		return modelruntime.Transcription
	case "video", "video_generation":
		return modelruntime.Video
	default:
		return ""
	}
}

func guessSupplierOperation(adapter, model string) modelruntime.Operation {
	model = strings.ToLower(model)
	switch {
	case unsupportedSupplierModelName(model):
		return ""
	case strings.Contains(model, "embedding"):
		return modelruntime.Embedding
	case strings.Contains(model, "transcrib"), strings.Contains(model, "whisper"), strings.HasPrefix(model, "scribe"):
		return modelruntime.Transcription
	case strings.HasPrefix(model, "tts-"), strings.Contains(model, "-tts"), strings.HasPrefix(model, "eleven_"):
		return modelruntime.Speech
	case strings.HasPrefix(model, "sora"), strings.HasPrefix(model, "veo"), strings.Contains(model, "-video"):
		return modelruntime.Video
	case strings.HasPrefix(model, "dall-e"), strings.HasPrefix(model, "imagen"), strings.Contains(model, "-image"):
		return modelruntime.Image
	case strings.Contains(model, "-codex"):
		return modelruntime.Responses
	case adapter == "elevenlabs":
		return ""
	default:
		return modelruntime.Chat
	}
}

func unsupportedSupplierModelName(model string) bool {
	return strings.Contains(model, "moderation") || strings.Contains(model, "realtime") || strings.Contains(model, "-live")
}
