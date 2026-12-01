package portal

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tokpath/tokstudio/backend/internal/modelruntime"
	"github.com/tokpath/tokstudio/backend/internal/usage"
)

func (a *Application) writePlaygroundResult(c *gin.Context, status int, r usage.Request, result modelruntime.Result) {
	out := gin.H{"request_id": r.ID, "status": r.Status, "charged_atg": r.ChargedATG, "reason": r.Reason}
	if r.Status == "completed" {
		ctx := c.Request.Context()
		if meta, err := a.Usage.ResultMetadata(ctx, r.CustomerID, r.ID); err == nil && meta != nil {
			out["result_url"] = "/api/v1/me/requests/" + r.ID + "/result"
			out["result_expires_at"] = meta.ExpiresAt
			if len(result.Output) == 0 && len(result.Binary) == 0 && r.Operation != modelruntime.Speech && r.Operation != modelruntime.Video {
				result, _ = a.Usage.ReadResult(ctx, r.CustomerID, r.ID)
			}
			if result.ContentType == "" {
				result.ContentType = meta.ContentType
			}
		}
		playgroundOutput(out, r.Operation, result.Output)
		if strings.HasPrefix(result.ContentType, "audio/") {
			out["media_kind"] = "audio"
		} else if r.Operation == modelruntime.Video {
			out["media_kind"] = "video"
		}
	}
	c.Header("X-TokenHub-Request-ID", r.ID)
	c.JSON(status, out)
}

// A browser preview is only the current result. Provider URLs are not embedded
// into the page; base64 images must decode to a supported raster image.
func playgroundOutput(out gin.H, operation modelruntime.Operation, data []byte) {
	if len(data) == 0 {
		return
	}
	var value map[string]any
	if json.Unmarshal(data, &value) != nil {
		return
	}
	texts := []string{}
	if text, ok := value["text"].(string); ok {
		texts = append(texts, text)
	}
	if choices, ok := value["choices"].([]any); ok {
		for _, item := range choices {
			choice, _ := item.(map[string]any)
			message, _ := choice["message"].(map[string]any)
			if text, ok := message["content"].(string); ok {
				texts = append(texts, text)
			}
		}
	}
	if outputs, ok := value["output"].([]any); ok {
		for _, item := range outputs {
			output, _ := item.(map[string]any)
			contents, _ := output["content"].([]any)
			for _, item := range contents {
				content, _ := item.(map[string]any)
				if text, ok := content["text"].(string); ok {
					texts = append(texts, text)
				}
			}
		}
	}
	if len(texts) > 0 {
		out["text"] = strings.Join(texts, "\n")
	}
	if operation.IsImage() {
		images := []string{}
		items, _ := value["data"].([]any)
		for _, item := range items {
			row, _ := item.(map[string]any)
			encoded, _ := row["b64_json"].(string)
			if encoded == "" || len(encoded) > 14<<20 {
				continue
			}
			decoded, e := base64.StdEncoding.DecodeString(encoded)
			if e != nil {
				continue
			}
			content := http.DetectContentType(decoded)
			if content != "image/png" && content != "image/jpeg" && content != "image/webp" {
				continue
			}
			images = append(images, "data:"+content+";base64,"+encoded)
			if len(images) >= 4 {
				break
			}
		}
		if len(images) > 0 {
			out["images"] = images
			out["media_kind"] = "image"
		}
	}
	if operation == modelruntime.Embedding {
		out["text"] = "向量结果已生成，可取得本次私有暂存结果用于应用。"
	}
}
