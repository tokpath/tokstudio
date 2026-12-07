package portal

import (
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/maximhq/bifrost/core/schemas"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

type supplierModelDirectoryItem struct {
	modelpricing.DirectoryModel
	Adapter    string                   `json:"adapter,omitempty"`
	Operations []modelruntime.Operation `json:"operations"`
	Streaming  []modelruntime.Operation `json:"streaming_operations"`
}

type supplierModelDirectoryResponse struct {
	Companies []modelpricing.DirectoryCompany `json:"companies"`
	Items     []supplierModelDirectoryItem    `json:"items"`
	Source    string                          `json:"source"`
	SourceURL string                          `json:"source_url"`
}

func (a *Application) supplierModelDirectory(c *gin.Context) {
	if _, _, ok := a.staffScope(c, "providers"); !ok {
		return
	}
	companies, offers, err := a.ModelPricing.BrowseDirectory(c.Request.Context(), c.Query("q"), c.QueryArray("provider"))
	if err != nil {
		handleError(c, err)
		return
	}
	out := supplierModelDirectoryResponse{
		Companies: companies, Items: make([]supplierModelDirectoryItem, 0, len(offers)), Source: "models.dev",
		SourceURL: modelpricing.ModelsDevSourceURL,
	}
	for _, offer := range offers {
		out.Items = append(out.Items, supplierDirectoryItem(offer))
	}
	c.JSON(http.StatusOK, out)
}

func supplierDirectoryAdapter(provider string) string {
	switch provider {
	case "google":
		return "gemini"
	case "anthropic", "minimax", "minimax-cn":
		return "anthropic"
	case "elevenlabs":
		return "elevenlabs"
	case "alibaba", "alibaba-cn", "deepseek", "meta", "mistral", "moonshotai", "moonshotai-cn", "openai", "perplexity", "stepfun", "xai", "xiaomi", "zai", "zhipuai":
		return "openai"
	default:
		return ""
	}
}

func supplierDirectoryItem(offer modelpricing.DirectoryModel) supplierModelDirectoryItem {
	adapter := supplierDirectoryAdapter(offer.Provider)
	id := path.Base(strings.ToLower(offer.ID))
	item := supplierModelDirectoryItem{
		DirectoryModel: offer, Adapter: adapter, Operations: []modelruntime.Operation{}, Streaming: []modelruntime.Operation{},
	}
	for _, op := range supplierDirectoryOperations(offer, adapter, id) {
		if adapter != "" && !catalog.SupplierAdapterSupports(adapter, op) {
			continue
		}
		item.Operations = append(item.Operations, op)
		if catalog.SupplierAdapterSupportsStreaming(adapter, op) && supplierDirectoryStreaming(offer.Provider, adapter, id, op) {
			item.Streaming = append(item.Streaming, op)
		}
	}
	return item
}

func supplierDirectoryOperations(offer modelpricing.DirectoryModel, adapter, id string) []modelruntime.Operation {
	input, output := offer.InputModalities, offer.OutputModalities
	guess := guessSupplierOperation(adapter, id)
	switch {
	case unsupportedSupplierModelName(id), offer.Type == "decision":
		return nil
	case adapter == "gemini" && (strings.Contains(id, "-native-audio") || strings.HasPrefix(id, "lyria-")),
		adapter == "elevenlabs" && strings.HasPrefix(id, "music_"):
		return nil
	case slices.Contains(output, "embedding"), strings.Contains(id, "embed"):
		return []modelruntime.Operation{modelruntime.Embedding}
	case guess == modelruntime.Video, len(output) == 1 && output[0] == "video":
		return []modelruntime.Operation{modelruntime.Video}
	case guess == modelruntime.Image, len(output) == 1 && output[0] == "image":
		operations := []modelruntime.Operation{modelruntime.Image}
		if offer.Provider == "openai" && (openAIImageModel(id) || id == "dall-e-2") ||
			adapter == "gemini" && slices.Contains(input, "image") {
			operations = append(operations, modelruntime.ImageEdit)
		}
		return operations
	case guess == modelruntime.Speech && len(output) == 0,
		slices.Contains(input, "text") && slices.Contains(output, "audio") && (len(output) == 1 || guess == modelruntime.Speech):
		return []modelruntime.Operation{modelruntime.Speech}
	case guess == modelruntime.Transcription, slices.Contains(output, "text") && len(input) == 1 && input[0] == "audio":
		return []modelruntime.Operation{modelruntime.Transcription}
	case slices.Contains(output, "text") && slices.Contains(input, "text"):
		return supplierDirectoryTextOperations(offer, adapter, id)
	default:
		return nil
	}
}

func supplierDirectoryTextOperations(offer modelpricing.DirectoryModel, adapter, id string) []modelruntime.Operation {
	operations := []modelruntime.Operation{modelruntime.Chat}
	switch adapter {
	case "anthropic", "gemini":
		// Bifrost translates both text operations to Messages or generateContent.
		operations = append(operations, modelruntime.Responses)
	case "openai":
		// OpenAI-compatible Chat endpoints do not imply a native Responses endpoint.
		switch offer.Provider {
		case "openai":
			switch {
			case strings.Contains(id, "-instruct"), id == "babbage-002", id == "davinci-002":
				return nil
			case strings.Contains(id, "-codex"), strings.HasPrefix(id, "codex-"), strings.HasPrefix(id, "computer-use-"),
				strings.HasPrefix(id, "gpt-5") && strings.Contains(id, "-pro"), strings.HasPrefix(id, "o1-pro"), strings.HasPrefix(id, "o3-pro"):
				return []modelruntime.Operation{modelruntime.Responses}
			case strings.Contains(id, "-audio"), strings.Contains(id, "-search"), strings.HasPrefix(id, "chatgpt-"),
				strings.HasPrefix(id, "o1-preview"), strings.HasPrefix(id, "o1-mini"):
				return operations
			case strings.HasPrefix(id, "gpt-"), strings.HasPrefix(id, "o1"), strings.HasPrefix(id, "o3"), strings.HasPrefix(id, "o4"):
				operations = append(operations, modelruntime.Responses)
			}
		case "mistral", "xai":
			operations = append(operations, modelruntime.Responses)
		}
	}
	if adapter == "gemini" && slices.Contains(offer.InputModalities, "audio") {
		operations = append(operations, modelruntime.Transcription)
	}
	return operations
}

func openAIImageModel(id string) bool {
	return strings.HasPrefix(id, "gpt-image-") || strings.HasPrefix(id, "chatgpt-image-")
}

func supplierDirectoryStreaming(provider, adapter, id string, operation modelruntime.Operation) bool {
	switch operation {
	case modelruntime.Chat, modelruntime.Responses:
		return true
	case modelruntime.Image, modelruntime.ImageEdit:
		return provider == "openai" && openAIImageModel(id)
	case modelruntime.Speech:
		return adapter == "gemini" || adapter == "elevenlabs" && !schemas.IsElevenlabsSoundModel(id) || provider == "openai"
	case modelruntime.Transcription:
		return adapter == "gemini" || provider == "openai" && strings.Contains(id, "transcrib")
	default:
		return false
	}
}
