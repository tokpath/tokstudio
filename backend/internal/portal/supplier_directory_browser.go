package portal

import (
	"net/http"
	"slices"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/catalog"
	"github.com/tokpath/tokstudio/backend/internal/modelpricing"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
)

type supplierModelDirectoryItem struct {
	modelpricing.DirectoryModel
	Adapter    string                   `json:"adapter,omitempty"`
	Operations []modelruntime.Operation `json:"operations"`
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
		adapter := supplierDirectoryAdapter(offer.Provider)
		operations := []modelruntime.Operation{}
		if op := supplierDirectoryOperation(offer, adapter); op != "" && (adapter == "" || catalog.SupplierAdapterSupports(adapter, op)) {
			operations = append(operations, op)
		}
		out.Items = append(out.Items, supplierModelDirectoryItem{DirectoryModel: offer, Adapter: adapter, Operations: operations})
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

func supplierDirectoryOperation(offer modelpricing.DirectoryModel, adapter string) modelruntime.Operation {
	input, output := offer.InputModalities, offer.OutputModalities
	guess := guessSupplierOperation(adapter, offer.ID)
	switch {
	case slices.Contains(output, "embedding"), strings.Contains(strings.ToLower(offer.ID), "embed"):
		return modelruntime.Embedding
	case slices.Contains(output, "video") && (len(output) == 1 || guess == modelruntime.Video):
		return modelruntime.Video
	case slices.Contains(output, "image") && (len(output) == 1 || guess == modelruntime.Image):
		return modelruntime.Image
	case slices.Contains(output, "audio") && slices.Contains(input, "text") && (len(output) == 1 || guess == modelruntime.Speech):
		return modelruntime.Speech
	case slices.Contains(output, "text") && slices.Contains(input, "audio") && (len(input) == 1 || guess == modelruntime.Transcription):
		return modelruntime.Transcription
	case slices.Contains(output, "text") && slices.Contains(input, "text"):
		if guess == modelruntime.Responses {
			return modelruntime.Responses
		}
		return modelruntime.Chat
	default:
		return ""
	}
}
